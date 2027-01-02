package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/asset"
	"github.com/lixenwraith/vif/internal/probe"
	link "github.com/lixenwraith/vif/pkg/network"
	network "github.com/lixenwraith/vif/pkg/network/session"
)

type fakeKube struct {
	mu sync.Mutex

	jobs       []job
	services   []service
	pods       []pod
	slices     []endpointSlice
	quotas     []resourceQuota
	jobObjects []map[string]any
	svcObjects []map[string]any

	createJobErr     error
	createServiceErr error
	deletedJobs      []string
	deletedServices  []string
}

func (f *fakeKube) listJobs(context.Context) ([]job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]job(nil), f.jobs...), nil
}

func (f *fakeKube) listServices(context.Context) ([]service, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]service(nil), f.services...), nil
}

func (f *fakeKube) listPods(_ context.Context, selector string) ([]pod, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []pod
	for _, item := range f.pods {
		if selects(selector, item.Metadata.Labels) {
			out = append(out, item)
		}
	}
	return out, nil
}

// selects reports whether labels meet selector, k=v terms joined by commas.
func selects(selector string, labels map[string]string) bool {
	for _, term := range strings.Split(selector, ",") {
		if key, value, ok := strings.Cut(term, "="); ok && labels[key] != value {
			return false
		}
	}
	return true
}

func (f *fakeKube) listEndpointSlices(context.Context, string) ([]endpointSlice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]endpointSlice(nil), f.slices...), nil
}

func (f *fakeKube) listQuotas(context.Context) ([]resourceQuota, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]resourceQuota(nil), f.quotas...), nil
}

func (f *fakeKube) createJob(_ context.Context, object map[string]any) (job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createJobErr != nil {
		return job{}, f.createJobErr
	}
	meta := object["metadata"].(map[string]any)
	name := meta["name"].(string)
	created := job{Metadata: objectMeta{
		Name:              name,
		Namespace:         meta["namespace"].(string),
		UID:               "uid-" + name,
		CreationTimestamp: "2026-09-11T12:00:00Z",
		Labels:            meta["labels"].(map[string]string),
		Annotations:       meta["annotations"].(map[string]string),
	}}
	f.jobObjects = append(f.jobObjects, object)
	f.jobs = append(f.jobs, created)
	return created, nil
}

func (f *fakeKube) createService(_ context.Context, object map[string]any) (service, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createServiceErr != nil {
		return service{}, f.createServiceErr
	}
	meta := object["metadata"].(map[string]any)
	spec := object["spec"].(map[string]any)
	portObject := spec["ports"].([]any)[0].(map[string]any)
	ownerObject := meta["ownerReferences"].([]any)[0].(map[string]any)
	name := meta["name"].(string)
	truth := true
	created := service{
		Metadata: objectMeta{
			Name:      name,
			Namespace: meta["namespace"].(string),
			Labels:    meta["labels"].(map[string]string),
			OwnerReferences: []ownerReference{{
				APIVersion:         ownerObject["apiVersion"].(string),
				Kind:               ownerObject["kind"].(string),
				Name:               ownerObject["name"].(string),
				UID:                ownerObject["uid"].(string),
				Controller:         &truth,
				BlockOwnerDeletion: &truth,
			}},
		},
		Spec: serviceSpec{
			Type:     spec["type"].(string),
			Selector: spec["selector"].(map[string]string),
			Ports: []servicePort{{
				Name:       portObject["name"].(string),
				Port:       portObject["port"].(int),
				TargetPort: portObject["targetPort"],
				Protocol:   portObject["protocol"].(string),
			}},
		},
	}
	f.svcObjects = append(f.svcObjects, object)
	f.services = append(f.services, created)
	f.pods = append(f.pods, pod{
		Metadata: objectMeta{Name: name + "-pod", Labels: meta["labels"].(map[string]string)},
		Status: podStatus{
			Phase:      "Running",
			PodIP:      "10.42.0.20",
			Conditions: []condition{{Type: "Ready", Status: "True"}},
		},
	})
	f.slices = append(f.slices, endpointSlice{
		Metadata: objectMeta{Name: name + "-slice", Labels: map[string]string{
			"kubernetes.io/service-name": name,
		}},
		Endpoints: []sliceEndpoint{{
			Addresses:  []string{"10.42.0.20"},
			Conditions: endpointConditions{Ready: &truth},
		}},
	})
	return created, nil
}

func (f *fakeKube) deleteJob(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedJobs = append(f.deletedJobs, name)
	for i, item := range f.jobs {
		if item.Metadata.Name == name {
			f.jobs = append(f.jobs[:i], f.jobs[i+1:]...)
			break
		}
	}
	f.pods = slices.DeleteFunc(f.pods, func(item pod) bool { return sessionPrefix+item.Metadata.Labels[labelSession] == name })
	return nil
}

func (f *fakeKube) deleteService(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deletedServices = append(f.deletedServices, name)
	for i, item := range f.services {
		if item.Metadata.Name == name {
			f.services = append(f.services[:i], f.services[i+1:]...)
			break
		}
	}
	return nil
}

type fakeHealth struct {
	state sessionHealth
	err   error
}

func (f fakeHealth) probe(context.Context, string) (sessionHealth, error) {
	return f.state, f.err
}

// testWad lays down the scenario tree the allocator scans, since what it offers
// is now what the node's volume holds rather than a list it was given.
func testWad(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, name := range []string{"fighter", "td"} {
		dir := filepath.Join(root, "scenario", name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "scenario.toml"), []byte("[regions]\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func testAllocatorConfig(t *testing.T) allocatorConfig {
	t.Helper()
	return allocatorConfig{
		Workload: workloadConfig{
			Namespace: "vif",
			Image:     "docker.io/library/vif:test",
			Players:   4,
			Size:      sizeFirst,
			LogLevel:  "info",
			Scenario:  "fighter",
			FirstJoin: "90s",
			Empty:     "90s",
			Drain:     "20s",
		},
		JoinHost:       "play.example.com",
		RoutePort:      7777,
		SessionsMax:    10,
		PlayersMax:     8,
		BotsMax:        3,
		LogLevels:      []string{"debug", "info", "warn", "error"},
		WadDir:         testWad(t),
		ReadyTimeout:   100 * time.Millisecond,
		PollInterval:   time.Millisecond,
		CleanupTimeout: 100 * time.Millisecond,
	}
}

func TestCreateSessionOwnsItsService(t *testing.T) {
	kube := &fakeKube{}
	controller := newAllocator(kube, fakeHealth{state: sessionHealth{
		Live: true, Ready: true, Capacity: 4, Phase: "waiting",
	}}, testAllocatorConfig(t))
	controller.newID = func() (string, error) { return "abc123", nil }

	created, err := controller.createSession(context.Background(), sessionRequest{}, controller.limits())
	if err != nil {
		t.Fatal(err)
	}
	if created.ID != "abc123" || !created.Routable || created.JoinTarget != "vif://play.example.com:7777/abc123" {
		t.Fatalf("unexpected session: %+v", created)
	}
	if len(kube.svcObjects) != 1 {
		t.Fatalf("created %d Services, want 1", len(kube.svcObjects))
	}
	meta := kube.svcObjects[0]["metadata"].(map[string]any)
	owner := meta["ownerReferences"].([]any)[0].(map[string]any)
	if owner["uid"] != "uid-vif-session-abc123" || owner["blockOwnerDeletion"] != true {
		t.Fatalf("unexpected owner reference: %#v", owner)
	}
}

// A finished Job counts until the router removes it, as the quota counts it; a Job
// that is not the fleet's does not.
func TestCreateSessionRefusesFullFleetBeforeCreatingJob(t *testing.T) {
	kube := &fakeKube{jobs: []job{{Metadata: objectMeta{Name: "vif-other"}}}}
	for i := range 9 {
		id := fmt.Sprintf("%016x", i)
		kube.jobs = append(kube.jobs, job{Metadata: objectMeta{Name: sessionPrefix + id, Labels: sessionLabels(id)}})
	}
	controller := newAllocator(kube, fakeHealth{}, testAllocatorConfig(t))
	if _, err := controller.createTransaction(context.Background(), controller.cfg.Workload); err != nil {
		t.Fatalf("the tenth session was refused: %v", err)
	}
	kube.jobs[len(kube.jobs)-1].Status.Succeeded = 1

	_, err := controller.createSession(context.Background(), sessionRequest{}, controller.limits())
	if !errors.Is(err, errFleetFull) {
		t.Fatalf("got %v, want fleet full", err)
	}
	if len(kube.jobObjects) != 1 {
		t.Fatalf("allocator created %d Jobs, want the tenth alone", len(kube.jobObjects))
	}
}

// TestASessionIsRemovedOnceItsPodHasEnded: a session whose pod exited loses its Job
// and Service at the keeper's next pass, not its Job's TTL, and the room the listing
// names is the room a create is checked against, before the pass and after it; one
// whose pod still drains, its Job past its deadline, is kept to its end.
func TestASessionIsRemovedOnceItsPodHasEnded(t *testing.T) {
	ctx := context.Background()
	kube := &fakeKube{}
	cfg := testAllocatorConfig(t)
	cfg.SessionsMax = 3
	controller := newAllocator(kube, fakeHealth{state: sessionHealth{Live: true, Ready: true, Capacity: 4}}, cfg)
	ids := []string{"00000000000000e1", "00000000000000e2", "00000000000000e3"}
	for _, id := range ids {
		controller.newID = func() (string, error) { return id, nil }
		if _, err := controller.createSession(ctx, sessionRequest{}, controller.limits()); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(25 * time.Second).UTC().Format(time.RFC3339)
	kube.mu.Lock()
	kube.jobs[0].Status.Succeeded, kube.pods[0].Status.Phase = 1, "Succeeded"
	kube.jobs[1].Status.Failed, kube.pods[1].Metadata.DeletionTimestamp = 1, &deadline
	kube.mu.Unlock()
	server := testServer(controller)
	controller.newID = func() (string, error) { return "00000000000000e4", nil }
	for pass := range 2 {
		listing := listed(t, server)
		_, err := controller.createSession(ctx, sessionRequest{}, controller.limits())
		if room := listing.Limits.SessionsRoom; len(listing.Sessions) != 2 || room != pass || errors.Is(err, errFleetFull) != (room == 0) {
			t.Fatalf("pass %d: %d session(s) listed with room for %d, a create answered %v; want the two not ended, room as the create found",
				pass, len(listing.Sessions), room, err)
		}
		controller.keepPass(ctx, map[string]time.Time{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if !slices.Equal(kube.deletedJobs, []string{sessionPrefix + ids[0]}) || !slices.Equal(kube.deletedServices, kube.deletedJobs) {
			t.Fatalf("pass %d removed Jobs %v and Services %v; want the ended session's alone", pass, kube.deletedJobs, kube.deletedServices)
		}
	}
}

// TestADrainingSessionIsListedEndingWithItsDeadline: a pod being deleted is still
// read, and listed as ending, taking nobody and unroutable, its countdown the sooner
// of its own and its deletion's deadline; a session whose pod exited is listed no
// longer, though its Job is not marked finished yet.
func TestADrainingSessionIsListedEndingWithItsDeadline(t *testing.T) {
	ctx := context.Background()
	kube := &fakeKube{}
	controller := newAllocator(kube, fakeHealth{state: sessionHealth{Live: true, Ready: true, Capacity: 4}}, testAllocatorConfig(t))
	for _, id := range []string{"00000000000000d1", "00000000000000d2"} {
		controller.newID = func() (string, error) { return id, nil }
		if _, err := controller.createSession(ctx, sessionRequest{}, controller.limits()); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(25 * time.Second).UTC().Format(time.RFC3339)
	kube.mu.Lock()
	kube.pods[0].Metadata.DeletionTimestamp, kube.pods[1].Status.Phase = &deadline, "Succeeded"
	kube.mu.Unlock()
	for reported, want := range map[sessionHealth]time.Duration{
		{Live: true, Ready: true, Capacity: 4, Phase: "occupied"}:                 25 * time.Second,
		{Live: true, Capacity: 4, Phase: "draining", ExpiresIn: "15s", Guests: 2}: 15 * time.Second,
	} {
		controller.health = fakeHealth{state: reported}
		sessions, err := controller.listSessions(ctx)
		if err != nil || len(sessions) != 1 || sessions[0].ID != "00000000000000d1" {
			t.Fatalf("a %s pod being deleted beside an exited one lists %+v, %v; want the draining one alone", reported.Phase, sessions, err)
		}
		left, err := time.ParseDuration(sessions[0].State.ExpiresIn)
		if st := sessions[0].State; err != nil || st.Phase != "draining" || st.Ready || sessions[0].Routable ||
			left > want || left < want-2*time.Second {
			t.Errorf("a %s pod being deleted is listed %+v, routable %t; want it draining, taking nobody, ending in %s",
				reported.Phase, st, sessions[0].Routable, want)
		}
	}
}

// TestAReportNobodyCanReadIsListedInOneLine: why a pod's report could not be read quotes
// it, and reaches the listing as one line within its bound.
func TestAReportNobodyCanReadIsListedInOneLine(t *testing.T) {
	controller := newAllocator(&fakeKube{}, fakeHealth{state: sessionHealth{Live: true, Ready: true}}, testAllocatorConfig(t))
	if _, err := controller.createSession(t.Context(), sessionRequest{}, controller.limits()); err != nil {
		t.Fatal(err)
	}
	_, err := parseHealth([]byte(strings.Repeat("x", maxHealthResponse)))
	controller.health = fakeHealth{err: err}
	sessions, err := controller.listSessions(t.Context())
	if err != nil || len(sessions) != 1 {
		t.Fatalf("listed %+v, %v", sessions, err)
	}
	if why := sessions[0].State.Reason; len(why) > link.PlainLineMax || !strings.HasPrefix(why, "health unavailable: ") {
		t.Errorf("a report nobody can read is listed by a reason of %d bytes, %.60q", len(why), why)
	}
}

// TestASessionBeingDeletedIsListedDrainingUntilItsPodIsGone: a session whose Job is
// being deleted, its Service gone ahead of it, stays listed while its pod drains:
// draining, taking nobody, unroutable, ending by the pod's deadline and holding its
// one place in the fleet. No dial reaches it, and with no pod left it is listed no more.
func TestASessionBeingDeletedIsListedDrainingUntilItsPodIsGone(t *testing.T) {
	ctx := context.Background()
	kube := &fakeKube{}
	cfg := testAllocatorConfig(t)
	controller := newAllocator(kube, fakeHealth{state: sessionHealth{Live: true, Ready: true, Capacity: 4, Phase: "occupied"}}, cfg)
	created, err := controller.createSession(ctx, sessionRequest{}, controller.limits())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	asked, deadline := now.Format(time.RFC3339), now.Add(25*time.Second).Format(time.RFC3339)
	kube.mu.Lock()
	// The slice is left as it was: the pod's own deletion is what takes it off the routes.
	kube.jobs[0].Metadata.DeletionTimestamp, kube.pods[0].Metadata.DeletionTimestamp, kube.services = &asked, &deadline, nil
	kube.mu.Unlock()
	sessions, err := controller.listSessions(ctx)
	if room, roomErr := controller.sessionsRoom(ctx); err != nil || roomErr != nil || len(sessions) != 1 || room != cfg.SessionsMax-1 {
		t.Fatalf("a session being deleted lists %+v (%v) beside room for %d (%v); want it listed, holding one of %d places",
			sessions, err, room, roomErr, cfg.SessionsMax)
	}
	left, err := time.ParseDuration(sessions[0].State.ExpiresIn)
	if row := sessions[0]; err != nil || row.ID != created.ID || row.State.Phase != "draining" || row.State.Ready || row.Routable ||
		left > 25*time.Second || left < 23*time.Second {
		t.Fatalf("a session being deleted is listed %+v; want it draining, taking nobody, unroutable, ending in 25s", row)
	}
	for _, kind := range []network.AdmissionKind{network.AdmitPlay, network.AdmitWatch} {
		if ip, err := controller.routeSession(ctx, created.ID, kind); err == nil {
			t.Fatalf("a dial to %s a session being deleted reached %q", kind, ip)
		}
	}
	kube.mu.Lock()
	kube.pods = nil
	kube.mu.Unlock()
	if sessions, err := controller.listSessions(ctx); err != nil || len(sessions) != 0 {
		t.Fatalf("a session being deleted with no pod left lists %+v, %v; want it gone", sessions, err)
	}
}

func TestCreateSessionRollsBackJobWhenServiceFails(t *testing.T) {
	kube := &fakeKube{createServiceErr: fmt.Errorf("admission failed")}
	controller := newAllocator(kube, fakeHealth{}, testAllocatorConfig(t))
	controller.newID = func() (string, error) { return "rollback", nil }

	if _, err := controller.createSession(context.Background(), sessionRequest{}, controller.limits()); err == nil {
		t.Fatal("expected Service failure")
	}
	if len(kube.deletedJobs) != 1 || kube.deletedJobs[0] != "vif-session-rollback" {
		t.Fatalf("deleted Jobs = %v", kube.deletedJobs)
	}
}

func TestCreateSessionCancellationRollsBackWithoutBecomingReadinessFailure(t *testing.T) {
	kube := &fakeKube{}
	controller := newAllocator(kube, fakeHealth{state: sessionHealth{Live: true}}, testAllocatorConfig(t))
	controller.newID = func() (string, error) { return "canceled", nil }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := controller.createSession(ctx, sessionRequest{}, controller.limits())
	if !errors.Is(err, context.Canceled) || errors.Is(err, errSessionNotReady) {
		t.Fatalf("error = %v, want context cancellation only", err)
	}
	if len(kube.deletedServices) != 1 || len(kube.deletedJobs) != 1 {
		t.Fatalf("cleanup deleted Services=%v Jobs=%v", kube.deletedServices, kube.deletedJobs)
	}
}

func TestReconcileDeletesPartialAndOrphanObjects(t *testing.T) {
	truth := true
	validJob := job{Metadata: objectMeta{
		Name: "vif-session-valid", Namespace: "vif", UID: "uid-valid", Labels: sessionLabels("valid"),
	}}
	kube := &fakeKube{
		jobs: []job{
			validJob,
			{Metadata: objectMeta{Name: "vif-session-partial", UID: "uid-partial", Labels: sessionLabels("partial")}},
		},
		services: []service{
			{Metadata: objectMeta{
				Name: "vif-session-valid", Namespace: "vif", Labels: sessionLabels("valid"),
				OwnerReferences: []ownerReference{{APIVersion: "batch/v1", Kind: "Job", Name: "vif-session-valid", UID: "uid-valid", Controller: &truth, BlockOwnerDeletion: &truth}},
			}, Spec: serviceSpec{
				Type:     "ClusterIP",
				Selector: map[string]string{labelSession: "valid"},
				Ports:    []servicePort{{Name: "game", Port: 7777, TargetPort: "game", Protocol: "TCP"}},
			}},
			{Metadata: objectMeta{Name: "vif-session-orphan", Labels: sessionLabels("orphan")}},
		},
	}
	controller := newAllocator(kube, fakeHealth{}, testAllocatorConfig(t))

	result, err := controller.reconcile(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.JobsDeleted != 1 || result.ServicesDeleted != 1 {
		t.Fatalf("unexpected reconciliation result: %+v", result)
	}
	if len(kube.deletedJobs) != 1 || kube.deletedJobs[0] != "vif-session-partial" {
		t.Fatalf("deleted Jobs = %v", kube.deletedJobs)
	}
	if len(kube.deletedServices) != 1 || kube.deletedServices[0] != "vif-session-orphan" {
		t.Fatalf("deleted Services = %v", kube.deletedServices)
	}
}

func TestReadyAddressesStayScopedToTheirService(t *testing.T) {
	ready := true
	items := []endpointSlice{
		{
			Metadata: objectMeta{Labels: map[string]string{
				"kubernetes.io/service-name": "vif-session-one",
			}},
			Endpoints: []sliceEndpoint{{
				Addresses:  []string{"10.42.0.20"},
				Conditions: endpointConditions{Ready: &ready},
			}},
		},
		{
			Metadata: objectMeta{Labels: map[string]string{
				"kubernetes.io/service-name": "vif-session-two",
			}},
			Endpoints: []sliceEndpoint{{
				Addresses:  []string{"10.42.0.21"},
				Conditions: endpointConditions{Ready: &ready},
			}},
		},
	}

	addresses := readyAddressesByService(items)
	if !addresses["vif-session-one"]["10.42.0.20"] || addresses["vif-session-one"]["10.42.0.21"] {
		t.Fatalf("unexpected first Service addresses: %v", addresses["vif-session-one"])
	}
	if !addresses["vif-session-two"]["10.42.0.21"] || addresses["vif-session-two"]["10.42.0.20"] {
		t.Fatalf("unexpected second Service addresses: %v", addresses["vif-session-two"])
	}
}

// TestADialThatOnlyWatchesReachesAGameNotASeat: a full session refuses a join
// before its pod is dialed and is still a spectator's to reach, who takes no seat;
// one in its lobby is a join's alone, and refuses a spectator the same way.
func TestADialThatOnlyWatchesReachesAGameNotASeat(t *testing.T) {
	controller := newAllocator(&fakeKube{}, fakeHealth{state: sessionHealth{Live: true, Ready: true, Capacity: 4}},
		testAllocatorConfig(t))
	created, err := controller.createSession(context.Background(), sessionRequest{}, controller.limits())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		state       sessionHealth
		play, watch network.RefusalCode // zero where the dial reaches the pod
	}{
		{sessionHealth{Live: true, Phase: "occupied", Clock: probe.ClockRunning, Tick: 90}, network.RefusalFull, 0},
		{sessionHealth{Live: true, Ready: true, Phase: "waiting", Clock: probe.ClockStopped}, 0, network.RefusalUnstarted},
	} {
		controller.health = fakeHealth{state: tc.state}
		for kind, refused := range map[network.AdmissionKind]network.RefusalCode{network.AdmitPlay: tc.play, network.AdmitWatch: tc.watch} {
			ip, err := controller.routeSession(context.Background(), created.ID, kind)
			if routed := err == nil && ip == "10.42.0.20"; refused == 0 && !routed ||
				refused != 0 && !errors.Is(err, &network.Refusal{Code: refused}) {
				t.Errorf("a dial to %s a %s session reached %q, %v; want refusal %d", kind, tc.state.Phase, ip, err, refused)
			}
		}
	}
}

// TestADialToASessionThatIsOverIsRefusedForGood: a session whose every pod is being
// deleted or has exited, or whose Job is finished, being deleted or gone, refuses a
// dial as ended on either route, which no retry passes. One whose pod is still
// starting is out of reach, to be asked again, and a standing one's spectators are
// told it is starting again.
func TestADialToASessionThatIsOverIsRefusedForGood(t *testing.T) {
	const id = "00000000000000c1"
	ctx := context.Background()
	stamp := time.Now().UTC().Format(time.RFC3339)
	held := func(mark func(*job)) *job {
		item := &job{Metadata: objectMeta{Name: sessionPrefix + id, Labels: sessionLabels(id)}}
		mark(item)
		return item
	}
	live := held(func(*job) {})
	in := func(phase string, deleting bool) pod {
		item := pod{Metadata: objectMeta{Name: sessionPrefix + id + "-pod", Labels: sessionLabels(id)},
			Status: podStatus{Phase: phase, PodIP: "10.42.0.20", Conditions: []condition{{Type: "Ready", Status: "True"}}}}
		if deleting {
			item.Metadata.DeletionTimestamp = &stamp
		}
		return item
	}
	var ending *allocator
	for _, tc := range []struct {
		name string
		job  *job
		pod  pod
		over bool
	}{
		{"a pod being deleted", live, in("Running", true), true},
		{"a pod that exited", live, in("Succeeded", false), true},
		{"a finished Job whose pod is not told yet", held(func(j *job) { j.Status.Failed = 1 }), in("Pending", false), true},
		{"a Job being deleted whose pod is not told yet", held(func(j *job) { j.Metadata.DeletionTimestamp = &stamp }), in("Pending", false), true},
		{"a Job gone whose pod is not told yet", nil, in("Pending", false), true},
		{"a pod still starting", live, in("Pending", false), false},
	} {
		kube := &fakeKube{pods: []pod{tc.pod}}
		if tc.job != nil {
			kube.jobs = []job{*tc.job}
		}
		controller := newAllocator(kube, fakeHealth{state: sessionHealth{Live: true, Ready: true, Capacity: 4}}, testAllocatorConfig(t))
		if ending == nil {
			ending = controller
		}
		for _, kind := range []network.AdmissionKind{network.AdmitPlay, network.AdmitWatch} {
			_, err := controller.routeSession(ctx, id, kind)
			if final := err != nil && err.Error() == errSessionEnded.Error() && network.RetryOf(err) == network.RetryNever; final != tc.over ||
				!tc.over && (!errors.Is(err, errSessionUnroutable) || network.RetryOf(err) != network.RetryLater) {
				t.Errorf("%s: a dial to %s was answered %v; want it ended for good %t, else out of reach for a retry", tc.name, kind, err, tc.over)
			}
		}
	}
	// A standing session is made again under its name, so its spectators wait for it.
	ending.cfg.Standing = []standingEntry{{ID: id}}
	if _, err := ending.routeSession(ctx, id, network.AdmitWatch); err != errFeedOver {
		t.Errorf("a watch of a standing session whose pod is being deleted was answered %v, want %v", err, errFeedOver)
	}
	if _, err := ending.routeSession(ctx, id, network.AdmitPlay); err != errSessionEnded {
		t.Errorf("a join of a standing session whose pod is being deleted was answered %v, want %v", err, errSessionEnded)
	}
	ending.cfg.Standing = nil
	game := startPod(t)
	for route, addr := range map[string]string{
		"front door":    startFrontDoor(t, ending, newHolds(1), network.NewAdmissionLimiter(), game),
		"browser route": startBrowserRoute(t, ending, newHolds(1), game) + id,
	} {
		if err := join(addr, id); err == nil || !strings.HasSuffix(err.Error(), ": this game has ended") || network.RetryOf(err) != network.RetryNever {
			t.Errorf("over the %s a dialer of a session whose pod is being deleted read %v; want it told the game has ended, for good", route, err)
		}
	}
	if n := game.accepted.Load(); n != 0 {
		t.Fatalf("dials to a session that is over reached its pod %d time(s)", n)
	}
}

// An occupied game reports no countdown, so the page's clock is the Job's deadline;
// a game countdown that ends sooner still wins. Decoded as the API sends a Job.
func TestASessionExpiresOnTheSoonerOfItsCountdownAndItsJobDeadline(t *testing.T) {
	var item job
	body := `{"spec":{"activeDeadlineSeconds":14400},"status":{"startTime":"2026-09-11T12:00:00Z"}}`
	if err := json.Unmarshal([]byte(body), &item); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 9, 11, 15, 0, 0, 0, time.UTC)
	for reported, want := range map[string]string{"": "1h0m0s", "1m30s": "1m30s", "2h0m0s": "1h0m0s"} {
		if got := expiresIn(reported, item, now); got != want {
			t.Errorf("game reported %q: expires_in %q, want %q", reported, got, want)
		}
	}
}

// TestARequestedRosterLevelAndScenarioReachTheJob is the point of accepting them: a
// choice the pod did not run would make the page's controls decoration.
func TestARequestedRosterLevelAndScenarioReachTheJob(t *testing.T) {
	kube := &fakeKube{}
	controller := newAllocator(kube, fakeHealth{state: sessionHealth{
		Live: true, Ready: true, Capacity: 2, Phase: "waiting",
	}}, testAllocatorConfig(t))
	controller.newID = func() (string, error) { return "chosen", nil }

	created, err := controller.createSession(context.Background(),
		sessionRequest{Players: 2, Bots: 1, LogLevel: "debug", Scenario: "td", Size: "120x40"}, controller.limits())
	if err != nil {
		t.Fatal(err)
	}
	if created.Scenario != "td" || created.Size != "120x40" {
		t.Fatalf("the session reports scenario %q size %q, want what it asked for", created.Scenario, created.Size)
	}
	if len(kube.jobObjects) != 1 {
		t.Fatalf("created %d Jobs, want 1", len(kube.jobObjects))
	}
	encoded, err := json.Marshal(kube.jobObjects[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"-players","2","-bot","1"`, `"-lv","debug"`,
		`"-config-dir","/wad","-s","td"`, `"-check","-config-dir","/wad","-s","td"`, `"-size","120x40"`} {
		if !strings.Contains(string(encoded), want) {
			t.Fatalf("the Job does not carry %s: %s", want, encoded)
		}
	}
}

// TestASessionRequestOutsideTheOpenedBoundsIsRefused keeps an anonymous caller
// inside what the operator configured. Refused rather than clamped: a session handed
// a roster it did not ask for is harder to notice than a request that failed.
func TestASessionRequestOutsideTheOpenedBoundsIsRefused(t *testing.T) {
	controller := newAllocator(&fakeKube{}, fakeHealth{}, testAllocatorConfig(t))
	for _, request := range []sessionRequest{
		{Players: 9},
		{Players: -1},
		{Bots: -1},
		{Players: 8, Bots: 4}, // past bots_max
		{Players: 2, Bots: 2}, // no seat left for a person
		{LogLevel: "trace"},
		{LogLevel: "shout"},
		{Scenario: "blank"},
		{Scenario: "../etc"},
		{Size: "wide"},
		{Size: "1x3"},     // a screen that leaves no game area
		{Size: "3000x40"}, // wider than a map can be
		{Size: "400x400"}, // more cells than a map can hold
		{Size: "0120x40"},
	} {
		if _, err := controller.createSession(context.Background(), request, controller.limits()); !errors.Is(err, errRequestRefused) {
			t.Fatalf("createSession(%+v) returned %v, want a refusal", request, err)
		}
	}
}

// TestTheFleetSeatsItsOwnBotsOnAMapTheySizeUpTo: a bot is a world of its own, whose
// cost was measured on a 120x40 screen, so a request for the session's own bots is
// refused on a larger screen or a scenario fixing a larger map, and one for none
// is not.
func TestTheFleetSeatsItsOwnBotsOnAMapTheySizeUpTo(t *testing.T) {
	cfg := testAllocatorConfig(t)
	controller := newAllocator(&fakeKube{}, fakeHealth{}, cfg)
	if err := os.WriteFile(filepath.Join(cfg.WadDir, "scenario", "td", "scenario.toml"),
		[]byte("[map]\nfixed = \"500x250\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for request, refused := range map[sessionRequest]bool{
		{Bots: 1}: false, {Bots: 1, Size: "120x40"}: false, {Bots: 1, Size: "121x40"}: true,
		{Bots: 1, Scenario: "td"}: true, {Scenario: "td"}: false, {Size: "200x60"}: false,
	} {
		if _, err := controller.resolve(request, controller.limits()); errors.Is(err, errRequestRefused) != refused {
			t.Errorf("resolve(%+v) returned %v; want refused %t", request, err, refused)
		}
	}
}

// TestACreateTheQuotaHasNoRoomForIsRefusedAsFleetFull: a session whose envelope the
// namespace's quota cannot hold beside what it counts used is refused before any
// Job is made, since the API server would take the Job and never run its pod.
func TestACreateTheQuotaHasNoRoomForIsRefusedAsFleetFull(t *testing.T) {
	var quota resourceQuota
	quota.Status.Hard = map[string]string{"requests.cpu": "1", "requests.memory": "960Mi", "limits.cpu": "5", "limits.memory": "4800Mi"}
	quota.Status.Used = map[string]string{"requests.cpu": "900m", "requests.memory": "864Mi", "limits.cpu": "4500m", "limits.memory": "4320Mi"}
	kube := &fakeKube{quotas: []resourceQuota{quota}}
	controller := newAllocator(kube, fakeHealth{state: sessionHealth{Live: true, Ready: true, Capacity: 4}}, testAllocatorConfig(t))
	if _, err := controller.createSession(context.Background(), sessionRequest{Bots: 1}, controller.limits()); !errors.Is(err, errFleetFull) {
		t.Fatalf("a session of one bot past the quota returned %v; want the fleet full", err)
	}
	if len(kube.jobObjects) != 0 {
		t.Fatalf("made %d Jobs the quota would not run", len(kube.jobObjects))
	}
	if _, err := controller.createSession(context.Background(), sessionRequest{}, controller.limits()); err != nil {
		t.Fatalf("the session the quota has room for: %v", err)
	}
}

// TestAScenarioPlayerRangeBoundsTheRequest: a requested roster outside what the
// scenario states is refused, as one outside what the operator opened is, and an
// omitted one is the default moved into the scenario's range.
func TestAScenarioPlayerRangeBoundsTheRequest(t *testing.T) {
	cfg := testAllocatorConfig(t)
	controller := newAllocator(&fakeKube{}, fakeHealth{}, cfg)
	entry := filepath.Join(cfg.WadDir, "scenario", "td", "scenario.toml")
	if err := os.WriteFile(entry, []byte("min_players = 2\nmax_players = 3\n[regions]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, request := range []sessionRequest{
		{Scenario: "td", Players: 1},
		{Scenario: "td", Players: 4},
		{Scenario: "td", Players: 3, Bots: 3},
	} {
		if _, err := controller.resolve(request, controller.limits()); !errors.Is(err, errRequestRefused) {
			t.Errorf("resolve(%+v) returned %v, want a refusal", request, err)
		}
	}
	if w, err := controller.resolve(sessionRequest{Scenario: "td", Bots: 2}, controller.limits()); err != nil || w.Players != 3 {
		t.Errorf("an omitted roster on td resolved to %d players (%v); want the default 4 brought to 3", w.Players, err)
	}
	if err := os.WriteFile(entry, []byte("min_players = 9\n[regions]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := controller.resolve(sessionRequest{Scenario: "td"}, controller.limits()); !errors.Is(err, errRequestRefused) {
		t.Errorf("a scenario needing more players than the fleet opens resolved: %v", err)
	}
}

// TestABotRefusalNamesWhatLeavesNoSeat: where no bot fits, the refusal says what
// leaves none, never a range from 0 to 0.
func TestABotRefusalNamesWhatLeavesNoSeat(t *testing.T) {
	cfg := testAllocatorConfig(t)
	entry := filepath.Join(cfg.WadDir, "scenario", "td", "scenario.toml")
	if err := os.WriteFile(entry, []byte("max_players = 1\n[regions]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	refusal := func(cfg allocatorConfig, request sessionRequest) string {
		controller := newAllocator(&fakeKube{}, fakeHealth{}, cfg)
		_, err := controller.resolve(request, controller.limits())
		if !errors.Is(err, errRequestRefused) {
			t.Fatalf("resolve(%+v) returned %v, want a refusal", request, err)
		}
		return err.Error()
	}
	for request, want := range map[sessionRequest]string{
		{Scenario: "td", Bots: 1}: "scenario td seats one player, so no bot joins it",
		{Players: 1, Bots: 1}:     "keeps its seat for the person who asked",
		{Players: 4, Bots: 4}:     "between 0 and 3 for 4 players",
	} {
		if got := refusal(cfg, request); !strings.Contains(got, want) {
			t.Errorf("resolve(%+v) refused with %q, want %q", request, got, want)
		}
	}
	cfg.BotsMax = 0
	if got := refusal(cfg, sessionRequest{Players: 4, Bots: 1}); !strings.HasSuffix(got, "this fleet seats no bot") {
		t.Errorf("a fleet opening no bot seat refused with %q", got)
	}
}

// TestWhatAScenarioStatesComesFromItsEntry reads each one from the file the game
// reads, the embedded fallback standing in for fighter where the volume lacks it.
// An entry that states none, or whose preamble overruns the scan, is still offered.
func TestWhatAScenarioStatesComesFromItsEntry(t *testing.T) {
	cfg := testAllocatorConfig(t)
	controller := newAllocator(&fakeKube{}, fakeHealth{}, cfg)
	if got := controller.limits().Descriptions; got != nil {
		t.Fatalf("entries stating no description gave %v", got)
	}

	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(cfg.WadDir, "scenario", name, "scenario.toml"),
			[]byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("td", "# towers\ndescription = \"  Hold the line.  \"\nmin_players = 0\n\n[map]\nfixed = \"500x250\"\n\n"+
		"[regions.td]\ndescription = \"not this\"\nfixed = \"9x9\"\nmax_players = 2\n")
	if got := controller.limits().Descriptions; len(got) != 1 || got["td"] != "Hold the line." {
		t.Fatalf("descriptions = %v; want td's own, trimmed", got)
	}
	if got := controller.limits().FixedMaps; len(got) != 1 || got["td"] != "500x250" {
		t.Fatalf("fixed maps = %v; want td's [map] fixed alone", got)
	}
	if limits := controller.limits(); len(limits.MinPlayers) != 1 || limits.MinPlayers["td"] != 0 || limits.MaxPlayers != nil {
		t.Fatalf("player ranges = %v..%v; want td's top-level min_players alone", limits.MinPlayers, limits.MaxPlayers)
	}

	if err := os.RemoveAll(filepath.Join(cfg.WadDir, "scenario", "fighter")); err != nil {
		t.Fatal(err)
	}
	embedded, err := fs.ReadFile(asset.FighterScenario, asset.FighterScenarioEntry)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := preamble(embedded)["description"].(string)
	if want == "" {
		t.Fatal("the embedded scenario states no description")
	}
	if got := controller.limits().Descriptions["fighter"]; got != want {
		t.Errorf("fighter off the volume is described as %q; want the embedded %q", got, want)
	}

	write("td", "description = \"late\"\n"+strings.Repeat("# padding\n", describeScan/10+1))
	if got := controller.limits().Descriptions["td"]; got != "late" {
		t.Errorf("a long preamble's leading description = %q; want it read", got)
	}
	write("td", strings.Repeat("# padding\n", describeScan/10+1)+"description = \"late\"\n")
	limits := controller.limits()
	if _, ok := limits.Descriptions["td"]; ok || !slices.Contains(limits.Scenarios, "td") {
		t.Errorf("a description past the scan gave %v over %v; want td offered, undescribed",
			limits.Descriptions, limits.Scenarios)
	}
	write("td", "description = [\"not\", \"text\"]\n")
	if got, ok := controller.limits().Descriptions["td"]; ok {
		t.Errorf("a non-string description gave %q", got)
	}
}

// TestScenariosFollowTheVolume is why the list is not configuration: the node's
// tree is replaced by rename under a running allocator, so what is offered has to
// be read when asked, a group's included. The default is offered whatever the
// volume says.
func TestScenariosFollowTheVolume(t *testing.T) {
	cfg := testAllocatorConfig(t)
	controller := newAllocator(&fakeKube{}, fakeHealth{}, cfg)
	if got := controller.limits().Scenarios; !slices.Equal(got, []string{"fighter", "td"}) {
		t.Fatalf("scenarios = %v; want the volume's two", got)
	}

	if err := os.MkdirAll(filepath.Join(cfg.WadDir, "scenario", "base", "added"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := controller.limits().Scenarios; slices.Contains(got, "added") {
		t.Errorf("a directory with no %s was offered: %v", "scenario.toml", got)
	}
	if err := os.WriteFile(filepath.Join(cfg.WadDir, "scenario", "base", "added", "scenario.toml"),
		[]byte("[regions]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := controller.limits().Scenarios; !slices.Contains(got, "added") {
		t.Errorf("a scenario installed under a running allocator was not offered: %v", got)
	}

	controller.cfg.WadDir = filepath.Join(cfg.WadDir, "gone")
	if got := controller.limits().Scenarios; !slices.Equal(got, []string{"fighter"}) {
		t.Errorf("an unreadable volume gave %v; want the default alone", got)
	}
}

// TestTheListingNamesWhatBoundsAnAddress: the limits name what a lobby cannot count,
// the spectators one address may be in a session, the session's most where no share of
// it is set, and the joins one address may make a minute.
func TestTheListingNamesWhatBoundsAnAddress(t *testing.T) {
	for each, want := range map[int]int{4: 4, 0: 256} {
		cfg := testAllocatorConfig(t)
		cfg.Spectators, cfg.SpectatorsPerAddress, cfg.ClientJoins = 256, each, 20
		if got := newAllocator(&fakeKube{}, fakeHealth{}, cfg).limits(); got.SpectatorsPerAddress != want || got.ClientJoins != 20 {
			t.Errorf("-spectators-per-address %d of 256 lists %d, and -client-joins 20 lists %d", each, got.SpectatorsPerAddress, got.ClientJoins)
		}
	}
}
