# Node runbook

Day-to-day operations on the K3s node, from the vif repository root.
[`../doc/kube-docker-deploy.md`](../doc/kube-docker-deploy.md) commissions a node;
this page is what you run afterwards.

## Deploy a change

```sh
git pull
./deploy/update.sh --diff      # what differs, per component; changes nothing
./deploy/update.sh             # the same diffs, then the updates, in order
./deploy/update.sh wad image   # only the named components
```

Components are `filter` (the node's `inet vif` table), `logs` (the log tmpfs's
mount, K3s's drop-in on it, the cleanup and its timer, the journal's retention),
`k3s` (the kubelet's reservation, a K3s drop-in), `objects` (namespace, quota,
policy, Role), `wad`, `image`, `router` and `logwisp`. A current one is skipped.
Installed lines print green and incoming ones red; a file the update removes prints
as `deleted <path>`. `k3s`, `image`, `router` and `logwisp` need an empty fleet:
`k3s` restarts K3s, and the router with it. So does `logs` when K3s's drop-in on the
mount changed, or once as it moves the tmpfs to its dash-free path
([Fleet deploy §7](../doc/kube-docker-deploy.md#7-the-nodes-log-tmpfs)), `logwisp`
with it; the cleanup, the journal's retention and the mount's options,
reloaded in place with its files kept, update under a match. An update that needs
the fleet empty says `Servers are restarting for an update` to every session, a
standing one's spectators too, and where a match may be in play waits `--notice`
seconds, 60, then drains the fleet; Ctrl-C in that wait keeps it, and the line names
the components that update without it. `filter` and `wad` never interrupt a match,
since established connections and running pods keep what they started with. `router`
and `logwisp` keep one `.previous` set, which [`guest/README.md`](guest/README.md)
restores, as it removes the reservation; every other component comes back by running
`update.sh` for it at the earlier revision, which rebuilds the session image that
`image` removed. Settings for the router are
[`guest/vif-router.env`](guest/vif-router.env), committed here and never edited on
the node. The edge's addresses, which this public repository does not hold, are given
once, as the node sees them, and every later update carries them over:

```sh
./deploy/update.sh --proxy-from '<address>[,<address>...]' router
./deploy/update.sh --proxy-from any router    # back to trusting whoever reaches the ports
```

Until then the router starts under the file's `any`, safe only while nothing but the
edge reaches its ports; it refuses to start with `VIF_ROUTER_ROUTE_PROXY_PROTOCOL` on and
no edge named.

The address is the one the node sees the edge connect from, which is the edge's own only
where nothing on the way rewrites it; whatever else reaches the node from it is believed
as the edge is. With the site's lobby open in a browser, this prints it, on the lines
whose peer is not loopback:

```sh
sudo ss -Htn state established '( sport = :7777 or sport = :9080 )'
```

An update cannot tell a wrong one, since it probes the router from loopback, always
believed: join a session through the site after it. A wrong one closes every native dial
and has the browser's players share one budget, each recorded as
[Why a helper refused](#why-a-helper-refused) lists.

The certificates the edge serves are named in `/etc/vif-router/route.leaves`, a
`sha256:<hex>` line each, which no update writes: whatever renews the edge's certificate
adds the next one's line before the edge serves it and drops the last one's after. The
router reads it for each dial, so nothing restarts. Write the file anew and move it into
place: one malformed or naming none leaves the last whole reading standing, and the
router's record says so. Without the file native dials still join, bound to no
certificate at a pod. The digest is the certificate's own:

```sh
openssl x509 -in '<certificate>' -outform der | sha256sum
```

## Where things stand

```sh
./deploy/k3s/session.sh status
./deploy/k3s/session.sh blockers
./deploy/k3s/session.sh state '<session-id>'
```

`status` gives every fleet object a verdict — a match in play, a standing session,
a Job that finished and is waiting for the router or its `ttlSecondsAfterFinished`,
a pod still terminating — then the fleet log files and the five units. `blockers` is that
report as an assertion: `the fleet is empty` and exit 0, or the same annotated
lines and exit 1; a standing session is no blocker while the router runs, since the
router removes it as it stops. It is the check `update.sh` and the image and router
helpers make before they replace anything, so run it by hand to learn why one
refused without starting another. `state` prints one line of what the fleet reports about
one session — phase, roster, clock, tick, the window it has left and its join
target — and exits non-zero once that session has left the fleet.

## Empty the fleet

`k3s`, `image`, `router`, `logwisp` and a K3s restart or move by `logs` update over
an empty fleet, the standing sessions of a running router apart, which stopping it
removes. `update.sh` tells the sessions and drains it; by hand:

```sh
./deploy/k3s/session.sh drain
./deploy/k3s/session.sh drain --force    # only after the plain form timed out
```

It deletes every fleet Job and Service, waits up to 60 seconds for the
background-cascaded pods, removes the session log files, and fails loudly if
anything survives; a running router's standing sessions and their logs are left to
it. `--force` then abandons the surviving pods with a zero grace period: nothing
replaces them, because their Jobs are already gone, but a container can outlive its
object until the kubelet reaps it, and the fleet counts it until then. **Either form destroys retained log evidence** — snapshot
first if a gate still needs it:

```sh
sudo cp -a /var/log/vif/fleet/. "$(mktemp -d /tmp/vif-logs.XXXXXX)/"
```

A single session goes without touching the rest. `delete` deletes its Job in the
foreground, so the Job outlives its pod's drain and the lobby lists the session as
`draining`, with what the drain has left, while its players read that it closes;
it waits for the pod, removes only that session's log files, and prints its own
verdict, what it removed or, exiting 1, that the fleet held nothing of that name —
so read the session's JSONL before running it, not after. It refuses a
standing session, which the running router would make again; restarting the router
makes every standing session anew:

```sh
./deploy/k3s/session.sh delete '<session-id>'
```

## Close one game

```sh
./deploy/game.sh list
./deploy/game.sh announce 'This game closes in a minute' '<session-id>'
./deploy/game.sh drop '<session-id>' ['<text>']
```

`list` is the router's own listing, each game by its session id: the ones the
site's servers run (`hosted`) and the public ones players host through it
(`routed`), with scenario, phase, players and what each has left. `drop` closes
one of either kind for good, its players told the text first. A hosted one is
announced the text, which its players read for `VIF_DROP_NOTICE` seconds (5), and
then goes to `session.sh delete`, above, its server saying it is closing; with no
text it goes at once. A routed one is the router's (`POST /admin/drop`): its host
says the text to its game, the router's own line when none is given, its door
closes a second later and its name is refused for the away window; a private one,
on no list, goes by the session id its link ends with, which a player reporting it
gives: the router logs a door by its number, never its name. Its players then lose
their host. An id that is neither answers `no game <session-id>`
and exits 1.

## Ask for a session

The path a player takes, from the node. It prints the identity on stdout and the
join target on stderr, with the browser link where one is published, so a shell can
capture one and a person can read the other:

```sh
SESSION_ID=$(./deploy/k3s/session.sh allocate)       # deployment defaults
SESSION_ID=$(./deploy/k3s/session.sh allocate 1 debug td)
```

The arguments — players, log level, scenario, bots — are optional, in that order,
and bounded by `-players-max`, `-log-level-min`, the installed scenarios and
`-bots-max`; `GET /vif/api/sessions` advertises what this deployment accepts as
`limits`. `HOLD=true` makes it an operator's create, which waits its whole life for
a first guest, and `announce` says a line to everyone in every session, or in one:

```sh
HOLD=true ./deploy/k3s/session.sh allocate 4 info td
./deploy/k3s/session.sh announce 'Servers are restarting for an update'
```

## Fill and load the fleet

What one address cannot do from outside, done from the node:

```sh
./deploy/k3s/fleet-test.sh fill            # held sessions until the router answers fleet_full
./deploy/k3s/fleet-test.sh stress 10 td 1  # ten td sessions, each joined by a headless bot
./deploy/k3s/fleet-test.sh clear           # remove what either made
```

`fill` makes operator's sessions, each waiting its whole life for a first guest,
until the router refuses the next as `fleet_full`, so a Launch from the lobby meets
a full fleet; they are real sessions, which the lobby lists and anyone joins.
`stress` makes its sessions and joins each from the node with a headless run of
bots, through the front door behind a PROXY header naming an address of its own
(192.0.2.0/24), so no two share a join budget. Every 15 s it prints each game's
phase, players and ticks a second, its pod's dropped ticks and digest mismatches,
and `kubectl top pods` where the cluster serves metrics; Ctrl-C ends it and removes
its sessions. The bots are worlds in the joining runs, outside the pods and their
quota: a large map costs the node that memory a bot, which the script prints
before it starts. A session's own bots stay closed (`VIF_ROUTER_BOTS_MAX`). The
ids `clear` removes are kept in `$XDG_RUNTIME_DIR`, else `~/.local/state/vif`, in a
directory only you may read, never `/tmp`.

## Load the router

Routed games stood in for, raised a level at a time against the running router
([Router: Load](../tool/vif-router/README.md#load)):

Load reads the router's door, API and PROXY switch from its variables, so it runs
with router.env's:

```sh
sudo sh -c 'set -a; . /etc/vif-router/router.env; exec vif-router load'    # ten games, then it asks at each level
sudo sh -c 'set -a; . /etc/vif-router/router.env; exec vif-router load -games 100,300,1000 -out load.jsonl'
sudo sh -c 'set -a; . /etc/vif-router/router.env; exec vif-router load -auto -hold 60s'    # unasked, to the first level not healthy
```

It prints each level's reading and verdict, gives a level that breaks back by itself,
and ends every stand-in as it stops or on Ctrl-C. Its games are private, so the
lobby lists none of them, but they take the router's ceiling and its doors while they
are held: a player's own dial is turned away where the load has filled either.

## Why a helper refused

| Message | Cause | Fix |
|---|---|---|
| `the fleet is not empty` | Printed by `blockers` after one annotated line per surviving object; the helper that called it then names its own refusal. A finished Job is the usual cause where the router is stopped: the router removes one within seconds of its pod's end, and its 120-second `ttlSecondsAfterFinished` otherwise, so the public session list is already empty while the update still refuses. | Wait out the TTL the report names, or `./deploy/k3s/session.sh drain`. |
| `a fleet object remained after allocation stopped` | A session was created between the first check and the stop. | Re-run `drain`; it waits for the cascade. |
| `the fleet did not drain` | A pod outlived the background cascade by more than 60 seconds. | `./deploy/k3s/session.sh drain --force` |
| `… is a standing session, which the router makes again under its name` | `delete` named a session the running router keeps for the lobby. | Leave it to the router; restarting the router makes every standing session anew. |
| `no session <session-id>: the fleet held no object and no log file of it` | `delete` named what the fleet does not hold: a session already gone, or a routed game, which is no Kubernetes object. | `./deploy/game.sh list`, then `./deploy/game.sh drop '<session-id>'` for a routed game. |
| `the worktree differs from HEAD` | Uncommitted changes. Updates build from HEAD, so they refuse to install something the tree does not describe; `--diff` still runs. | Commit, stash, or check out the revision you mean to deploy. |
| `empty the fleet first … or update only: …` | `k3s`, `image`, `router`, `logwisp`, or the log tmpfs's mount or drop-in, differs while a fleet object exists. | `./deploy/k3s/session.sh drain`, or run only the components it names. |
| `<component>: could not tell what is installed`, `… names no VIF_ROUTER_IMAGE; run update-vif-image.sh first` | `update.sh` checks every selected component before it changes any, and could not read this one; the line above says why. For `router` it is an installed env without `VIF_ROUTER_IMAGE`; for `logwisp`, upstream `main` unreachable. | `./deploy/update.sh image` first, or retry once upstream answers. |
| `revision is not on LogWisp main` | A revision given to a LogWisp helper names a commit upstream `main` does not contain: a pull-request head a squash merge discarded, or one a rewritten `main` dropped. | Give a commit on `main`, or none for its head. |
| `logwisp.service must be active before an update`, `vif-router.service must be active …; it is …` | The updater replaces a running service and keeps one rollback set; it will not install onto a stopped one, but for a router stopped with status 78, below. A router that stopped cleanly may be held by an update still under way, as the session image builds, or left by one cut short. | `sudo systemctl start` the unit it names, once no other update is running |
| `connected, but no vif session answered there` from a native join; in the router's journal `front door connection from a peer that is not the edge` or `a client address from a peer that is not the edge` | `VIF_ROUTER_ROUTE_PROXY_FROM` does not name where the edge connects from. The record's `peer` is an address the router saw instead. | Where that `peer` is the edge, `./deploy/update.sh --proxy-from '<address>' router` with it, its port left off; any other is somebody else's dial, and right to close. |
| `missing installed file: …` | The router or LogWisp updater found nothing installed to replace: the component was never installed on this node. | Install it first, [§10](../doc/kube-docker-deploy.md#10-logwisp-the-node-log-reader) or [§11](../doc/kube-docker-deploy.md#11-the-router) of the procedure. |
| `refusing to replace existing path: …` | `install-logwisp.sh` is the first install only, and LogWisp is already there. | `./deploy/update.sh logwisp` |
| `the vif-fleet identity is missing; install the log tmpfs first` | `install-logwisp.sh` reads the session logs through the `vif-fleet` group, which the log tmpfs install creates. | Install the log tmpfs ([§7](../doc/kube-docker-deploy.md#7-the-nodes-log-tmpfs)) first. |
| `the served stream bounds are not {...}` | The restarted LogWisp is not serving the queue, connection and timeout bounds in `deploy/logwisp/aggregator.toml`, so the install did not take. The previous build is already back. | Compare the message against `curl -fsS http://127.0.0.1:8081/status \| jq .server`. A LogWisp revision that lacks a setting is the usual cause. |
| `the staged LogWisp reads no sink bounds from ...aggregator.toml` | The HTTP sink block lost one of `client_buffer_size`, `max_connections` or `write_timeout_ms`, which the staged binary's `--dump` must show before anything is installed or stopped. | Restore the setting; the updater will not install a configuration it cannot check. |
| `Error: Failed to load config: …` | The staged LogWisp's `--check` refused `deploy/logwisp/aggregator.toml`; nothing is installed and the running LogWisp is untouched. | Fix the configuration the message names. |
| `vif-router.service` stopped with status 78 | The router refused a flag or a `VIF_ROUTER_` variable, or a key or certificate file one names, named in its one stop record (`journalctl -u vif-router`); the unit does not restart it. `vif-router settings` under the same variables shows the refusal without starting. | Mend [`guest/vif-router.env`](guest/vif-router.env) in the repository, or the argument that gave the value (`--proxy-from`), and run `./deploy/update.sh router`, which takes a router stopped so and starts it. |
| `vif-router.service is left stopped, as it was found` | An update of a router stopped with status 78 failed: that router ran nothing known good, so none is restored. The lines around it say why, and whether this revision's router was installed first. | Mend what they name and run `./deploy/update.sh router` again; with this revision's router installed, `sudo systemctl start vif-router.service`. |
| `mv: unrecognized option '--exchange'` | `update-vif-wad.sh` swaps the wad in one exchange of names, which needs coreutils 9.5; an older `mv` refuses it before anything moves. | Update coreutils. |
| `… must be disabled before the temporary build`, `containerd.service must be inactive …` | Docker is stopped, but a unit the build's cleanup would disable is enabled, or the distribution containerd runs without it. The node baseline keeps all three disabled. | `sudo systemctl disable --now docker.service docker.socket containerd.service` |
| `K3s does not list … after its import` | containerd took the image, but its CRI plugin, which the kubelet asks, did not list it within 30 seconds; the line ends with `crictl`'s last answer. The router keeps the image it had. | `sudo grep 'Failed to handle' /var/lib/rancher/k3s/agent/containerd/containerd.log` names the cause; then `./deploy/update.sh image` again. |
| `Docker has no buildx plugin, which this build needs` | The session image and LogWisp builds need BuildKit (cache mounts, a build secret); without the plugin, `docker build` falls back to the legacy builder, which rejects them. Checked before Docker starts. | `sudo pacman -S --needed docker-buildx` |

## Watch the stream

On the node:

```sh
curl --no-buffer -fsS http://127.0.0.1:9080/vif/api/logs
curl -fsS http://127.0.0.1:8081/status | jq '.server, .statistics'
```

Through the published edge, from anywhere:

```sh
curl --no-buffer -fsS https://<site-host>/vif/api/logs
```

`deploy/website/vif-log-viewer.html` is the browser equivalent; serve it and its
`.js` from the site's document root.

## Health

`vif-router.service` is `Type=notify`, so `systemctl start` returns once the
router answers; a probe straight after one is not a race.

```sh
curl -fsS http://127.0.0.1:9080/healthz
curl -fsS http://127.0.0.1:9080/readyz
sudo journalctl -u vif-router.service -n 50 --no-pager
sudo journalctl -u logwisp.service -n 50 --no-pager
```

Judge LogWisp's journal by the invocation running the installed binary; earlier
entries came from whatever it replaced:

```sh
sudo journalctl \
  "_SYSTEMD_INVOCATION_ID=$(systemctl show logwisp.service -p InvocationID --value)" \
  --no-pager
```

## Who dialed a session

The accepted socket's address is recorded on the node, under `admit` with the
doors players declare, and dropped from the published stream. Every player reaches a
pod through the router, which dials it from the node, so the record names the node's
address, and the router's own log names a pod's session and a door's number and
never the dialer, unless it refused the connection for lacking the edge's PROXY
header: a player's address is the site's edge's to know, which ends TLS for the
front door as for the browser route. The journal keeps the router's records two
weeks.

```sh
sudo jq -c 'select(.sub == "admit")' '/var/log/vif/fleet/<session-id>.jsonl'
```

## Preserve

`drain`, the cleanup timer and a reboot of the node remove log files. None
deletes the mount or the Bound PV/PVC, and nothing here should: deleting either is
a commissioning operation, not an operational one, and
[`guest/README.md`](guest/README.md) is where it lives.

After any change to a live workload, router binary, Role, mount or logging
service, finish with
[§13 of the procedure](../doc/kube-docker-deploy.md#13-first-session).
