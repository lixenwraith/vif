# Deployment artifacts

| You want to | Go to |
|---|---|
| Deploy a change to the node | `git pull && ./deploy/update.sh --diff`, then `./deploy/update.sh` |
| Operate it | [`runbook.md`](runbook.md) |
| Commission a new node | [`doc/kube-docker-deploy.md`](../doc/kube-docker-deploy.md) |
| Read the design, or the open work | [`doc/kubernetes-fleet.md`](../doc/kubernetes-fleet.md), [`doc/todo.md`](../doc/todo.md#fleet) |

| Path | What it is |
|---|---|
| `update.sh` | The node's one deploy command: diffs every component against HEAD and LogWisp's binary against upstream `main` (installed green, incoming red), gates on an empty fleet where a component needs it, and runs the helpers below in dependency order, skipping what is current. `--proxy-from` names the edge to the router, once. |
| `docker/Dockerfile` | Multi-stage build: digest-pinned Go builder whose module and build caches persist in BuildKit, `scratch` final layer holding the static non-root `vif_headless` binary, its `NOTICES` and `LICENSE` and nothing else. Built from the repository root by `./deploy/update.sh image` on the node, or `make image`. |
| `k3s/00-namespace.yaml` | The `vif` namespace with `restricted` Pod Security enforced, and the permissionless service account a session runs as. |
| `k3s/05-log-volume.yaml` | The no-provisioner StorageClass, node-affine local PV, and one shared volatile PVC. Render `${NODE_NAME}` before applying. |
| `k3s/06-log-volume-check.yaml` | A Restricted probe that binds both claims on a fresh node: it writes a record through the log claim and loads a scenario through the wad claim. Render `${IMAGE}` and `${SCENARIO}`, verify its JSONL, then delete the pod and the file. |
| `k3s/07-wad-volume.yaml` | The read-only, node-affine scenario volume every session mounts: its own no-provisioner StorageClass, a `local` PV at `/var/db/vif/wad`, and one `ReadOnlyMany` claim. Render `${NODE_NAME}` before applying. |
| `k3s/10-quota.yaml` | The fleet ceiling: twelve concurrent sessions, the router's two standing ones among them, their compute total, and the two shared local claims — the 256 MiB log tmpfs and the 8 MiB scenario volume. |
| `k3s/20-networkpolicy.yaml` | Default deny in both directions; the game port from the node alone, where the router places every player (`${NODE_POD_ADDRESS}`, which `update.sh` renders from the node's pod CIDR), the operator ports from monitoring only, no egress. |
| `k3s/30-session.yaml` | The per-session template: one Restricted Job, answering to its session ID, writing its commissioned JSONL through the shared log PVC and reading its scenario through the read-only wad PVC, and one owned ClusterIP Service, whose EndpointSlice the router reads for the pod's readiness; nothing dials it. The router builds the same objects (`tool/vif-router/manifest.go`); a request chooses `${PLAYERS}`, `${BOTS}`, `${SCENARIO}`, `${LOG_LEVEL}` and `${MAP_SIZE}`, and each bot grows the resource envelope. Fleet-wide environment such as `GODEBUG` comes from an optional `vif-session-env` ConfigMap, which cannot override `GOMEMLIMIT`. |
| `k3s/40-router-rbac.yaml` | The router's ServiceAccount and namespace Role for its fixed Job/Service transaction, readiness observation and a reading of the quota. It deliberately cannot read `pods/log`. |
| `k3s/render-session.sh` | Renders the template as the router builds it, bots' envelope included; `SCENARIO`, `LOG_LEVEL`, `BOTS`, `FIRST_JOIN`, `EMPTY_GRACE` and `ADMIT` (`open`, or `ticket:<key>`) override from the environment. `JOB_UID=<uid>` retains the Service owner reference. |
| `k3s/session.sh` | The fleet command line: `allocate` and `state` drive one session through the router, `delete` removes one session's objects and log files, `list` and `status` report the fleet, `blockers` is the annotated emptiness assertion `update.sh` and the image and router helpers run, `drain [--force]` empties the fleet for them, and `create` is the manual render path that bypasses the router. It creates the Job first, owns the Service by the returned Job UID, and cleans a partial create. |
| `game.sh` | The games the router lists, each by its session id, one the site's servers run (`hosted`) or a player's own routed through it (`routed`): `list` reads them, `drop` closes one for good, its players told a line first, a routed game at the router's `/admin/drop` and a hosted one through `k3s/session.sh announce` and `delete`, and `announce` says a line to one or all. |
| `runbook.md` | Day-to-day node operations: status, emptying the fleet before an update, closing one game, the updates themselves, why a helper refused, and where to watch the stream. |
| `guest/` | The node's identities, mounts, units and update helpers, and how to back one out. See [`guest/README.md`](guest/README.md). |
| `logwisp/aggregator.toml` | Standalone raw file-source pipeline over `/var/log/vif/fleet/*.jsonl`, with bounded flow/clients, TRACE and `admit` records left out, and a loopback-only HTTP sink. What it publishes names players by slot and peer alone: where a dial came from and the doors players declare are `admit`'s, kept in the tmpfs files until their cleanup, 15 minutes past the session lifetime after a session's last record. The router's own records go to the node's journal, kept two weeks by `guest/journald-retention.conf`, and name a dialer's address only where a connection is refused. |
| `package/` | Distribution files: what `make install` puts outside the config root (the desktop entry, icons, and bash, zsh and fish completion), the source of each release archive's README, the Chrome extension's own files `make extension` adds to the page (`chrome/`), and the build scripts `make steam-upload` fills in (`steam/`). |
| `website/vif.nginx.example` | Public edge for the router API, the SSE route and the browser session Upgrade route, with the edge rate limits that route needs. Placeholders only; the probe endpoints are not published. |
| `website/vif-log-viewer.html` / `.js` | Bounded same-origin browser reference for `/vif/api/logs`. Caps rendered rows, its pending render queue, and its duplicate fingerprint set; it reaches nothing but its own origin. The script is a separate file because a site that forbids inline script would otherwise silently not run it. |

Nothing here installs itself. Once installed, the router creates a session only
when a player asks for one; between requests, the namespace holds no pods.
