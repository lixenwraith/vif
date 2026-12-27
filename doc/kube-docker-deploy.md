# Deploying the session fleet

A website asks for a game, one container appears on a K3s node, a player dials it,
and it ends itself when nobody is in it.

| You want to | Run |
|---|---|
| Deploy a change to a running node | `git pull && ./deploy/update.sh --diff`, then `./deploy/update.sh` |
| Operate it: status, drain, allocate, logs | [`deploy/runbook.md`](../deploy/runbook.md) |
| Commission a new node | this document, §3 to §14, once |

`deploy/update.sh` brings every component to the checkout's HEAD — node filter,
log tmpfs and its cleanup, the kubelet's reservation, K3s objects, scenario volume,
session image, router, LogWisp's configuration and unit — and LogWisp's binary to
upstream `main`, skipping what is current and showing each change as a diff first.
[The fleet design](kubernetes-fleet.md) holds the design and [todo](todo.md#fleet)
its open work; where each host artifact lands and how to back one out is
[`deploy/guest/README.md`](../deploy/guest/README.md).

The production node is an Arch Linux guest behind a host that owns routing and
packet filtering. The host and the site's nginx are site configuration kept outside
this repository; §2 and §12 state only what they must provide.

## 0. Decisions

| # | Decision |
|---|---|
| D1 | **One node, no registry.** Images are imported straight into the node's containerd and every session container uses `imagePullPolicy: IfNotPresent`. |
| D2 | **Docker is a build tool, not a runtime.** K3s runs its own containerd; Docker is started for a session-image or LogWisp build and disabled afterwards, because its `iptables` rules share a table with K3s's. |
| D3 | **Cluster commands run through `sudo kubectl`.** K3s's kubeconfig stays root-readable (mode `0640`); never copy it to a login user. |
| D4 | **The vif JSON line is the log contract.** Records originate in `internal/vlog` and every hop preserves those bytes; nothing reads a Kubernetes pod log. |
| D5 | **The router runs on the node.** It needs the K3s API and node-local access to the pod probes; port 6443 never leaves the node. |
| D6 | **The router admits in band.** A fleet pod's doors take the router's ticket and no bare key: the router runs each dial's admission exchange through itself, on the front door, under the edge's TLS and PROXY header where the edge ends TLS for 7777, and on the browser route under the site's TLS, and mints a ticket naming the player's address and key; a stranger reaches a pod by no other way ([fleet design §4](kubernetes-fleet.md#4-security-posture), [auth design D5, D6](auth-session-design.md#0-decisions)). |
| D7 | **A session is reached only through the router.** No NodePort: a pod admits its game port from the node alone, the host forwards 7777 and nothing else, and `-sessions-max` bounds the fleet beside the quota ([fleet design §9](kubernetes-fleet.md#9-the-session-routes)). |

## 1. The shape

```mermaid
flowchart TD
    Browser["Player's browser"] -->|"site pages, /vif/api, /vif/ws"| Site["Site nginx, TLS"]
    Site -->|"API + WebSocket Upgrade"| Alloc["Router on the node"]
    Alloc -->|"Job + Service"| API["K3s API"]
    API --> Pod["vif -serve pod"]
    Alloc -->|"health, and each socket's payload"| Pod
    Term["Player's vif -join"] -->|"vifs://, TLS"| Site
    Site -->|"7777, a PROXY header, then the stream"| Alloc -->|"route frame, then bytes"| Pod
    Pod -->|"JSONL through PVC"| Log["Capped tmpfs"]
    Log -->|"read-only files"| Wisp["LogWisp, loopback only"]
    Wisp -->|"SSE bytes"| Alloc
```

The native game transport is framed TCP, not HTTP: the site's edge ends its TLS and
hands the stream on under a PROXY header (§12). A session is a thing that ends, so
it is a Job, not a Deployment. The router hands a player two opaque strings, each
naming the session, and every dial on either reaches the pod from the node:

| String | What it is | Who reads it |
|---|---|---|
| `vif://<site-host>:7777/<session-id>`, `vifs://` where the edge ends TLS for 7777 | `join_target`: the router's front door, one address for every session. | `vif -join`, and `vif -join https://<site-host>`, which creates the session first. |
| `wss://<site-host>/vif/ws/<session-id>` | `ws_url`: the browser route, through the site to the router, which answers the WebSocket and splices it to the pod. | The WASM build, or `vif -join` where 7777 is blocked. |

Every route sends the name before the handshake, and the pod runs `-name <session-id>`, so a
link that names another session is refused rather than seated in it
([fleet design §9](kubernetes-fleet.md#9-the-session-routes)).

## 2. The public edge

Site configuration, kept outside this repository. A player reaches a session by
the two URLs the router hands out, `vifs://<site-host>:7777/<session-id>` (`vif://` where
7777 reaches the node raw) and `wss://<site-host>/vif/ws/<session-id>`, and by nothing
else: no port of a session's own exists at the edge. What it must provide:

| Requirement | Why |
|---|---|
| Forward TCP 7777, and only it, to the node: raw, or ended at the edge as TLS and forwarded under a PROXY header (§12) | The whole player-facing native surface, the router's front door; a session's own port never leaves the pod network. 7778 and 8081 are unauthenticated operational data and 6443 is the cluster API; none leaves the node. |
| Do not rewrite the source address, or name it in the PROXY header | The front door keys its admission budgets and its tickets on the dialing address. |
| Keep established TCP mappings for a whole match | A session holds one long-lived connection per player, up to the session's lifetime, and probes it every 200 ms each way; a standing session's spectator holds one as long as it watches. |
| Admit the site host to the node's 9080 | The router's API and browser route, reached only through the site's nginx (§12). |

Test the public port from a machine off the host: host-originated traffic can
bypass the forward and return an RST that looks like a filter rejection.

## 3. Node prerequisites

Record every version with the deployment. Then one package set covers the procedure:

```sh
uname -a; findmnt -no FSTYPE /sys/fs/cgroup   # expect: cgroup2fs
sudo pacman -Syu --needed \
  curl git go jq make python util-linux iptables-nft conntrack-tools \
  ethtool tcpdump nftables docker docker-buildx
sudo systemctl enable --now systemd-timesyncd
```

(Ubuntu: the same set through `apt-get`, with `golang-go`, `python3`, `iptables`,
`conntrack` and `docker.io`.)

Swap off, and staying off — mask a zram generator's unit, not just `fstab`:

```sh
systemctl list-unit-files --no-legend 'dev-zram*.swap' |
  while read -r unit _; do sudo systemctl mask --now "$unit"; done
sudo swapoff -a && sudo sed -i '/\sswap\s/s/^/#/' /etc/fstab
free -m                                    # expect: Swap total 0
```

Pod networking needs both modules and both sysctls:

```sh
printf 'overlay\nbr_netfilter\n' | sudo tee /etc/modules-load.d/k3s.conf
sudo modprobe overlay br_netfilter
printf 'net.ipv4.ip_forward=1\nnet.bridge.bridge-nf-call-iptables=1\n' \
  | sudo tee /etc/sysctl.d/99-k3s.conf
sudo sysctl --system
```

Clone the repository once and run everything below from its root. Size the node so
that what the kubelet leaves the pods (§5) holds the fleet's 6144 MiB memory limit
(ten sessions at 480 MiB and the two standing ones with their bots, fewer when a
session's bots add 32 MiB each, held by [`10-quota.yaml`](../deploy/k3s/10-quota.yaml))
and the 256 MiB log tmpfs.

## 4. Docker, for builds only

```sh
sudo usermod -aG docker "$USER"            # log out and back in
sudo systemctl disable --now docker.service docker.socket containerd.service
```

That is the baseline the image and LogWisp builds restore (D2); Docker's store keeps
their bases and caches between builds, up to 3 GB (§8). Docker sets the
`FORWARD` policy to `DROP` on start, which severs the pod network's forwarded
traffic, and a stop does not undo it; the helpers set it back to `ACCEPT`. A host
whose Docker is already running, as on a development machine, keeps it: the helpers
build with it and leave it running and `FORWARD` as it is, so pod traffic there
relies on that host's own forwarding rules. After any manual Docker use:

```sh
sudo iptables -S FORWARD | head -1         # expect: -P FORWARD ACCEPT
```

## 5. K3s

```sh
curl -sfL https://get.k3s.io | INSTALL_K3S_VERSION=v1.34.6+k3s1 sh -s - \
    --write-kubeconfig-mode 0640 \
    --disable traefik \
    --disable servicelb \
    --secrets-encryption
sudo k3s check-config
sudo kubectl get nodes -o wide
```

Traefik and servicelb have nothing to route: a session is raw TCP the router places
on its pod from the node, and nothing but the front door is forwarded. Network
policy stays enabled — `20-networkpolicy.yaml` is load bearing.

The kubelet keeps back what runs beside the pods, by a K3s configuration drop-in,
[`deploy/guest/k3s-kubelet.yaml`](../deploy/guest/k3s-kubelet.yaml):

```sh
./deploy/update.sh k3s          # into /etc/rancher/k3s/config.yaml.d, then restarts K3s
```

With no swap, nothing but the kubelet stands between the fleet's memory and K3s,
LogWisp and the node's own services. `system-reserved` holds the pods' cgroup to the
node's memory less its 768 MiB, which those share, and keeps its 250m of CPU from the
scheduler; `memory.available<256Mi` evicts a pod once the node's available memory, or
the pods' cgroup's, falls under it. The router is outside that share: its unit holds
it to half the machine, and under that it carries what the machine has free as it
runs, nothing new within a sixteenth of the machine of none
([Fleet §6](kubernetes-fleet.md#the-routers-own-cost)), so it grows into what the
pods could burst into and never into their requests. Allocatable, which
`kubectl describe node` reports and the scheduler fills, is capacity less both, and
must hold the quota's limits and what the log tmpfs keeps of ended sessions, still
charged to the pods' cgroup until the cleanup timer deletes it (§7). A stock K3s
sets only `imagefs.available<5%` and `nodefs.available<5%`, no memory threshold,
and the flag replaces that set, so the drop-in restates the two.

`update.sh` restarts K3s only when the drop-in differs, and only with the fleet
empty: the router `Requires` K3s and restarts with it, and every player's connection
crosses the router. It removes its standing sessions as it stops and makes them
again as it starts. A session pod outlives the restart, since K3s stops its own
process alone, and the kubelet admits it again against the new allocatable.

## 6. The node's own filter

The host decides who reaches the node from the Internet; this decides what reaches
it from its own network. **Never `flush ruleset`**: K3s and Docker program their
rules through `iptables-nft` into ordinary nftables tables, and a flush destroys
them. [`deploy/guest/nftables.conf`](../deploy/guest/nftables.conf) owns one table,
`inet vif`, and nothing else.

Take the operator address and SSH port from the live session, then install behind a
timed rollback and open a second SSH connection before canceling it:

```sh
set -- $SSH_CONNECTION
[ "$#" -eq 4 ] || { echo 'SSH_CONNECTION is unavailable'; exit 1; }
sudo install -d -m 0755 /etc/nftables.d
printf 'define operator_addr = %s\ndefine operator_ports = { %s }\n' \
  "$1" "$4" | sudo tee /etc/nftables.d/vif-operator.nft

sudo install -m 0644 deploy/guest/nftables.conf /etc/nftables.conf
sudo nft delete table inet filter 2>/dev/null || true
sudo systemd-run --on-active=20m --unit=nft-rollback /usr/bin/nft delete table inet vif
sudo nft -f /etc/nftables.conf
sudo systemctl enable nftables
sudo systemctl stop nft-rollback.timer     # from the second connection
```

`sudo nft list ruleset | grep '^table'` must show `inet vif` and the tables K3s
installed, and no `inet filter`: stock Arch can ship one with a `forward` hook and
`policy drop`, which blackholes the pod network's forwarded traffic while
everything else keeps working. Treat an Arch `/etc/nftables.conf.pacnew` as
hostile. The table admits the front door's 7777 from anywhere; §11 adds 9080 to
`operator_ports`. Later changes to the file ship with `./deploy/update.sh filter`.

## 7. The node's log tmpfs

Sessions write `<session-id>.jsonl` to a 256 MiB tmpfs through a node-affine local
PV, and K3s is made to *require* the mount, so a failed mount cannot fall through
to root storage. After the identity, `update.sh logs` installs the mount, K3s's
drop-in on it, the cleanup and its timer and the journal's retention, and mounts the
tmpfs, restarting K3s:

```sh
sudo install -D -m 0644 deploy/guest/vif-fleet.sysusers /etc/sysusers.d/vif-fleet.conf
sudo systemd-sysusers /etc/sysusers.d/vif-fleet.conf
test "$(id -u vif-fleet)" = 65532 && test "$(id -g vif-fleet)" = 65532
./deploy/update.sh logs
sudo systemctl enable vif-fleet-log-cleanup.timer
findmnt -no TARGET,FSTYPE,SIZE,OPTIONS /var/log/vif/fleet
```

Expected: `tmpfs`, about `256M`, `nodev,nosuid,noexec`, mode `770`, owner `65532`.
The cleanup timer owns retention: each session's two newest rotations (an older
one goes once it is five minutes old), and no file untouched for 15 minutes past
the session lifetime, the router's `-lifetime` read from `vif-router settings` (30
minutes at the shipped 15m; none by age where it is 0, nor while the router's binary
gives none), so the tmpfs holds live sessions and the ones
that just ended rather than hours of finished ones. A standing session's file is
never that quiet, so its live file and those two rotations bound it. The node's
journal, which holds the router's records, keeps none past two weeks
(`journald-retention.conf`). From then on `update.sh logs` keeps the six files
current: a change to the cleanup restarts its timer, which runs it at once; one to
the retention restarts journald; one to the mount's options reloads it, a remount in
place that keeps its files and restarts nothing; one to the drop-in restarts K3s,
so it waits for an empty fleet. A mount that changes what it is (`What=`, `Type=`)
is refused: its unit is installed and the node rebooted, which brings the tmpfs,
K3s, LogWisp and the router back in order (read on the node).

The path holds no dash: systemd spells one `\x2d` in the unit's file name, which Git
for Windows will not check out and Go's module zips refuse. Inside its container a
session writes `/var/log/vif-fleet`, the claim's mount path, which need not match
the node's.

A node still mounting the tmpfs at `/var/log/vif-fleet` is moved once by
`update.sh`, behind the empty-fleet gate, its logs lost as in a reboot. The router
stops, the log claim and its volume are made anew at the new path, and the tmpfs
mounts there with K3s restarted on it; `logwisp`, updated with `logs` whatever was
named, moves LogWisp; the old mount goes last, its unit after it, so a run that
stops short is taken up by the next.

## 8. The session image

```sh
./deploy/update.sh image
```

The image is the static `vif_headless` binary with `/LICENSE` and its build's
`/NOTICES` ([Packaging §1](packaging.md#1-shared-guidelines)) beside it. The
command builds it once with Docker, refuses an image without the
`headless` OCI label, runs its own `-check` as UID 65532 read-only with no network,
imports it into K3s, waits for the CRI, which the kubelet asks, to list it, pins it,
records it as an installed router's `VIF_ROUTER_IMAGE` (§11 writes the first),
removes older tags, and restores the Docker baseline. Docker's store keeps the
digest-pinned Go base and BuildKit's Go module and build caches, pruned least
recently used first to `VIF_BUILD_CACHE_LIMIT` (default `3gb`), so a rebuild
downloads only new modules and compiles only what changed; a Docker that was already
running only has the image removed and keeps its own cache policy. Pinned, because
the kubelet deletes images no pod uses once the disk passes 85%, and between matches
none does. Later runs rebuild only when `cmd`, `internal`, `pkg`, `go.mod`, `go.sum`
or the Dockerfile changed since the installed tag, or that image is missing or
unpinned.

## 9. The fleet objects and the shared volumes

```sh
./deploy/update.sh objects wad             # namespace, quota, policy, Role; the scenario volume's files
```

On a cluster without the `vif` namespace the script reports every object pending
without a diff, since nothing can be dry-run against a namespace that does not
exist, and applies them in order, the namespace first. The network policy admits
the game port from `${NODE_POD_ADDRESS}` alone, the node's address on the pod
network, which the script renders from the node's pod CIDR (flannel's `cni0` is
its first address); applied unrendered, the file is refused.

The two local volumes are pinned to this node (`nodeAffinity` is immutable), so
`update.sh` reports a change to them and applies none, save the log volume's move
with the tmpfs (§7). Create them once:

```sh
NODE_NAME=$(sudo kubectl get nodes -o jsonpath='{.items[0].metadata.name}')
: "${NODE_NAME:?no node came back from kubectl}"
for f in 05-log-volume 07-wad-volume; do
  sed "s|\${NODE_NAME}|$NODE_NAME|g" "deploy/k3s/$f.yaml" | sudo kubectl apply -f -
done
sudo kubectl get pv vif-fleet-logs vif-fleet-wad    # values: ["<node>"], Available
```

`WaitForFirstConsumer` leaves both claims `Pending` until something mounts them.
Bind them with the checked-in probe, which loads a scenario through the wad claim
(`td`: `fighter` is the image's own and would prove nothing) and writes a record
through the log claim:

```sh
VIF_TAG=$(git rev-parse --short=8 HEAD)
sed -e "s|\${IMAGE}|docker.io/library/vif:$VIF_TAG|g" -e "s|\${SCENARIO}|td|g" \
  deploy/k3s/06-log-volume-check.yaml | sudo kubectl apply -f -
sudo kubectl -n vif wait --for=jsonpath='{.status.phase}'=Succeeded \
  pod/vif-log-volume-check --timeout=90s
sudo jq -r 'select(.fields.msg == "scenario loaded") | .fields | "\(.name) \(.digest)"' \
  /var/log/vif/fleet/volume-check.jsonl                # td <digest>, not embedded
sudo kubectl -n vif delete pod vif-log-volume-check --wait=true
sudo find /var/log/vif/fleet -maxdepth 1 -name 'volume-check*.jsonl' -delete
```

`30-session.yaml` is a template, not an object: the router builds the same Job
and Service per session (`tool/vif-router/manifest.go`), and `session.sh create`
renders the file itself. Scenarios live on the node volume, not in the image, so
`./deploy/update.sh wad` changes what the fleet serves without a rebuild; a running
match keeps the tree it mounted.

## 10. LogWisp, the node log reader

One node service reads `/var/log/vif/fleet/*.jsonl` and serves SSE on loopback, as a
member of the files' group: a session writes its log 0640 (`vlog`), and a file it
cannot read is a `Cannot read file` warning in its journal. It holds no Kubernetes
credential and is built from upstream LogWisp `main`, whose head `./deploy/update.sh`
compares with the installed binary:

```sh
./deploy/guest/install-logwisp.sh            # once; later: ./deploy/update.sh logwisp
systemctl is-active logwisp.service
test "$(sudo ss -ltnH 'sport = :8081' | awk 'NR == 1 {print $4}')" = 127.0.0.1:8081
```

The stream leaves out TRACE records and the `admit` sub's, which name where a dial
came from or a player is reached and stay in the node's files. Beyond that, what it may lose is the
`rate_limit` in [`aggregator.toml`](../deploy/logwisp/aggregator.toml) and nothing
else; §16 names the symptoms of a queue below the burst.

## 11. The router

[`tool/vif-router`](../tool/vif-router/README.md) is the narrow HTTP boundary
between the site and the `vif` namespace, the native front door on 7777, and the
browser route's WebSocket end. Its settings are
[`deploy/guest/vif-router.env`](../deploy/guest/vif-router.env): edit them
there, never on the node. First install, after §9 applied its Role:

```sh
make router
getent group vif-router >/dev/null || sudo groupadd --system vif-router
id -u vif-router >/dev/null 2>&1 || sudo useradd --system \
  --gid vif-router --home-dir / --shell /usr/bin/nologin vif-router
sudo install -d -o root -g vif-router -m 0750 /etc/vif-router
sudo install -o root -g root -m 0755 bin/vif-router /usr/local/bin/vif-router
sudo install -o root -g vif-router -m 0640 \
  /var/lib/rancher/k3s/server/tls/server-ca.crt /etc/vif-router/server-ca.crt
{ cat deploy/guest/vif-router.env
  echo "VIF_ROUTER_IMAGE=docker.io/library/vif:$(git rev-parse --short=8 HEAD)"; } |
  sudo install -o root -g vif-router -m 0640 /dev/stdin /etc/vif-router/router.env
bin/vif-router keygen |
  sudo install -o root -g vif-router -m 0640 /dev/stdin /etc/vif-router/ticket.key
sudo install -D -o root -g root -m 0755 deploy/guest/vif-router-refresh-token.sh \
  /usr/local/libexec/vif-router-refresh-token
sudo install -o root -g root -m 0644 -t /etc/systemd/system \
  deploy/guest/vif-router.service \
  deploy/guest/vif-router-token.service deploy/guest/vif-router-token.timer
sudo systemctl daemon-reload
sudo systemctl enable --now vif-router-token.timer vif-router.service
curl -fsS http://127.0.0.1:9080/readyz      # ok
```

The image line names the tag §8 imported, and the key is the ticket seed
`VIF_ROUTER_TICKET_KEY` names, without which the router does not start. From then
on, `./deploy/update.sh router` rebuilds once a package the router builds from
(`go list -deps ./tool/vif-router`), `go.mod` or `go.sum` changed since the installed
binary's revision, or the settings the env file sets as `vif-router settings` reads
them, or the unit's directives, differ (a comment or a spelling changes neither),
installs the env file and unit, restarts behind an empty-fleet gate, and keeps one
`.previous` set to roll back to. The router makes the standing
sessions `VIF_ROUTER_STANDING` names as it starts and removes them as it stops, so
an update that stops it meets an empty fleet and they come back on the new revision
([fleet design §9](kubernetes-fleet.md#9-the-session-routes)).
`VIF_ROUTER_SPECTATE_DOMAIN=player`, as the env file ships, starts every pod in
the player domain, so a standing session's spectators see what its bots see alone,
at 10 to 15 kB/s a spectator where the shared domain is 1 to 2; `shared`, or the
line left empty, shows the shared world alone.

The credential is a short-lived ServiceAccount token in a file, re-read on every
request and rotated by the root timer; never give the router the node's root
kubeconfig. Open 9080 to the site host only: the node filter admits
`operator_ports` from `operator_addr` alone, so add it in
`/etc/nftables.d/vif-operator.nft` (`define operator_ports = { 22, 9080 }`) and load
it with `sudo nft -f /etc/nftables.conf`, as `update.sh filter` does, never a unit
restart, whose stop may flush the ruleset (§6). There is deliberately no delete
endpoint: an anonymous caller must not end somebody else's match.

## 12. The site's edge

Site configuration, kept outside this repository. What the router needs from
the edge in front of 9080:

- **Publish only `/vif/api/sessions`, `/vif/api/logs`, `/vif/api/keys`,
  `/vif/api/auth/*` and `/vif/ws/<session-id>`.** `/healthz`, `/readyz` and any later
  router path stay on the node. `GET /vif/api/keys` is the public key the router's
  tickets verify under, for a host that admits the site's players by them.
- **Forward `Upgrade` and `Connection` on `/vif/ws/<session-id>`.** The router answers
  the WebSocket handshake itself and splices the socket to the pod.
- **Leave `Origin` untouched.** The router compares it with the origins
  `VIF_ROUTER_WEB_ORIGIN` lists and refuses any other.
- **Limit open sockets and handshakes per player on `/vif/ws/<session-id>`.** The
  router's join budget counts dials a minute, `VIF_ROUTER_ROUTE_MAX` a session's
  players' connections and `VIF_ROUTER_SPECTATORS_PER_ADDRESS` an address's
  spectators of one session; none bounds the sockets one player holds open over
  every session.
- **Leave room on `/vif/ws/<session-id>` and 7777 for `VIF_ROUTER_SPECTATORS`
  long-lived connections a session.** A spectator holds one connection for as long
  as it watches ([Fleet §9](kubernetes-fleet.md#9-the-session-routes)); an edge that
  admits fewer in all, or per address, than the router does is the audience's real
  ceiling. Under the player domain each is sent 10 to 15 kB/s of a standing
  session, 50 Mbit/s for the shipped two at 256 spectators each: size the uplink,
  or `VIF_ROUTER_SPECTATORS`, to it.
- **Pass `/vif/api/logs` unbuffered, with an hour-long read timeout.** It is one
  long-lived SSE response; a buffer or a short timeout stalls or truncates it.
- **Overwrite the header `VIF_ROUTER_CLIENT_ADDRESS_HEADER` names with the player's
  address.** It keys the per-player join and creation budgets, and is believed from the
  peers `VIF_ROUTER_ROUTE_PROXY_FROM` names; a list, a create, an account request or a
  browser's join that names none is charged to the edge's own address, one budget for all
  of them, and a log stream that names none is no address's share. With no header named,
  the API and browser routes charge none.
- **Keep any idle-connection bound on the TLS path above three seconds.** A browser
  session holds one connection for the whole match; the link probe crosses it every
  200 ms each way, and the game drops a link silent for five seconds. A spectator
  sends nothing after its handshake, and its feed may be silent that long while its
  session is held.
- **Where the edge ends TLS for 7777, a `stream` server on 7777 with the site's
  certificate, forwarding to the node's 7777 with `proxy_protocol on`; then
  `VIF_ROUTER_ROUTE_PROXY_PROTOCOL=true` and `VIF_ROUTER_ROUTE_SECURE=true`.** The
  router reads the edge's PROXY header (version 1, the one nginx writes) ahead of
  the route frame and budgets the player's address; without it the edge's address
  would be every player's. The links it hands out then read `vifs://`.
  A native dial binds what it proves to the certificate it was shown, so whatever renews
  the edge's writes the next one's `sha256:<hex>` line to the node file
  `VIF_ROUTER_ROUTE_LEAVES` names before the edge serves it
  ([Auth design §4](auth-session-design.md#4-the-router-and-the-deployment)).
  `VIF_ROUTER_ROUTE_PROXY_FROM` names the address the node sees the edge connect from,
  the one the node's filter admits to 9080 (§11), so no other peer that reaches 7777
  names an address of its choosing. The env file holds `any`, which believes whoever
  reaches the port, and the node's own value is given once,
  `./deploy/update.sh --proxy-from '<address>[,<address>...]' router`, which each later
  update carries; [the runbook](../deploy/runbook.md#deploy-a-change) says how to read it and
  how a wrong one shows.
- **`/vif/api/auth/*` with `Cookie` and `Authorization` passed through untouched,
  nothing cached.** The identity service's routes, forwarded by the router byte for
  byte: registration, the two-step sign-in, logout, the account's view. The sign-in
  a page gets is a cookie on this origin, which the browser route's upgrade carries.

The page that opens the socket must permit it; `connect-src 'self'` does.
[`deploy/website/vif.nginx.example`](../deploy/website/vif.nginx.example) is a
reference edge, with placeholder addresses, that meets these.

The launcher is [`web/`](../web) after `make wasm`, copied to the site as it stands:
the page with what the build writes beside it, `vif.wasm`, `wasm_exec.js`,
`NOTICES` and the page's two scripts, `terminal.js` and `worker.js`, which no commit
holds; editing a path in it forks the launcher. A site that renames the files names
them on the script element
([multi-platform §6](multi-platform.md#6-browser-launch-arguments)).

## 13. First session

The acceptance check for the node, and the one to repeat after any change to a live
workload, the router, the Role, the mount or LogWisp. Have `bin/vif` ready on a
second machine: **the two-minute first-join clock starts when `allocate` returns.**

```sh
curl -fsS http://127.0.0.1:9080/readyz && ./deploy/k3s/session.sh blockers &&
  SESSION_ID=$(./deploy/k3s/session.sh allocate)
bin/vif -join '<join target>'                    # on the second machine, at once
./deploy/k3s/session.sh state "$SESSION_ID"     # phase=occupied, guests>=1
```

From a third terminal on that machine, the front door seats a second guest, and
refuses what it must before dialing a pod:

```sh
bin/vif -join '<join target>'                             # guests>=2
bin/vif -join 'vifs://<site-host>:7777/0000000000000000'    # no such session
```

Where the browser route is published, check it in the same window, from off the
node, against `https://<site-host>/vif/ws/<session-id>`:

```sh
ws=https://<site-host>/vif/ws/<session-id>
code() { curl -o /dev/null -sw '%{http_code}\n' "$@"; }
code "$ws"                                                           # 400
code -H 'Connection: Upgrade' -H 'Upgrade: websocket' \
     -H 'Origin: https://elsewhere.example' "$ws"                    # 403
code -H 'Connection: Upgrade' -H 'Upgrade: websocket' -H 'Origin: https://<site-host>' \
     -H 'Sec-WebSocket-Version: 13' -H 'Sec-WebSocket-Key: AAAAAAAAAAAAAAAAAAAAAA==' "$ws"   # 101
bin/vif -join 'wss://<site-host>/vif/ws/<session-id>'                # guests>=3, on the second machine
```

The join is also the way in from a network that blocks 7777.

Then prove the policy is enforced and the node is exempt from it, with the session
still live:

```sh
POD_IP=$(sudo kubectl -n vif get pod -l "vif.lixenwraith.dev/session=$SESSION_ID" \
  -o jsonpath='{.items[0].status.podIP}')
: "${POD_IP:?no session pod is running}"
bash -c "</dev/tcp/$POD_IP/7778" && echo "node -> 7778 open"
sudo kubectl -n default run np-probe --rm -i --restart=Never --image=busybox --quiet \
  --command -- sh -c "for p in 7777 7778; do nc -zw2 $POD_IP \$p && echo \$p open || echo \$p refused; done" </dev/null
```

Expect the node line, then `7777 refused` and `7778 refused`: a pod admits its game
port from the node alone (D7). Either open means NetworkPolicy is not enforced; the
node line failing means node traffic is not exempt, and the router, which reads
each pod's `/health` and places every player from the node (D5), cannot place a
session.

Quit the client, read the session's file before it goes, then delete:

```sh
sudo jq -s -e --arg id "$SESSION_ID" 'map(select(.sub != null)) | length > 0 and
  all(.[]; .fields.session_id == $id)' "/var/log/vif/fleet/$SESSION_ID.jsonl"
./deploy/k3s/session.sh delete "$SESSION_ID"
./deploy/k3s/session.sh status                   # the standing sessions alone, five active units
```

If it fails, separate the router from the workload: `session.sh create` renders
the same template without the router, and the pod answers to the name it was
given, from the node on its own address (`bin/vif -join "vif://$POD_IP:7777/s1"`).

```sh
FIRST_JOIN=20m EMPTY_GRACE=20m ./deploy/k3s/session.sh create s1 \
  "docker.io/library/vif:$(git rev-parse --short=8 HEAD)"
./deploy/k3s/session.sh delete s1
```

A pod's `/health` answers on its pod IP without a Service:
`curl -fsS "http://$POD_IP:7778/health"`. Read its words — `live`, `ready`,
`phase` — rather than a moving tick: a vacant pod is `ready=true clock=paused`.

## 14. The reboot gate

A reboot ends every match. Drain, reboot, and check what a reboot can undo, then
run §13 again:

```sh
./deploy/k3s/session.sh drain && sudo systemctl reboot
# after reconnecting:
sudo kubectl get nodes -o wide                  # Ready
free -m                                         # Swap total 0
sudo nft list ruleset | grep '^table'           # inet vif, no inet filter
sudo iptables -S FORWARD | head -1              # -P FORWARD ACCEPT
findmnt -no TARGET,FSTYPE,SIZE /var/log/vif/fleet
./deploy/update.sh --diff                       # every component current
./deploy/k3s/session.sh status
```

## 15. Operating

Day-to-day is [`deploy/runbook.md`](../deploy/runbook.md). One line ends every
session and names why:

```json
{"msg":"session ended","phase":"expired","reason":"roster empty for 1m30s","guests":0,"tick":240}
```

`reason` is `no guest connected within …`, `roster empty for …`, `drained`,
`drain deadline … reached holding N guest(s)`, or an operator's cause. Sessions
expiring with `no guest connected` far more often than players report failed joins
is a broken path between the page and the forwarded ports; start at the
EndpointSlice and walk outward with §16. Open work is in [todo](todo.md#fleet).

## 16. Troubleshooting

### When the boundary looks wrong

The namespace, quota, policy and Role are what `./deploy/update.sh objects` applies
from their four files, and the session pod is what the router builds
(`tool/vif-router/manifest.go`, mirrored by `30-session.yaml`). These assertions
name which one drifted; none of them belongs in a deployment that is going well.

Restricted admission must refuse a privileged pod and a direct `hostPath`:

```sh
sudo kubectl -n vif run pstest --image=busybox --restart=Never \
    --overrides='{"spec":{"containers":[{"name":"c","image":"busybox","securityContext":{"privileged":true}}]}}'
# expect: forbidden ... violates PodSecurity "restricted"

sudo kubectl create --dry-run=server -f - <<'YAML'
apiVersion: v1
kind: Pod
metadata: {name: vif-hostpath-must-fail, namespace: vif}
spec:
  restartPolicy: Never
  automountServiceAccountToken: false
  securityContext: {runAsNonRoot: true, seccompProfile: {type: RuntimeDefault}}
  containers:
    - name: check
      image: registry.k8s.io/pause:3.10
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        runAsNonRoot: true
        capabilities: {drop: ["ALL"]}
      volumeMounts: [{name: forbidden, mountPath: /forbidden, readOnly: true}]
  volumes:
    - name: forbidden
      hostPath: {path: /var/log/vif/fleet, type: Directory}
YAML
# expect: a refusal naming restricted / hostPath
sudo kubectl -n vif delete pod pstest --ignore-not-found
```

The router must be able to allocate without being able to read a Secret or a pod
log:

```sh
for check in \
  'create jobs.batch:yes' 'delete jobs.batch:yes' 'create services:yes' \
  'list services:yes' 'list pods:yes' 'list endpointslices.discovery.k8s.io:yes' \
  'list resourcequotas:yes' 'get secrets:no'
do
  verb=${check%:*}; want=${check#*:}
  got=$(sudo kubectl auth can-i $verb \
    --as=system:serviceaccount:vif:vif-router -n vif)
  test "$got" = "$want" || printf 'RBAC DRIFT: %s = %s, want %s\n' "$verb" "$got" "$want"
done
test "$(sudo kubectl auth can-i get pods --subresource=log \
  --as=system:serviceaccount:vif:vif-router -n vif)" = no
```

A live session's Job must carry exactly the shape the template describes — one
container, no token, no `hostPath`, no `-log-stdout`, the log PVC only in the game
container, and its own session id on the command line as its log tag and name:

```sh
sudo kubectl -n vif get job "vif-session-$SESSION_ID" -o json |
  jq -e --arg id "$SESSION_ID" '
    .spec.template.spec as $pod |
    ($pod.automountServiceAccountToken == false) and
    ($pod.containers | length == 1) and
    ($pod.containers[0].name == "session") and
    ($pod.containers[0].args | index("-l=/var/log/vif-fleet") != null) and
    ($pod.containers[0].args | index("-log-session-id=" + $id) != null) and
    ($pod.containers[0].args | .[index("-name") + 1] == $id) and
    ($pod.containers[0].args | index("-log-stdout") == null) and
    any($pod.containers[0].volumeMounts[]?;
      .name == "fleet-logs" and .mountPath == "/var/log/vif-fleet") and
    any($pod.volumes[]?;
      .name == "fleet-logs" and
      .persistentVolumeClaim.claimName == "vif-fleet-logs") and
    all($pod.volumes[]?; has("hostPath") | not) and
    all($pod.initContainers[]?; all(.volumeMounts[]?; .name != "fleet-logs")) and
    ($pod.containers[0].securityContext.allowPrivilegeEscalation == false) and
    ($pod.containers[0].securityContext.readOnlyRootFilesystem == true) and
    ($pod.containers[0].securityContext.runAsNonRoot == true) and
    ($pod.containers[0].securityContext.capabilities.drop | index("ALL") != null)'
```

LogWisp must hold the tmpfs read-only through the group alone, run the files the
repository holds, and depend on neither K3s nor the router:

```sh
LOGWISP_PID=$(systemctl show logwisp.service -p MainPID --value)
sudo grep '^Groups:' "/proc/$LOGWISP_PID/status" |
  grep -Eq '(^|[[:space:]])65532([[:space:]]|$)'
sudo nsenter -t "$LOGWISP_PID" -m -- \
  findmnt -no TARGET,FSTYPE,OPTIONS /var/log/vif/fleet
sudo cmp -s deploy/logwisp/aggregator.toml /etc/logwisp/vif-fleet.toml
sudo cmp -s deploy/guest/logwisp.service /etc/systemd/system/logwisp.service
systemctl show logwisp.service -p Requires -p Wants -p After
unset LOGWISP_PID
```

The host `findmnt` stays `rw`; inside LogWisp's mount namespace the final entry for
that target must contain `ro`. `RequiresMountsFor=` may add a mount requirement,
but `Requires`, `Wants` and `After` must not name `k3s.service` or
`vif-router.service`.

NetworkPolicy enforcement is per-pod and cannot be seen before a pod exists. K3s
embeds the kube-router controller in the `k3s` process, so there is no
`kube-router` pod to find; the proof is a counter delta across one connection, not
the existence of the API object:

```sh
sudo iptables-save -c | grep 'KUBE-POD-FW-'
# Make one game-port connection, then repeat and confirm a counter moved.
```

### When a join does not arrive

**Walk outward from the pod, never inward from the Internet.** Each boundary names
one component; a single test from a browser combines all of them and names none.
These commands read a session that is live, so create one with an extended
`FIRST_JOIN` first (`session.sh create`, §13) and set `SESSION_ID` to its identity.
`bash -c "</dev/tcp/host/port"` is enough when `nc` is absent:

```sh
SERVICE="vif-session-$SESSION_ID"
sudo kubectl -n vif get endpointslice \
  -l "kubernetes.io/service-name=$SERVICE" -o wide
POD_IP=$(sudo kubectl -n vif get pod \
  -l "vif.lixenwraith.dev/session=$SESSION_ID" \
  -o jsonpath='{.items[0].status.podIP}')
CLUSTER_IP=$(sudo kubectl -n vif get svc "$SERVICE" -o jsonpath='{.spec.clusterIP}')

bash -c "</dev/tcp/$POD_IP/7777"          # pod route and policy
bash -c "</dev/tcp/$CLUSTER_IP/7777"      # Service DNAT
bash -c "</dev/tcp/192.0.2.20/7777"       # the front door and the node filter
```

From the host that forwards to the node, test `192.0.2.20:7777`. Test the public
address only from an off-box machine (§2). A join through 7777 that times out while
the pod answers from the node is the host's forward, or a node filter older than
its rule (`./deploy/update.sh --diff filter`); a refusal in words is the front door
answering, and
[fleet design §9](kubernetes-fleet.md#9-the-session-routes) names each.

When a step does not answer, take counter snapshots immediately before and after
**exactly one** connection attempt. The last rule whose counter moves names the
component that handled the packet:

```sh
sudo iptables-save -c > /tmp/iptables.before
sudo nft list ruleset > /tmp/nft.before
# Make exactly one connection attempt here.
sudo iptables-save -c > /tmp/iptables.after
sudo nft list ruleset > /tmp/nft.after
diff -u /tmp/iptables.before /tmp/iptables.after
diff -u /tmp/nft.before /tmp/nft.after

sudo conntrack -L -p tcp | grep 7777
sudo tcpdump -ni cni0 'tcp port 7777'
```

Each row below is a dead end until its meaning is known:

| Observation | What it means |
|---|---|
| Every rule in `iptables-save -c` accepts, but the connection still fails. | Another nftables table can drop on the same hook. Only `nft list ruleset` shows every table — usually a surviving `table inet filter` with `policy drop` (§6). |
| One before/after attempt changes a counter. | The last moving rule identifies the component that handled the packet; take both `iptables-save -c` and `nft list ruleset` around one attempt. |
| Forward counters move but the tuple has no conntrack entry. | The packet was accepted for forwarding and dropped by another hook before the routing decision completed. |
| Traffic is visible on `cni0`. | It reached the pod side of routing. A moving `KUBE-POD-FW-*` counter proves the NetworkPolicy path ran. |
| A create answers `504 session_not_ready` and the pod never leaves `Init`. | The config check could not start. `kubectl -n vif describe pod` names the image it could not pull, usually an unpinned one the kubelet deleted at 85% disk: `./deploy/update.sh` imports it again, pinned. |
| The handshake answers `400` with no `Upgrade` reaching the router. | An edge that dropped the hop-by-hop headers; the browser route needs `Upgrade` and `Connection` forwarded (§12). |
| Pod traffic that crossed the node before does not now. | `FORWARD` policy is `DROP`. Docker sets it and a stop does not restore it (§4). |
| A LogWisp or hand-run Docker build cannot resolve DNS. | A node filter older than its `docker0` rule (`./deploy/update.sh --diff filter`). The session image builds with `--network host` and never crosses `docker0`. |
| `kubectl auth can-i get pods/log` answers `yes`. | Positional `pods/log` parses as `TYPE/NAME`. Use `--subresource=log`, as the RBAC check above does. |
| LogWisp shows no lines written before it started. | A watcher seeks to end-of-file on discovery. The source needs `from = "start"` (§10). |
| `dropped_writes` rises on `/status` with one reader and an idle node. | Records lost from a burst larger than `client_buffer_size`, not backpressure. Keep that queue at or above the `rate_limit` burst (§10). |
| `Watcher failed … watcher stopped` in LogWisp's journal. | Read only the invocation running the installed binary (§10); earlier entries belong to whatever it replaced. |
| `curl` to `:9080` is refused right after `systemctl start`. | The refusal is real: `Type=notify` returns only once both listeners are bound. Read the router's journal. |
| Testing the public address from the host returns an immediate RST. | Host-originated traffic can bypass the forward. Test from off-box, or test the node address directly (§2). |
