# Linux node artifacts

The host-side files a K3s node is commissioned with: identities, mounts, units,
and the helpers that replace one component at a time. The production path is an
Arch Linux guest; the same files apply to a bare Ubuntu node.

**These are not a procedure.** The order they install in is
[`doc/kube-docker-deploy.md`](../../doc/kube-docker-deploy.md), which is the entry
point for a new deployment. [`../runbook.md`](../runbook.md) is what you run once
the node is up. This file says where each artifact lands, what it needs, and how to
back one out.

## Where each artifact installs

| Artifact | Destination | Owner and mode | Requires |
|---|---|---|---|
| `vif-fleet.sysusers` | `/etc/sysusers.d/vif-fleet.conf` | root 0644 | `systemd-sysusers`; creates the locked identity at UID/GID 65532 |
| `var-log-vif-fleet.mount` | `/etc/systemd/system/` | root 0644 | the identity above; mounts 256 MiB `nodev,nosuid,noexec` tmpfs at mode 770 (2770 once a pod mounts it, the kubelet's `fsGroup`); `update.sh logs` installs and starts it, reloads it in place, its files kept, and restarts K3s behind the empty-fleet gate when the drop-in below changed |
| `k3s.service.d/10-vif-fleet-logs.conf` | `/etc/systemd/system/k3s.service.d/` | root 0644 | the mount unit; makes K3s require and start after it |
| `k3s-kubelet.yaml` | `/etc/rancher/k3s/config.yaml.d/10-vif-kubelet.yaml` | root 0644 | K3s; the kubelet's reservation and hard eviction thresholds, which `update.sh k3s` installs and restarts K3s for behind the empty-fleet gate |
| `vif-fleet-log-cleanup.py` | `/usr/local/libexec/` | root 0644 | `python3`; refuses a non-tmpfs path |
| `vif-fleet-log-cleanup.service` / `.timer` | `/etc/systemd/system/` | root 0644 | runs the cleanup as `vif-fleet` once per minute; `update.sh logs` installs the three and restarts the timer |
| `journald-retention.conf` | `/etc/systemd/journald.conf.d/10-vif-retention.conf` | root 0644 | journald; no entry of the node's journal, the router's records among them, outlives two weeks; `update.sh logs` installs it and restarts journald |
| `nftables.conf` | `/etc/nftables.conf` | root 0644 | the include below; owns one `inet vif` table, admits the front door's 7777, never flushes the ruleset; `update.sh filter` installs and loads it |
| `vif-operator.nft.example` | `/etc/nftables.d/vif-operator.nft` | root 0644 | site values: the one address allowed to reach the node, and its ports |
| `logwisp.sysusers` | `/etc/sysusers.d/logwisp.conf` | root 0644 | creates the locked `logwisp` identity; tmpfs read access comes from the `vif-fleet` supplementary group alone |
| `logwisp.service` | `/etc/systemd/system/` | root 0644 | read-only view of the fleet tmpfs, inaccessible K3s and router credential paths, no dependency on games or the router |
| `../logwisp/aggregator.toml` | `/etc/logwisp/vif-fleet.toml` | root 0644 | `raw = true`, `from = "start"`, bounded flow and clients, loopback-only sink |
| `vif-router.env` | `/etc/vif-router/router.env` | `root:vif-router` 0640 | this deployment's router settings, installed by `update-vif-router.sh`; edited here, never on the node. Two settings are the node's own, which each update carries over: `VIF_ROUTER_IMAGE`, added by the first install, then by `update-vif-image.sh`, and `VIF_ROUTER_ROUTE_PROXY_FROM`, the edge's addresses, `any` here until `--proxy-from` gives them |
| `vif-router.service` | `/etc/systemd/system/` | root 0644 | `/usr/local/bin/vif-router`, the CA copy and the token file; `Type=notify`; its memory held to `MemoryMax`, half the machine, under which the router sizes its runtime's limit and its ceiling itself |
| `vif-router-token.service` / `.timer` | `/etc/systemd/system/` | root 0644 | root-only atomic rotation of the short-lived ServiceAccount token, every six hours |
| `vif-router-refresh-token.sh` | `/usr/local/libexec/vif-router-refresh-token` | root 0755 | the rotation the oneshot runs |

`/etc/vif-router` is `root:vif-router` 0750, so reading `router.env`, or
even testing that it exists, needs `sudo`.

## Helpers

Each builds or validates before it replaces anything. The router and LogWisp
updaters keep one rollback set at `.previous` and restore it if verification fails,
but a router found stopped on a refused setting (status 78) is not kept, and a failed
update leaves it stopped;
the wad helper keeps the tree it replaced at `/var/db/vif/wad.previous`. The image
and LogWisp builds remove their own image and keep the bases and build cache for the
next build. On the node they leave Docker, its socket and the distribution containerd
disabled with `FORWARD ACCEPT` restored, after pruning the cache least recently used
first to `VIF_BUILD_CACHE_LIMIT` (default `3gb`). Where Docker was already running,
they use it in place and leave it running with `FORWARD` and its cache as they were.

| Helper | What it replaces | What it refuses |
|---|---|---|
| `install-logwisp.sh [revision]` | first install of the binary, identity, configuration and unit | an existing installation; a node without the `vif-fleet` identity; a revision that is not on upstream `main`; Docker without buildx, or stopped but not disabled |
| `update-logwisp.sh [revision]` | LogWisp's binary, configuration and unit only | a stopped `logwisp.service`; the same revision and Docker refusals |
| `update-vif-router.sh [--render] [--proxy-from <address[,...]>\|any]` | the router binary, unit, and env from `vif-router.env`, making the ticket key it names once (`vif-router keygen`, `root:vif-router` 0640); the new binary's `vif-router settings` reads the staged env before anything stops, and the API and front door are probed at the addresses it prints; `--proxy-from` sets the edge's addresses, which later updates carry, and `any` goes back to the repository's; `--render` prints that env and changes nothing | a dirty worktree; a `vif-router.service` stopped for any reason but a refused setting; an installed env without `VIF_ROUTER_IMAGE`; a setting the new binary refuses; a non-empty fleet |
| `update-vif-image.sh [tag]` | the headless session image, imported pinned, and an installed router's `VIF_ROUTER_IMAGE` with it, with allocation paused meanwhile; removes older `vif` tags from K3s; rejects an image without the `headless` profile label | a dirty worktree; an occupied fleet; Docker without buildx |
| `update-vif-wad.sh [dir]` | the node's scenario volume at `/var/db/vif/wad`, by one exchange of names (`mv --exchange`, coreutils 9.5); validates every scenario first, with a binary built from the checkout and the layout a pod mounts | a tree that is not laid out like `wad/`; a scenario that does not load. **Not** an occupied fleet: a running match keeps the tree it mounted |

The LogWisp helpers build upstream `main`'s head, or the revision given, through
`build-logwisp.sh` from a fresh clone in a temporary directory; no LogWisp checkout
is needed. [`../runbook.md`](../runbook.md) explains the common refusals.

## Backing one component out

Each block assumes allocation is stopped and the fleet is empty:
`./deploy/k3s/session.sh blockers`, then `drain` if it refuses. None of them lowers
Pod Security, deletes a Bound PV/PVC in use, or unmounts the tmpfs while K3s runs.

Every component but the router and LogWisp comes from the checkout: check out the
revision to return to and run `./deploy/update.sh` naming that component. To no
reservation at all:
`sudo rm /etc/rancher/k3s/config.yaml.d/10-vif-kubelet.yaml`, then
`sudo systemctl restart k3s.service`.

### The router, or LogWisp

Restore the updater's retained set. `.previous` is one update back, not a fixed
version — each run of the updater overwrites it.

```sh
sudo systemctl stop vif-router.service
sudo install -o root -g root -m 0755 \
  /usr/local/libexec/vif-router.previous /usr/local/bin/vif-router
sudo install -o root -g vif-router -m 0640 \
  /etc/vif-router/router.env.previous /etc/vif-router/router.env
sudo install -o root -g root -m 0644 \
  /etc/systemd/system/vif-router.service.previous \
  /etc/systemd/system/vif-router.service
sudo systemctl daemon-reload
sudo systemctl start vif-router.service
curl --connect-timeout 2 --max-time 5 -fsS http://127.0.0.1:9080/healthz
curl --connect-timeout 2 --max-time 5 -fsS http://127.0.0.1:9080/readyz
```

LogWisp's set is `/usr/local/libexec/logwisp.previous`,
`/etc/logwisp/vif-fleet.toml.previous` and
`/etc/systemd/system/logwisp.service.previous`, all `root:root`, restored the same
way; `update-logwisp.sh` restores them itself when its own verification fails.

If LogWisp's isolation or loopback checks fail, remove only its live listener and
keep the installed binary, configuration and locked identity for diagnosis. Nothing
else is touched: the router, K3s, the writer, the PV/PVC, the tmpfs and the
Restricted namespace all stay as they are.

```sh
sudo systemctl disable --now logwisp.service
sudo rm /etc/systemd/system/logwisp.service
sudo systemctl daemon-reload
sudo ss -ltnH 'sport = :8081'      # must print nothing
```

### The router Role

The Role is `../k3s/40-router-rbac.yaml` as `./deploy/update.sh objects` applies
it; a live Role that differs from the repository is a drift, not a fix. It never
grants `pods/log`: no router call, node file, LogWisp or public stream uses the
Kubernetes log API.

### The fleet-log storage

Decommissioning, not an operational step. Stop if this prints anything — a pod
still holds the claim:

```sh
sudo kubectl get pods --all-namespaces -o json | jq -e \
  '.items[] | select(any(.spec.volumes[]?;
    .persistentVolumeClaim.claimName == "vif-fleet-logs"))'
```

With no consumers, stop K3s, remove only its dependency on the mount, and make the
uncovered root-filesystem directory unwritable before restarting, so a later writer
cannot quietly fill `/`:

```sh
sudo systemctl stop k3s.service
sudo systemctl disable --now vif-fleet-log-cleanup.timer
sudo systemctl stop var-log-vif-fleet.mount
sudo chmod 000 /var/log/vif/fleet
sudo rm /etc/systemd/system/k3s.service.d/10-vif-fleet-logs.conf
sudo systemctl daemon-reload
sudo systemctl restart k3s.service
sudo systemctl restart vif-router-token.service
sudo systemctl start vif-router.service
```

Keep the Retain PV/PVC for diagnosis, and do not schedule a PVC writer afterwards:
either restore the mount and the drop-in, or deliberately remove the unused claim
and PV before retrying.
