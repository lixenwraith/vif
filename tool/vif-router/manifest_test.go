package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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

// TestTheRenderedSessionIsTheRoutersManifest: render-session.sh renders what the router
// builds under its defaults, the session's arguments, the check's, the envelope and
// the deadlines; it refuses a value the router would; and the six-bot ceiling's other
// copies, the LimitRange's memory and the script's, are the router's.
func TestTheRenderedSessionIsTheRoutersManifest(t *testing.T) {
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("no sh to run render-session.sh")
	}
	for name, value := range requiredVariables {
		t.Setenv(name, value)
	}
	router, err := parseConfig(nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	render := func(env []string, image string, players int, size string) (string, error) {
		cmd := exec.Command("sh", filepath.Join("..", "..", "deploy", "k3s", "render-session.sh"),
			"abc123", image, strconv.Itoa(players), size)
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH")}, env...) // the row's settings alone
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, stderr.String())
		}
		return string(out), err
	}
	for _, row := range []struct {
		env  []string
		edit func(*workloadConfig)
	}{
		{nil, func(*workloadConfig) {}},
		{[]string{"BOTS=3", "WATCH_ONLY=true", "SPECTATE_DOMAIN=player", "ADMIT=ticket:AAAA", "SCENARIO=td"}, func(w *workloadConfig) {
			w.Bots, w.WatchOnly, w.SpectateDomain, w.TicketKey, w.Scenario = 3, true, parameter.SpectateDomainPlayer, "AAAA", "td"
		}},
	} {
		workload := router.Allocator.Workload
		workload.Image, workload.Size = "vif:dev", "120x40"
		row.edit(&workload)
		rendered, err := render(row.env, workload.Image, workload.Players, workload.Size)
		if err != nil {
			t.Fatalf("%v: %v", row.env, err)
		}
		spec := buildJob("abc123", workload)["spec"].(map[string]any)
		pod := spec["template"].(map[string]any)["spec"].(map[string]any)
		args := pod["containers"].([]any)[0].(map[string]any)["args"].([]string)
		if got := renderedArgs(rendered); !slices.Equal(got, args) {
			t.Errorf("%v renders the session's arguments\n%q\nwhere the router passes\n%q", row.env, got, args)
		}
		check := pod["initContainers"].([]any)[0].(map[string]any)["args"].([]string)
		needs := workload.envelope()
		for _, want := range []string{
			`args: ["` + strings.Join(check, `", "`) + `"]`,
			fmt.Sprintf("terminationGracePeriodSeconds: %d\n", pod["terminationGracePeriodSeconds"]),
			fmt.Sprintf("requests:\n              cpu: %dm\n              memory: %dMi\n", needs.cpuRequest, needs.memoryRequest),
			fmt.Sprintf("limits:\n              cpu: %dm\n              memory: %dMi\n", needs.cpuLimit, needs.memoryLimit),
			fmt.Sprintf(`value: "%dMiB"`, needs.memoryLimit-32),
		} {
			if !strings.Contains(rendered, want) {
				t.Errorf("%v renders no %q", row.env, want)
			}
		}
		// A standing session's Job has no deadline, so none may be rendered either.
		deadline, bounded := spec["activeDeadlineSeconds"]
		if strings.Contains(rendered, "activeDeadlineSeconds:") != bounded ||
			bounded && !strings.Contains(rendered, fmt.Sprintf("activeDeadlineSeconds: %d\n", deadline)) {
			t.Errorf("%v: the rendered deadline is not the router's (%v, nil for none)", row.env, deadline)
		}
	}
	// Each refusal is keyed by what it says, so a row refused for another reason fails.
	for _, refused := range []struct {
		refusal, image, size string
		players              int
		env                  []string
	}{
		{"IMAGE must be an image reference", "vif:dev&x", "120x40", 16, nil},
		{"MAP_SIZE must be WxH", "vif:dev", "0x40", 16, nil},
		{"PLAYERS must be 1 to 16", "vif:dev", "120x40", 17, nil},
		{"FIRST_JOIN and EMPTY_GRACE must be durations", "vif:dev", "120x40", 16, []string{"FIRST_JOIN=2m&"}},
		{"JOB_UID must be the Job's UID", "vif:dev", "120x40", 16, []string{"JOB_UID=a b"}},
		{"bots must be between 0 and " + strconv.Itoa(sessionBotsMax), "vif:dev", "120x40", 16, []string{"WATCH_ONLY=true", "BOTS=" + strconv.Itoa(sessionBotsMax+1)}},
	} {
		if _, err := render(refused.env, refused.image, refused.players, refused.size); err == nil || !strings.Contains(err.Error(), refused.refusal) {
			t.Errorf("render-session.sh with %q %s %d %v: %v, want %s", refused.image, refused.size, refused.players, refused.env, err, refused.refusal)
		}
	}
	if _, err := render([]string{"WATCH_ONLY=true", "BOTS=" + strconv.Itoa(sessionBotsMax)}, "vif:dev", 16, "120x40"); err != nil {
		t.Errorf("render-session.sh refuses the router's %d bots: %v", sessionBotsMax, err)
	}
	quota, err := os.ReadFile(filepath.Join("..", "..", "deploy", "k3s", "10-quota.yaml"))
	if _, most, _ := strings.Cut(string(quota), "\n      max:\n"); err != nil || !strings.Contains(most, fmt.Sprintf("memory: %dMi\n", limitRangeMemoryMi)) {
		t.Errorf("the LimitRange's most is not the router's %dMi (%v)", limitRangeMemoryMi, err)
	}
}

// renderedArgs is the session container's argument list as the template renders it, a
// quoted item a line.
func renderedArgs(rendered string) []string {
	_, rest, _ := strings.Cut(rendered, "\n          args:\n")
	var args []string
	for _, line := range strings.Split(rest, "\n") {
		switch line = strings.TrimSpace(line); {
		case strings.HasPrefix(line, "#"):
		case strings.HasPrefix(line, `- "`):
			args = append(args, strings.TrimSuffix(strings.TrimPrefix(line, `- "`), `"`))
		default:
			return args
		}
	}
	return args
}
