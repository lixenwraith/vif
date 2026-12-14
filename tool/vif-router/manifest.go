package main

import (
	"strconv"
	"time"

	"github.com/lixenwraith/vif/internal/parameter"
)

// Each bot grows the session container by a seat's measured cost at 120x40, about
// 28 MB resident and 60 ms of CPU a second (doc/kubernetes-fleet.md §6).
const (
	botMemoryMi = 32
	botCPUMilli = 64
	// botMapCells is the map that cost was measured on, a screen of 120x40: a seat
	// is a world of its own, so its cost grows with the map.
	botMapCells = 120 * 40
	// A session before bots, in millicores and MiB: td's 500x250 map peaks near
	// 215 MiB with one guest. GOMEMLIMIT sits 32 MiB under the memory limit.
	sessionCPURequest, sessionCPULimit      = 100, 500
	sessionMemoryRequestMi, sessionMemoryMi = 96, 480
	// The LimitRange's most for one container (deploy/k3s/10-quota.yaml), and the most
	// bots whose limits fit under it and one core.
	limitRangeMemoryMi = 672
	sessionBotsMax     = (limitRangeMemoryMi - sessionMemoryMi) / botMemoryMi
	// The pod's grace past its -drain, so the drain ends the match and the kubelet's
	// SIGKILL is a backstop it never reaches.
	drainMargin = 10 * time.Second
)

// envelope is what a session's container asks of the node and may take of it, in
// millicores and MiB, which the namespace's quota counts.
type envelope struct{ cpuRequest, cpuLimit, memoryRequest, memoryLimit int }

func (cfg workloadConfig) envelope() envelope {
	return envelope{
		sessionCPURequest + botCPUMilli*cfg.Bots, sessionCPULimit + botCPUMilli*cfg.Bots,
		sessionMemoryRequestMi + botMemoryMi*cfg.Bots, sessionMemoryMi + botMemoryMi*cfg.Bots,
	}
}

type workloadConfig struct {
	Namespace string
	Image     string
	Players   int
	Bots      int
	LogLevel  string
	Size      string // the host's -size, or sizeFirst
	Scenario  string
	FirstJoin string
	Empty     string
	Drain     string
	TicketKey string // the router's public key, whose tickets the pod's doors take; empty runs open
	// Lifetime is how long the session runs at most, its Job's deadline, which the
	// router tells its players ahead of (announcer); zero sets none.
	Lifetime time.Duration
	// WatchOnly is a standing session: its bots fill every seat, and it has no
	// deadline, as what its learner learned lives no longer than its pod.
	WatchOnly bool
	// SpectateDomain is the pod's -spectate-domain, a parameter.SpectateDomains
	// word: under player its feed carries what each bot it seats sees alone.
	SpectateDomain string
}

// labels are the session's objects' labels, a standing one's marked.
func (cfg workloadConfig) labels(id string) map[string]string {
	labels := sessionLabels(id)
	if cfg.WatchOnly {
		labels[labelWatchOnly] = "true"
	}
	return labels
}

// wadCategories are the resource directories a session reads from the node's
// volume. content/ is not among them and will not be: glyphs are player domain,
// read on each player's own machine. audio/ is not yet — a dedicated host renders
// nothing — and adding it back is adding it here, in update-vif-wad.sh, and in
// 30-session.yaml, which is the whole of provisioning a category to the fleet.
var wadCategories = []string{"scenario", "image"}

// wadMounts is shared by the init container and the session, which must prove the
// same tree. subPath rather than the whole root, so a category the node happens to
// hold is not silently in a pod that was never meant to read it.
func wadMounts() []any {
	mounts := make([]any, 0, len(wadCategories))
	for _, name := range wadCategories {
		mounts = append(mounts, map[string]any{"name": "fleet-wad",
			"mountPath": "/wad/" + name, "subPath": name, "readOnly": true})
	}
	return mounts
}

func buildJob(id string, cfg workloadConfig) map[string]any {
	labels := cfg.labels(id)
	args := []string{
		"-serve", ":7777",
		"-probe", ":7778",
		// The name both routes carry, so neither can seat a
		// player whose link named another session.
		"-name", id,
		"-authority", "host",
		"-no-cheats", // a public match: no player sets their own energy, heat or weapons
		"-l=/var/log/vif-fleet",
		"-log-session-id=" + id,
		"-lv", cfg.LogLevel,
		"-ls", "all+dispatch",
		"-config-dir", "/wad",
		"-s", cfg.Scenario,
		"-players", strconv.Itoa(cfg.Players),
		"-bot", strconv.Itoa(cfg.Bots),
		"-first-join", cfg.FirstJoin,
		"-empty", cfg.Empty,
		"-drain", cfg.Drain,
	}
	// Without -size the host takes its first person's terminal, or its bots' 120x40
	// (adoptLobbyGeometry).
	if cfg.Size != sizeFirst {
		args = append(args, "-size", cfg.Size)
	}
	// A public key is no secret: in the arguments, where the pod's doors read it and
	// take the router's tickets in place of a bare key.
	if cfg.TicketKey != "" {
		args = append(args, "-admit", "ticket:"+cfg.TicketKey)
	}
	// A standing session's bots are its whole game: none is shed, so no seat opens.
	if cfg.WatchOnly {
		args = append(args, "-shed-window", "0")
	}
	// A pod is the site's own host, whose bots' domains its spectators may be
	// shown; shared is the session's own default and passes nothing.
	if cfg.SpectateDomain == parameter.SpectateDomainPlayer {
		args = append(args, "-spectate-domain", cfg.SpectateDomain)
	}
	needs := cfg.envelope()
	drain, _ := time.ParseDuration(cfg.Drain) // validateConfig refuses one that does not parse
	containerSecurity := map[string]any{
		"allowPrivilegeEscalation": false,
		"privileged":               false,
		"readOnlyRootFilesystem":   true,
		"runAsNonRoot":             true,
		"runAsUser":                65532,
		"capabilities": map[string]any{
			"drop": []string{"ALL"},
		},
		"seccompProfile": map[string]any{"type": "RuntimeDefault"},
	}

	// The check runs to completion before the game starts.
	initContainers := []any{
		map[string]any{
			"name":            "config-check",
			"image":           cfg.Image,
			"imagePullPolicy": "IfNotPresent",
			"args":            []string{"-check", "-config-dir", "/wad", "-s", cfg.Scenario},
			"securityContext": containerSecurity,
			"volumeMounts":    wadMounts(),
			"resources": map[string]any{
				"requests": map[string]string{"cpu": "50m", "memory": "64Mi"},
				"limits":   map[string]string{"cpu": "500m", "memory": "192Mi"},
			},
		},
	}

	object := map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "Job",
		"metadata": map[string]any{
			"name":      sessionPrefix + id,
			"namespace": cfg.Namespace,
			"labels":    labels,
			"annotations": map[string]string{
				annotationScenario: cfg.Scenario,
				annotationSize:     cfg.Size,
			},
		},
		"spec": map[string]any{
			"backoffLimit":            0,
			"completions":             1,
			"parallelism":             1,
			"ttlSecondsAfterFinished": 120,
			"template": map[string]any{
				"metadata": map[string]any{"labels": labels},
				"spec": map[string]any{
					"restartPolicy":                 "Never",
					"serviceAccountName":            "vif-session",
					"automountServiceAccountToken":  false,
					"enableServiceLinks":            false,
					"terminationGracePeriodSeconds": int64((drain + drainMargin) / time.Second),
					"securityContext": map[string]any{
						"runAsNonRoot": true,
						"runAsUser":    65532,
						"runAsGroup":   65532,
						"fsGroup":      65532,
						"seccompProfile": map[string]any{
							"type": "RuntimeDefault",
						},
					},
					"initContainers": initContainers,
					"containers": []any{
						map[string]any{
							"name":            "session",
							"image":           cfg.Image,
							"imagePullPolicy": "IfNotPresent",
							"args":            args,
							"ports": []any{
								map[string]any{"name": "game", "containerPort": 7777, "protocol": "TCP"},
								map[string]any{"name": "probe", "containerPort": 7778, "protocol": "TCP"},
							},
							// Deployment state, never request state: a caller chooses
							// from what limits advertises and nothing else. Optional,
							// so an absent map is not a pod that will not start.
							"envFrom": []any{
								map[string]any{"configMapRef": map[string]any{
									"name": "vif-session-env", "optional": true}},
							},
							// After envFrom, so the fleet's own envelope wins.
							"env": []any{
								map[string]any{"name": "GOMEMLIMIT", "value": strconv.Itoa(needs.memoryLimit-32) + "MiB"},
							},
							"securityContext": containerSecurity,
							"volumeMounts": append([]any{
								map[string]any{
									"name":      "fleet-logs",
									"mountPath": "/var/log/vif-fleet",
								},
							}, wadMounts()...),
							"resources": map[string]any{
								"requests": map[string]string{
									"cpu": strconv.Itoa(needs.cpuRequest) + "m", "memory": strconv.Itoa(needs.memoryRequest) + "Mi"},
								"limits": map[string]string{
									"cpu": strconv.Itoa(needs.cpuLimit) + "m", "memory": strconv.Itoa(needs.memoryLimit) + "Mi"},
							},
							"startupProbe": map[string]any{
								"httpGet":          map[string]any{"path": "/health", "port": "probe"},
								"periodSeconds":    2,
								"failureThreshold": 30,
							},
							"livenessProbe": map[string]any{
								"httpGet":          map[string]any{"path": "/health", "port": "probe"},
								"periodSeconds":    5,
								"timeoutSeconds":   2,
								"failureThreshold": 3,
							},
						},
					},
					"volumes": []any{
						map[string]any{
							"name": "fleet-logs",
							"persistentVolumeClaim": map[string]any{
								"claimName": "vif-fleet-logs",
							},
						},
						map[string]any{
							"name": "fleet-wad",
							"persistentVolumeClaim": map[string]any{
								"claimName": "vif-fleet-wad",
								"readOnly":  true,
							},
						},
					},
				},
			},
		},
	}
	if !cfg.WatchOnly && cfg.Lifetime > 0 {
		object["spec"].(map[string]any)["activeDeadlineSeconds"] = int64(cfg.Lifetime / time.Second)
	}
	return object
}

// buildService is the Service nothing dials: its EndpointSlice is how the allocator
// reads that the pod is ready, and the router dials the pod's own address.
func buildService(id, jobUID string, cfg workloadConfig) map[string]any {
	return map[string]any{
		"apiVersion": "v1",
		"kind":       "Service",
		"metadata": map[string]any{
			"name":      sessionPrefix + id,
			"namespace": cfg.Namespace,
			"labels":    cfg.labels(id),
			"ownerReferences": []any{
				map[string]any{
					"apiVersion":         "batch/v1",
					"kind":               "Job",
					"name":               sessionPrefix + id,
					"uid":                jobUID,
					"controller":         true,
					"blockOwnerDeletion": true,
				},
			},
		},
		"spec": map[string]any{
			"type": "ClusterIP",
			"selector": map[string]string{
				labelSession: id,
			},
			"ports": []any{
				map[string]any{
					"name":       "game",
					"port":       7777,
					"targetPort": "game",
					"protocol":   "TCP",
				},
			},
		},
	}
}
