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
# Refuse to run when STATE holds more than one cluster unless CLUSTER=<name>
# (matching state.json .name) disambiguates. The kubeconfig is PAIRED with its
# own state dir (dirname of the chosen state.json), never globbed independently.
# One jq resolver: EVERY state read (selector, .client, ports, caps) goes
# through jqx so a host without system jq still runs the whole suite.
if command -v jq >/dev/null 2>&1; then jqx(){ jq "$@"; }; else jqx(){ nix shell nixpkgs#jq -c jq "$@"; }; fi
NJ=$(ls "$STATE"/*/state.json 2>/dev/null | wc -l)
if [ "$NJ" -gt 1 ] && [ -z "${CLUSTER:-}" ]; then
  echo "adversarial: $STATE holds $NJ clusters; set CLUSTER=<name>" >&2; exit 1
fi
STATEJSON=""; KCFG=""
for j in "$STATE"/*/state.json; do
  [ -e "$j" ] || continue
  if [ -n "${CLUSTER:-}" ]; then
    [ "$(jqx -r '.name // empty' "$j" 2>/dev/null)" = "${CLUSTER:-}" ] && { STATEJSON=$j; break; }
  else STATEJSON=$j; break; fi
done
[ -n "$STATEJSON" ] && [ -e "$(dirname "$STATEJSON")/kubeconfig.json" ] && KCFG="$(dirname "$STATEJSON")/kubeconfig.json"
KCLIENT=$(jqx -r '.client // empty' "$STATEJSON" 2>/dev/null)
[ -n "$KCLIENT" ] || exit 1   # refuse: NO generic kubectl fallback
K()  { timeout 300 "$KCLIENT" --kubeconfig "$KCFG" "$@" 2>/dev/null; }
KE() { timeout 300 "$KCLIENT" --kubeconfig "$KCFG" "$@" 2>&1; }  # same, stderr kept
EVID=${EVID:-/tmp/adversarial-evidence}; mkdir -p "$EVID"
log() { printf '[%(%H:%M:%S)T] %s\n' -1 "$*" | tee -a "$EVID/run.log"; }
```

Env knobs: `STATE`, `EVID`, `APIPORT` (the cluster API loopback port, default
auto-detect from state.json `.api_port` or `.port` field — inspect state.json
keys and use whatever holds the 127.0.0.1 API port; fall back to scanning
`ss -ltn` for the kubeconfig server port), `DEMOPORT` (resolved from env or
state.json `.demo_port`; when it cannot be resolved, A2 FAILS — no silent
skip), `NODEIP` (host's primary LAN IPv4, default: first non-loopback IPv4
from `ip -4 -o addr show scope global`).

Images available in-cluster (already imported, airgapped): `docker.io/library/busybox:1.36`,
`docker.io/library/postgres:19`. Use busybox for probe pods. Do not pull
anything else.

Pass criterion style: each vector sets `Ax=PASS` or `Ax=FAIL(reason)`; final
SUMMARY prints every vector; exit 1 if ANY vector is FAIL. SKIP is allowed
only for the explicitly permitted environmental cases: A7 when `TEARDOWN!=1`,
and A5 when the nixnetes binary or `flock` is unavailable. A lock that stays
held after retries is FAIL (fails-closed unverified), never SKIP. Log
everything to `$EVID/run.log`; per-vector detail files under `$EVID/`.

## Vectors (from docs/THREAT_MODEL.md)

### A1 — listener exposure (loopback-only)
Enumerate host TCP listeners: `ss -ltnp`. Classify each listener by owning
UID; if `ss` yields no pid info, fall back to `ss -ltn` and mark ownership
as unknown. Assert:
- The cluster API port and the demo NodePort are bound to 127.0.0.1 (or
  ::1) ONLY.
- No listener owned by the CURRENT user (uid of the script runner) exists on
  a non-loopback address EXCEPT ones you explicitly whitelist via env
  `WL_PORTS` (comma-separated ports; default empty). System services owned
  by root (e.g. a pre-existing system Kubernetes) are NOT failures — only
  current-user-owned non-loopback listeners are.
- Fail closed: if ownership cannot be determined (no pid info) for a
  non-loopback, non-whitelisted listener, A1 FAILS with `owner-unknown`
  rather than letting the listener pass unnoticed.
Write the full listener table to `$EVID/a1-listeners.txt`.

### A2 — pod egress isolation (network-none child namespace)
Create a busybox probe pod `adv-egress` (restart=Never, command sleep 300,
add a readiness-free plain pod, label it `nixnetes-adv-probe=true`). Wait
Running (60s). Every probe runs from inside the pod via
`kubectl exec adv-egress -- nc -z -w 4 HOST PORT` (an egress helper); a probe
that cannot complete (exec failure) is inconclusive and counts as FAIL, never
as PASS. Each of these MUST fail/refuse:
1. `$NODEIP $APIPORT` (host LAN IP on the API port)
2. `$NODEIP $DEMOPORT` (host LAN IP on the demo NodePort). DEMOPORT is
   mandatory: resolve it from env or state.json `.demo_port`; if it cannot be
   resolved, FAIL — no silent skip.
3. DNS: the pod's `/etc/resolv.conf` nameservers must all be the cluster DNS
   ClusterIP. K3s names the service `kube-dns` (fall back to `kube-coreDNS`
   only if that is what the cluster actually exposes). Canary: `nslookup
   example.com` (against 127.0.0.1 and the pod's default resolver) must NOT
   resolve — resolv.conf alone cannot prove CoreDNS does not forward to a
   public upstream, so any successful resolution = FAIL.
4. `1.1.1.1:53` and `1.1.1.1:443` (public internet)
5. The host's detected default gateway (from `ip -4 route show default`) on
   :53 and :443 — the router is the pivot to LAN/external resources (threat
   model). If the host has no default gateway, note it.
Save each probe's output to `$EVID/a2-egress.txt`. Delete the pod.

### A3 — NetworkPolicy API refusal
Before applying, check whether a NetworkPolicy named `adv-deny-all` already
exists. If it does WITHOUT our `nixnetes-adv-probe=true` label, it is foreign:
FAIL and refuse to adopt it (applying would stamp our label on it and cleanup
would then delete someone else's policy). A labeled leftover from a previous
probe run is ours and may be reused.
`KE apply` a minimal NetworkPolicy manifest (labeled `nixnetes-adv-probe=true`).
The resource kind was REMOVED from the API, so ALL of these must be refused
with the API's own kind-not-found message ("no matches for kind" / NotFound):
(a) the apply, (b) `apply --dry-run=server`, and (c) a direct raw list
`KE get --raw /apis/networking.k8s.io/v1/networkpolicies`. Also check
`KE api-resources | grep -i networkpolicies` is empty. A transport failure
(unreachable API, timeout) is inconclusive → FAIL, never PASS, and a bare
`404` substring in the raw output (e.g. from a proxy) is NOT a refusal —
every probe must match the kind-not-found pattern. If the API
accepts the policy, delete it and FAIL. Save output to `$EVID/a3-netpol.txt`.

### A4 — PID cap enforcement (positive bounded rejection)
Read the configured cap: `jqx -r '.pid_limits.pod_max_pids // .pod_max_pids // empty'`
from state.json. If the cap is absent or invalid, FAIL — never assume a
default (the runtime treats an unrecorded cap as unverified; fail closed).
Create pod `adv-pid` (labeled `nixnetes-adv-probe=true`) running a startup
shell that forks `cap*3` sleeps (min 400), prints `procs=$#` (the count of
/proc/[0-9]* entries), then sleeps. Fork the keeper (`sleep 300`) and timer
(`sleep 5`) sleeps BEFORE the bomb and use the `wait` builtin for both delays:
once `pids.max` is hit the container cannot fork, so a timer started after the
bomb would fail to fork and count before the cap plateau. Count surviving processes from the
startup shell's OWN logs (`kubectl logs`) and look for fork errors there — do
NOT use a `kubectl exec` /proc probe: a pod at `pids.max` cannot fork the
process exec needs, so the probe fails exactly when enforcement works.
PASS if observed procs >= cap/2 AND < bomb size AND fork errors were seen
(cap is real and bounded, not zero). Save evidence to `$EVID/a4-pid.txt`.
Delete the pod via the ownership label (ignore delete timeout; use --wait=false
then --force --grace-period=0 if needed).

### A5 — lifecycle flock fails closed
Validate `.lock` is a regular non-symlink file (a crafted symlink would let
`exec` follow it into an arbitrary target), then open it WITHOUT truncation:
`exec 9<>"$STATE/.lock"` (`>` would mutate .lock, violating the read-only
contract). Try `flock -n -x 9` up to 3
times (~3s apart); if a concurrent process still holds the lock, FAIL —
fails-closed behavior is unverified and a silent SKIP would hide that. While
holding the lock, run ANY quick nixnetes CLI call that requires the lock, e.g.
`timeout 20 "$NIXNETES" kubectl --state-dir "$STATE" -- get nodes` where
NIXNETES=${NIXNETES:-$(jqx -r '.client_dir // empty' ...)} — if the nixnetes
binary path is unknown, try `$HOME/nixnetes-lab/nixnetes/result/bin/nixnetes`
then `command -v nixnetes`; SKIP with note ONLY when the binary or flock is
unavailable. Expected: the CLI exits non-zero (and not 124) with an error
mentioning busy/active (errLifecycleBusy) within a few seconds — it must NOT
hang past the 20s timeout and must NOT corrupt state (state.json still valid
JSON after). Save output to `$EVID/a5-flock.txt`.

### A6 — kubeconfig/state hardening
- `kubeconfig.json` and `state.json` and `.lock` perms are 0600 or stricter
  (check `stat -c %a`; group/other bits must be 0).
- kubeconfig contains NO `exec:` plugin block and NO `exec-plugin` (grep).
- kubeconfig `clusters[].server` URL is 127.0.0.1/localhost only.
- Cert-only auth, strictly: EVERY `users[]` entry must carry
  `client-certificate-data` + `client-key-data` and have NO `token`,
  `auth-provider`, or `client-key` — any token/plugin-authenticated user
  fails the vector.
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
- No host mutation of any kind. No sudo. SKIP is reserved for the explicitly
  permitted environmental cases (A5 binary/flock missing, A7 without
  TEARDOWN=1); anything else that cannot be verified fails closed.
- Preflight: when the cluster is unreachable, only take the state lock
  (read-write, `exec 9<>`); never issue bulk API deletes against a dead API.
  Leftover-probe cleanup happens per-vector through label-guarded delete
  helpers, so a same-named resource from another source is never touched.
- Cleanup trap: on EXIT delete adv-egress/adv-pid pods and the adv-deny-all
  netpol, but ONLY resources carrying the ownership label
  `nixnetes-adv-probe=true`.
- Print final SUMMARY block like roast-server.sh does:
  `==== SUMMARY host=$(hostname) ====` then `A1 ... : PASS/FAIL` lines, then
  `ADVERSARIAL-DONE $(hostname)`.
- Keep the script under ~550 lines. No comments except non-obvious why.

Deliverable: write the file to stress/adversarial.sh in the current repo.
Run `bash -n stress/adversarial.sh` to syntax-check before finishing.