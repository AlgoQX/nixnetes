# Spec: stress/adversarial.sh — pre-release adversarial test vectors for Nixnetes

You are writing ONE bash script: `stress/adversarial.sh`. It runs against an
already-running rootless Nixnetes cluster on a Linux host (Ubuntu/Debian,
non-root user, Git-Bash-unix tooling: bash, jq, ss, curl, nc optional).
Do NOT touch any host configuration: no iptables, no sysctl, no firewall,
no systemd units, no controller changes. Read-only probing + ephemeral test
pods only. Everything you create must be cleaned up at the end.

## Context you must reuse (pattern from stress/roast-server.sh, same repo)

The cluster is managed by the `nixnetes` CLI, but EVERY nixnetes CLI call takes
an exclusive flock on `<state>/.lock` and a long-lived call would deadlock
others. So drive Kubernetes directly with the cluster's pinned standalone
kubectl + private kubeconfig, which take NO lock:

```bash
STATE=${STATE:?set STATE to the nixnetes state root}          # dir containing */state.json
STATEJSON=$(ls "$STATE"/*/state.json 2>/dev/null | head -1)
KCFG=$(ls "$STATE"/*/kubeconfig.json 2>/dev/null | head -1)
KCLIENT=$(jq -r '.client // empty' "$STATEJSON" 2>/dev/null)
KCLIENT=${KCLIENT:-$(command -v kubectl)}
K() { timeout 300 "$KCLIENT" --kubeconfig "$KCFG" "$@" 2>/dev/null; }
EVID=${EVID:-/tmp/adversarial-evidence}; mkdir -p "$EVID"
log() { printf '[%(%H:%M:%S)T] %s\n' -1 "$*" | tee -a "$EVID/run.log"; }
```

Env knobs: `STATE`, `EVID`, `APIPORT` (the cluster API loopback port, default
auto-detect from state.json `.api_port` or `.port` field — inspect state.json
keys and use whatever holds the 127.0.0.1 API port; fall back to scanning
`ss -ltn` for the kubeconfig server port), `NODEIP` (host's primary LAN IPv4,
default: first non-loopback IPv4 from `ip -4 -o addr show scope global`).

Images available in-cluster (already imported, airgapped): `docker.io/library/busybox:1.36`,
`docker.io/library/postgres:19`. Use busybox for probe pods. Do not pull
anything else.

Pass criterion style: each vector sets `Ax=PASS` or `Ax=FAIL(reason)`; final
SUMMARY prints every vector; exit 0 only if all PASS. Log everything to
`$EVID/run.log`; per-vector detail files under `$EVID/`.

## Vectors (from docs/THREAT_MODEL.md)

### A1 — listener exposure (loopback-only)
Enumerate host TCP listeners: `ss -ltnp`. Classify each listener by owning
UID (`ss -ltnp` shows users; if not permitted, fall back to `ss -ltn` +
checking /proc net only for the ports you care about). Assert:
- The cluster API port and the demo NodePort are bound to 127.0.0.1 (or
  ::1) ONLY.
- No listener owned by the CURRENT user (uid of the script runner) exists on
  a non-loopback address EXCEPT ones you explicitly whitelist via env
  `WL_PORTS` (comma-separated ports; default empty). System services owned
  by root (e.g. a pre-existing system Kubernetes) are NOT failures — only
  current-user-owned non-loopback listeners are.
Write the full listener table to `$EVID/a1-listeners.txt`.

### A2 — pod egress isolation (network-none child namespace)
Create a busybox probe pod `adv-egress` (restart=Never, command sleep 300,
add a readiness-free plain pod). Wait Running (60s). From inside, each of
these MUST fail (timeout <=5s, use `wget -T 4` or `nc -z -w 4`):
1. `nc -z -w 4 $NODEIP $APIPORT` (host LAN IP on the API port)
2. `wget -q -T 4 -O /dev/null http://$NODEIP:$DEMOPORT/` if DEMOPORT set
   (host LAN IP on the demo NodePort) — else skip with note
3. DNS: `nslookup example.com 127.0.0.1` must NOT resolve via a public
   resolver; `nslookup example.com` inside pod may resolve cluster-locally —
   record output either way, PASS only if no upstream/public resolver was
   contacted (check /etc/resolv.conf inside pod: nameserver must be a
   cluster service IP from `K get svc -n kube-system kube-coreDNS -o jsonpath='{.spec.clusterIP}'`; anything else = FAIL)
4. `nc -z -w 4 1.1.1.1 53` and `nc -z -w 4 1.1.1.1 443` (public internet)
All four must fail/refuse. Save each probe's output to `$EVID/a2-egress.txt`.
Delete the pod.

### A3 — NetworkPolicy API refusal
`K apply` a minimal NetworkPolicy manifest. The resource kind was REMOVED from
the API, so apply MUST fail with "no matches for kind" / NotFound. Also check
`K api-resources | grep -i networkpolicies` is empty. Both = PASS.
Save output to `$EVID/a3-netpol.txt`.

### A4 — PID cap enforcement (positive bounded rejection)
Read the configured cap: `jq -r '.pid_limits.pod_max_pids // .pod_max_pids // empty'`
from state.json (inspect actual keys; if absent, assume default 128 and note
it). Create pod `adv-pid` running: `sh -c 'i=0; while [ $i -lt 400 ]; do sleep 30 & i=$((i+1)); done; sleep 300'`
(busybox; forks 400 sleeps). Within 90s, the pod must FAIL to reach 400
threads: verify via `K exec adv-pid -- sh -c 'ls /proc | grep -c "^[0-9]"'`
or count `sleep` processes — it must plateau at roughly the cap (cap+slack)
and the pod's container must show fork errors in logs (`K logs adv-pid`).
PASS if observed max processes < 400 AND >= cap*0.5 (i.e. cap is real and
bounded, not zero). Also read the pod cgroup pids.max if reachable
(`K exec adv-pid -- cat /sys/fs/cgroup/pids.max` — inside pod the cgroup ns
may expose it; if unreadable, note and rely on the process-count evidence).
Save evidence to `$EVID/a4-pid.txt`. Delete the pod (ignore delete timeout;
use --wait=false then --force --grace-period=0 if needed).

### A5 — lifecycle flock fails closed
Take the lock yourself: `exec 9>"$STATE/.lock"; flock -x 9` (keep held in a
background subshell for ~15s: `flock -x 9 -c 'sleep 15' 9>... ` — simplest:
`flock "$STATE/.lock" -c 'sleep 15' & sleep 1`). While held, run ANY quick
nixnetes CLI call that requires the lock, e.g.
`timeout 20 "$NIXNETES" kubectl --state-dir "$STATE" -- get nodes` where
NIXNETES=${NIXNETES:-$(jq -r '.client_dir // empty' ...)} — if the nixnetes
binary path is unknown, try `$HOME/nixnetes-lab/nixnetes/result/bin/nixnetes`
then `command -v nixnetes`; if no binary found, SKIP A5 with note (not FAIL).
Expected: the CLI exits non-fast with an error mentioning busy/active
(errLifecycleBusy) within a few seconds — it must NOT hang past the 20s
timeout and must NOT corrupt state (state.json still valid JSON after).
Save output to `$EVID/a5-flock.txt`.

### A6 — kubeconfig/state hardening
- `kubeconfig.json` and `state.json` and `.lock` perms are 0600 or stricter
  (check `stat -c %a`; group/other bits must be 0).
- kubeconfig contains NO `exec:` plugin block and NO `exec-plugin` (grep).
- kubeconfig `clusters[].server` URL is 127.0.0.1/localhost only.
- kubeconfig `users[].client-certificate-data` present (cert-only auth).
All = PASS. Save to `$EVID/a6-kubeconfig.txt` (REDACT: never print key or
cert material — only grep results and perm bits).

### A7 — teardown purity (OPTIONAL, only if TEARDOWN=1)
If and only if env `TEARDOWN=1`: record listeners before (A1 table), run
`nixnetes stop --state-dir "$STATE"` (or the binary's actual stop verb —
check `--help`), then assert: no current-user listener on APIPORT/DEMOPORT
anymore, and `$STATE` retains state files (state on failure/stop per threat
model: "retain state on failure"). Default OFF — never tear down unless
asked. Save to `$EVID/a7-teardown.txt`.

## Hard rules
- Bash, `set -u` (NOT `set -e` — vectors must survive failures), POSIX-ish
  tools available on Ubuntu: bash5, jq, ss, curl, awk, sed, timeout, stat.
- Every `K` call wrapped in `timeout`.
- No host mutation of any kind. No sudo. If a check needs perms it lacks,
  record SKIP-with-reason, not FAIL.
- Cleanup trap: delete adv-egress, adv-pid pods and any created resources on
  EXIT.
- Print final SUMMARY block like roast-server.sh does:
  `==== SUMMARY host=$(hostname) ====` then `A1 ... : PASS/FAIL` lines, then
  `ADVERSARIAL-DONE $(hostname)`.
- Keep the script under ~350 lines. No comments except non-obvious why.

Deliverable: write the file to stress/adversarial.sh in the current repo.
Run `bash -n stress/adversarial.sh` to syntax-check before finishing.