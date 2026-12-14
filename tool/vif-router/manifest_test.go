package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
)

func TestBuildJobUsesFixedSessionShape(t *testing.T) {
	cfg := workloadConfig{
		Namespace: "vif",
		Image:     "docker.io/library/vif:revision",
		Players:   4,
		Size:      "120x40",
		Scenario:  "fighter",
		FirstJoin: "90s",
		Empty:     "90s",
		Drain:     "20s",
		Lifetime:  15 * time.Minute,
	}
	encoded, err := json.Marshal(buildJob("abc123", cfg))
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	for _, want := range []string{
		`"name":"vif-session-abc123"`,
		`"image":"docker.io/library/vif:revision"`,
		`"backoffLimit":0`,
		`"activeDeadlineSeconds":900`,
		`"ttlSecondsAfterFinished":120`,
		`"terminationGracePeriodSeconds":30`,
		`"-name","abc123"`,
		`"-authority","host","-no-cheats"`,
		`"-l=/var/log/vif-fleet","-log-session-id=abc123"`,
		`{"mountPath":"/var/log/vif-fleet","name":"fleet-logs"}`,
		`{"mountPath":"/wad/scenario","name":"fleet-wad","readOnly":true,"subPath":"scenario"}`,
		`{"name":"fleet-wad","persistentVolumeClaim":{"claimName":"vif-fleet-wad","readOnly":true}}`,
		`"-config-dir","/wad","-s","fighter"`,
		`"args":["-check","-config-dir","/wad","-s","fighter"]`,
		`"envFrom":[{"configMapRef":{"name":"vif-session-env","optional":true}}]`,
		`"automountServiceAccountToken":false`,
		`"readOnlyRootFilesystem":true`,
		`"runAsNonRoot":true`,
		`"capabilities":{"drop":["ALL"]}`,
		`"seccompProfile":{"type":"RuntimeDefault"}`,
		`"-first-join","90s"`,
		`"-empty","90s"`,
		`"-drain","20s"`,
		`"-size","120x40"`,
		`"annotations":{"vif.lixenwraith.dev/scenario":"fighter","vif.lixenwraith.dev/size":"120x40"}`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Job JSON does not contain %s", want)
		}
	}
	for _, unwanted := range []string{`"-log-stdout"`, `"hostPath"`, `"logwisp"`} {
		if strings.Contains(text, unwanted) {
			t.Errorf("file-logging Job unexpectedly contains %s", unwanted)
		}
	}
	if got := strings.Count(text, `"mountPath":"/var/log/vif-fleet"`); got != 1 {
		t.Errorf("fleet log volume is mounted %d times, want exactly once", got)
	}
	// First passes no -size, which is what hands the map to the first person.
	first := cfg
	first.Size = sizeFirst
	if encoded, err := json.Marshal(buildJob("abc123", first)); err != nil || strings.Contains(string(encoded), `"-size"`) {
		t.Errorf("a first-guest Job names a -size (err %v)", err)
	}
	// The shared domain is a session's own and names no flag; player is asked of the pod.
	shown := cfg
	shown.SpectateDomain = parameter.SpectateDomainPlayer
	if encoded, err := json.Marshal(buildJob("abc123", shown)); err != nil || strings.Contains(text, `"-spectate-domain"`) ||
		!strings.Contains(string(encoded), `"-spectate-domain","player"`) {
		t.Errorf("a Job asks its pod for the player domain only where its router does (err %v)", err)
	}
	// The pod's grace follows its drain, so a longer drain is never cut short.
	long := cfg
	long.Drain = "45s"
	if encoded, err := json.Marshal(buildJob("abc123", long)); err != nil ||
		!strings.Contains(string(encoded), `"terminationGracePeriodSeconds":55`) {
		t.Errorf("a 45s drain's pod is not given 55s to end in (err %v)", err)
	}
	// A bot grows the session container by a seat's cost; none leaves it as it was.
	for bots, want := range map[int][]string{
		0: {`{"name":"GOMEMLIMIT","value":"448MiB"}`,
			`"resources":{"limits":{"cpu":"500m","memory":"480Mi"},"requests":{"cpu":"100m","memory":"96Mi"}}`},
		3: {`{"name":"GOMEMLIMIT","value":"544MiB"}`,
			`"resources":{"limits":{"cpu":"692m","memory":"576Mi"},"requests":{"cpu":"292m","memory":"192Mi"}}`},
	} {
		cfg.Bots = bots
		encoded, err := json.Marshal(buildJob("abc123", cfg))
		if err != nil {
			t.Fatal(err)
		}
		for _, envelope := range want {
			if !strings.Contains(string(encoded), envelope) {
				t.Errorf("a Job with %d bots does not contain %s", bots, envelope)
			}
		}
	}
}

// The Service is owned by its Job and reaches no further than the pod network: no
// NodePort, so a session is dialed only through the router.
func TestBuildServiceOwnsJobInsideTheCluster(t *testing.T) {
	object := buildService("abc123", "job-uid", workloadConfig{Namespace: "vif"})
	encoded, err := json.Marshal(object)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	for _, want := range []string{
		`"name":"vif-session-abc123"`,
		`"uid":"job-uid"`,
		`"controller":true`,
		`"blockOwnerDeletion":true`,
		`"type":"ClusterIP"`,
		`"targetPort":"game"`,
	} {
		if !strings.Contains(text, want) {
			t.Errorf("Service JSON does not contain %s", want)
		}
	}
	if strings.Contains(text, "nodePort") || strings.Contains(text, "externalTrafficPolicy") {
		t.Errorf("Service JSON reaches outside the cluster: %s", text)
	}
}
