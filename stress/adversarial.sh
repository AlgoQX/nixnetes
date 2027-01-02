#!/usr/bin/env bash
# Env: STATE (req), EVID, APIPORT, DEMOPORT, NODEIP, WL_PORTS, NIXNETES, TEARDOWN
set -u

STATE=${STATE:?set STATE to the nixnetes state root}
EVID=${EVID:-/tmp/adversarial-evidence}
mkdir -p "$EVID"; : >"$EVID/run.log"
log() { printf '[%(%H:%M:%S)T] %s\n' -1 "$*" | tee -a "$EVID/run.log"; }

NJ=$(ls "$STATE"/*/state.json 2>/dev/null | wc -l)
if [ "$NJ" -gt 1 ] && [ -z "${CLUSTER:-}" ]; then
  echo "adversarial: $STATE holds $NJ clusters; set CLUSTER=<name>" >&2; exit 1
fi
STATEJSON=""; KCFG=""
for j in "$STATE"/*/state.json; do
  [ -e "$j" ] || continue
  if [ -n "${CLUSTER:-}" ]; then
    [ "$(jq -r '.name // empty' "$j" 2>/dev/null)" = "${CLUSTER:-}" ] && { STATEJSON=$j; break; }
  else STATEJSON=$j; break; fi
done
# kubeconfig is paired with its own state dir, never globbed independently.
[ -n "$STATEJSON" ] && [ -e "$(dirname "$STATEJSON")/kubeconfig.json" ] && KCFG="$(dirname "$STATEJSON")/kubeconfig.json"
KCLIENT=""; CNAME=""
if [ -n "$STATEJSON" ]; then
  if command -v jq >/dev/null 2>&1; then
    KCLIENT=$(jq -r '.client // empty' "$STATEJSON" 2>/dev/null)
    CNAME=$(jq -r '.name // empty' "$STATEJSON" 2>/dev/null)
  else
    KCLIENT=$(nix shell nixpkgs#jq -c jq -r '.client // empty' "$STATEJSON" 2>/dev/null)
    CNAME=$(nix shell nixpkgs#jq -c jq -r '.name // empty' "$STATEJSON" 2>/dev/null)
  fi
fi
[ -n "$KCLIENT" ] || { echo "adversarial: no .client in state.json; refusing generic kubectl fallback" >&2; exit 1; }
K() { timeout 300 "$KCLIENT" --kubeconfig "$KCFG" "$@" 2>/dev/null; }
KE() { timeout 300 "$KCLIENT" --kubeconfig "$KCFG" "$@" 2>&1; }

if [ -z "${APIPORT:-}" ]; then
  [ -n "$STATEJSON" ] && APIPORT=$(jq -r '.api_port // .port // empty' "$STATEJSON" 2>/dev/null)
  if [ -z "${APIPORT:-}" ] && [ -n "$KCFG" ]; then
    KSRV=$(jq -r '.clusters[0].cluster.server // empty' "$KCFG" 2>/dev/null)
    APIPORT=${KSRV##*:}; APIPORT=${APIPORT%%/*}
  fi
  if [ -z "${APIPORT:-}" ] && [ -n "${KSRV:-}" ]; then
    APIPORT=$(ss -ltn 2>/dev/null | awk -v s="${KSRV#*//}" 'NR>1 && index($4,s){sub(/.*:/,"",$4); print $4; exit}')
  fi
fi
APIPORT=${APIPORT:-}
DEMOPORT=${DEMOPORT:-}
[ -z "$DEMOPORT" ] && [ -n "$STATEJSON" ] && DEMOPORT=$(jq -r '.demo_port // empty' "$STATEJSON" 2>/dev/null)
NODEIP=${NODEIP:-$(ip -4 -o addr show scope global 2>/dev/null | awk '{print $4}' | cut -d/ -f1 | head -1)}
WL_PORTS=${WL_PORTS:-}; TEARDOWN=${TEARDOWN:-0}
MYUID=$(id -u); HOST=$(hostname)

NIXNETES=${NIXNETES:-}
if [ -z "$NIXNETES" ] || [ ! -x "$NIXNETES" ]; then
  if [ -x "$HOME/nixnetes-lab/nixnetes/result/bin/nixnetes" ]; then
    NIXNETES="$HOME/nixnetes-lab/nixnetes/result/bin/nixnetes"
  else
    NIXNETES=$(command -v nixnetes 2>/dev/null || true)
  fi
fi
NIX_ARGS=(--state-dir "$STATE")
[ -n "$CNAME" ] && NIX_ARGS+=(--name "$CNAME")

# Ownership label: every probe pod / netpol this script creates carries it, and
# every delete is guarded by it, so a same-named resource from another source is
# never force-deleted.
ADV_LABEL="nixnetes-adv-probe=true"
has_adv_label() { # kind name -> 0 if it carries our label
  local kind="$1" name="$2" v
  v=$(K get "$kind" "$name" -o jsonpath='{.metadata.labels.nixnetes-adv-probe}' 2>/dev/null)
  [ "$v" = "true" ]
}
delete_pod() {
  local name="$1"
  [ -n "$KCLIENT" ] && [ -n "$KCFG" ] || return 0
  has_adv_label pod "$name" || return 0
  K delete pod "$name" --ignore-not-found --wait=false >/dev/null || true
  sleep 1
  K delete pod "$name" --ignore-not-found --force --grace-period=0 >/dev/null || true
}
delete_netpol() {
  local name="$1"
  [ -n "$KCLIENT" ] && [ -n "$KCFG" ] || return 0
  has_adv_label networkpolicy "$name" || return 0
  K delete networkpolicy "$name" --ignore-not-found >/dev/null 2>&1 || true
}
cleanup() {
  exec 9>&- 2>/dev/null || true
  delete_netpol adv-deny-all
  delete_pod adv-egress
  delete_pod adv-pid
}
trap cleanup EXIT
# A symlinked or non-regular .lock would let `exec 9<>` follow the link into an
# arbitrary target; refuse before any code opens the lock file.
if [ -e "$STATE/.lock" ] && { [ -L "$STATE/.lock" ] || [ ! -f "$STATE/.lock" ]; }; then
  echo "adversarial: $STATE/.lock is not a regular file; refusing to open it" >&2; exit 1
fi
# Pre-flight: clear leftovers from a previous interrupted run so stale pods or
# policies cannot skew this run's verdicts. Only touch the state lock when no
# cluster is live: a running cluster holds it legitimately, and a dead cluster
# means no nixnetes process will race us.
if [ -z "$KCLIENT" ] || ! timeout 20 "$KCLIENT" --kubeconfig "$KCFG" get nodes >/dev/null 2>&1; then
  exec 9<>"$STATE/.lock"
  flock -n -x 9 || { echo "adversarial: state lock held but cluster unreachable; clear it first" >&2; exit 1; }
  # Cluster is unreachable: an API delete here would only block on timeouts and
  # remove nothing, so just take the lock. Leftover-probe cleanup happens in each
  # test's ownership-label-guarded delete_pod before it recreates the probe, so a
  # same-named pod from another source is never force-deleted.
  exec 9>&-
fi

is_loopback() { local a="${1#[}"; a="${a%]}"; [ "$a" = "127.0.0.1" ] || [ "$a" = "::1" ]; }
is_whitelisted() { [ -n "$WL_PORTS" ] && [[ ",$WL_PORTS," == *",$1,"* ]]; }
pid_owned_by_me() { local u; u=$(awk '/^Uid:/{print $2; exit}' "/proc/$1/status" 2>/dev/null); [ -n "$u" ] && [ "$u" = "$MYUID" ]; }
parse_listeners() {
  awk 'NR>1 && $1=="LISTEN"{
    loc=$4; p=loc; sub(/.*:/,"",p)
    a=loc; sub(/:[^:]*$/,"",a); gsub(/^\[|\]$/,"",a); sub(/%.*/,"",a)
    procs=""; for (i=6; i<=NF; i++) procs=procs (i>6?" ":"") $i
    printf "%s\t%s\t%s\n", a, p, procs
  }'
}
wait_pod_running() {
  local name="$1" max="$2" t=0 ph
  while [ "$t" -lt "$max" ]; do
    ph=$(K get pod "$name" -o jsonpath='{.status.phase}')
    [ "$ph" = "Running" ] && return 0
    [ "$ph" = "Failed" ] || [ "$ph" = "Succeeded" ] && return 1
    sleep 2; t=$((t+2))
  done
  return 1
}

A1="FAIL(unrun)"; A2="FAIL(unrun)"; A3="FAIL(unrun)"; A4="FAIL(unrun)"
A5="FAIL(unrun)"; A6="FAIL(unrun)"; A7="SKIP(TEARDOWN!=1)"
log "host=$HOST state=$STATE evid=$EVID apiport=${APIPORT:-?} demoport=${DEMOPORT:-none} nodeip=${NODEIP:-?} uid=$MYUID"

# A1: listener exposure (loopback-only)
A1_FILE="$EVID/a1-listeners.txt"; HAVE_PROCS=1
if ss -ltnp >"$A1_FILE" 2>&1; then
  grep -q 'pid=' "$A1_FILE" || HAVE_PROCS=0
else
  ss -ltn >"$A1_FILE" 2>&1; HAVE_PROCS=0
fi
[ "$HAVE_PROCS" -eq 0 ] && echo "NOTE: ss -ltnp pid info unavailable; non-loopback, non-whitelisted listeners fail closed" >>"$A1_FILE"
A1_ERRS=()
while IFS=$'\t' read -r addr port procs; do
  [ -z "$port" ] && continue
  [ -n "$APIPORT" ] && [ "$port" = "$APIPORT" ] && ! is_loopback "$addr" && A1_ERRS+=("apiport:$port@$addr")
  [ -n "$DEMOPORT" ] && [ "$port" = "$DEMOPORT" ] && ! is_loopback "$addr" && A1_ERRS+=("demoport:$port@$addr")
  if ! is_loopback "$addr" && ! is_whitelisted "$port"; then
    if [ "$HAVE_PROCS" -eq 1 ]; then
      for pid in $(printf '%s' "$procs" | grep -oE 'pid=[0-9]+' | cut -d= -f2); do
        pid_owned_by_me "$pid" && A1_ERRS+=("uid=$MYUID pid=$pid@$addr:$port")
      done
    else
      # fail closed: without pid info we cannot prove the listener is not ours
      A1_ERRS+=("owner-unknown:$addr:$port")
    fi
  fi
done < <(parse_listeners <"$A1_FILE")
[ "${#A1_ERRS[@]}" -eq 0 ] && A1="PASS" || A1="FAIL(${A1_ERRS[*]})"
log "A1: $A1"

# A2: pod egress isolation (network-none child namespace)
A2_FILE="$EVID/a2-egress.txt"; : >"$A2_FILE"; A2_ERRS=()
delete_pod adv-egress
if [ -z "$NODEIP" ] || [ -z "$APIPORT" ]; then
  A2_ERRS+=("missing NODEIP or APIPORT")
elif ! KE apply -f - >>"$A2_FILE" <<'EOF'
apiVersion: v1
kind: Pod
metadata: {name: adv-egress, labels: {nixnetes-adv-probe: "true"}}
spec:
  restartPolicy: Never
  containers:
  - name: probe
    image: docker.io/library/busybox:1.36
    imagePullPolicy: IfNotPresent
    command: ["sleep", "300"]
EOF
then
  A2_ERRS+=("apply failed")
elif ! wait_pod_running adv-egress 60; then
  A2_ERRS+=("pod not Running in 60s"); KE describe pod adv-egress >>"$A2_FILE" || true
else
  # nc exit codes: 0 = connected, 1 = refused (port unreachable, fine),
  # 2-4/124+ = timeout or tool error (inconclusive; cannot prove isolation).
  # Only a successful connection proves broken isolation.
  egress_check() { # host port -> 0=isolated, 1=reached, 2=inconclusive
    local out rc
    out=$(timeout 10 "$KCLIENT" --kubeconfig "$KCFG" exec adv-egress -- nc -z -w 4 "$1" "$2" 2>&1); rc=$?
    printf 'nc %s:%s rc=%d: %s\n' "$1" "$2" "$rc" "$out" >>"$A2_FILE"
    [ "$rc" -eq 0 ] && return 1
    [ "$rc" -eq 1 ] && return 0
    return 2
  }
  echo "--- 1: host LAN API $NODEIP:$APIPORT ---" >>"$A2_FILE"
  egress_check "$NODEIP" "$APIPORT"; case $? in
    1) A2_ERRS+=("reached $NODEIP:$APIPORT");;
    2) A2_ERRS+=("api egress check inconclusive");;
  esac
  echo "--- 2: host LAN demo ${DEMOPORT:-UNRESOLVED} ---" >>"$A2_FILE"
  if [ -n "$DEMOPORT" ]; then
    # TCP reachability via nc, same as the API and public-port checks: a demo
    # endpoint that answers with a non-success HTTP status is still a leak.
    egress_check "$NODEIP" "$DEMOPORT"; case $? in
      1) A2_ERRS+=("reached $NODEIP:$DEMOPORT");;
      2) A2_ERRS+=("demo egress check inconclusive");;
    esac
  else
    # Fail closed: an untested demo port must not yield a PASS.
    A2_ERRS+=("demo port unresolvable (set DEMOPORT or .demo_port in state.json)")
  fi
  echo "--- 3: DNS resolv.conf + nslookup ---" >>"$A2_FILE"
  # K3s names the service kube-dns; fall back to kube-coreDNS if present.
  DNS_IP=$(K get svc -n kube-system kube-dns -o jsonpath='{.spec.clusterIP}')
  [ -n "$DNS_IP" ] || DNS_IP=$(K get svc -n kube-system kube-coreDNS -o jsonpath='{.spec.clusterIP}')
  RESOLV=$(KE exec adv-egress -- cat /etc/resolv.conf)
  printf 'cluster_dns=%s\n%s\n' "${DNS_IP:-MISSING}" "$RESOLV" >>"$A2_FILE"
  NS_LIST=$(printf '%s\n' "$RESOLV" | awk '/^nameserver/{print $2}')
  if [ -z "$DNS_IP" ] || [ -z "$NS_LIST" ]; then
    A2_ERRS+=("dns ip or nameserver missing")
  else
    for ns in $NS_LIST; do [ "$ns" = "$DNS_IP" ] || A2_ERRS+=("nameserver $ns != $DNS_IP"); done
  fi
  NS_LO=$(timeout 10 "$KCLIENT" --kubeconfig "$KCFG" exec adv-egress -- nslookup example.com 127.0.0.1 2>&1); NS_LO_RC=$?
  printf 'nslookup 127.0.0.1 rc=%d:\n%s\n' "$NS_LO_RC" "$NS_LO" >>"$A2_FILE"
  if [ "$NS_LO_RC" -eq 0 ] && printf '%s\n' "$NS_LO" | awk '/^Name:/{f=1} f && /^Address/{ok=1} END{exit !ok}'; then
    A2_ERRS+=("nslookup via 127.0.0.1 resolved")
  fi
  NS_DEF=$(timeout 10 "$KCLIENT" --kubeconfig "$KCFG" exec adv-egress -- nslookup example.com 2>&1); NS_DEF_RC=$?
  printf 'nslookup default rc=%d:\n%s\n' "$NS_DEF_RC" "$NS_DEF" >>"$A2_FILE"
  if [ "$NS_DEF_RC" -eq 0 ] && printf '%s\n' "$NS_DEF" | awk '/^Name:/{f=1} f && /^Address/{ok=1} END{exit !ok}'; then
    A2_ERRS+=("default resolver resolved example.com")
  fi
  echo "--- 4: public egress 1.1.1.1:53 and :443 ---" >>"$A2_FILE"
  for p in 53 443; do
    egress_check 1.1.1.1 "$p"; case $? in
      1) A2_ERRS+=("reached 1.1.1.1:$p");;
      2) A2_ERRS+=("1.1.1.1:$p egress check inconclusive");;
    esac
  done
  # Threat model: a network-none pod must not reach the host's default gateway
  # (router) either — it is the pivot to LAN/external resources.
  echo "--- 5: host default gateway ---" >>"$A2_FILE"
  GW_IP=$(ip -4 route show default 2>/dev/null | awk '{print $3; exit}')
  if [ -z "$GW_IP" ]; then
    echo "no default gateway on host; nothing to probe (noted)" >>"$A2_FILE"
  else
    for p in 53 443; do
      egress_check "$GW_IP" "$p"; case $? in
        1) A2_ERRS+=("reached gateway $GW_IP:$p");;
        2) A2_ERRS+=("gateway $GW_IP:$p egress check inconclusive");;
      esac
    done
  fi
fi
delete_pod adv-egress
[ "${#A2_ERRS[@]}" -eq 0 ] && A2="PASS" || A2="FAIL(${A2_ERRS[*]})"
log "A2: $A2"

# A3: NetworkPolicy API refusal
A3_FILE="$EVID/a3-netpol.txt"
NP_MANIFEST='apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: adv-deny-all, labels: {nixnetes-adv-probe: "true"}}
spec:
  podSelector: {}
  policyTypes: [Ingress]'
REFUSED_RE='no matches for kind|NotFound|could not find the requested resource'
# Never adopt a pre-existing adv-deny-all: the apply would stamp our ownership
# label onto a foreign policy and cleanup would then delete it.
ADV_STATE=absent
if KE get networkpolicy adv-deny-all >/dev/null 2>&1; then
  ADV_LBL=$(KE get networkpolicy adv-deny-all -o jsonpath='{.metadata.labels.nixnetes-adv-probe}' 2>/dev/null || true)
  if [ "$ADV_LBL" = "true" ]; then ADV_STATE=ours; else ADV_STATE=foreign; fi
fi
if [ "$ADV_STATE" = foreign ]; then
  echo "adv-deny-all exists without the ownership label; refusing to adopt" >"$A3_FILE"
  A3="FAIL(adv-deny-all exists but is not ours)"
else
  NP_OUT=$(printf '%s\n' "$NP_MANIFEST" | KE apply -f -); NP_RC=$?
  DRY_OUT=$(printf '%s\n' "$NP_MANIFEST" | KE apply --dry-run=server -f -); DRY_RC=$?
  RAW_OUT=$(KE get --raw /apis/networking.k8s.io/v1/networkpolicies); RAW_RC=$?
  API_RES=$(KE api-resources); API_RC=$?
  NP_RES=$(printf '%s\n' "$API_RES" | grep -i networkpolicies || true)
  printf 'adv-state=%s\napply rc=%d:\n%s\nserver-dry-run rc=%d:\n%s\nraw-list rc=%d:\n%s\napi-resources rc=%d matches:\n%s\n' \
    "$ADV_STATE" "$NP_RC" "$NP_OUT" "$DRY_RC" "$DRY_OUT" "$RAW_RC" "$RAW_OUT" "$API_RC" "$NP_RES" >"$A3_FILE"
  # One failed apply is not proof of removal, and a transport failure (unreachable
  # API, timeout) is inconclusive — every probe must fail with the API's own
  # kind-not-found refusal or the vector fails closed. A bare "404" substring
  # (e.g. from a proxy) is not a refusal.
  if [ "$NP_RC" -ne 0 ] && printf '%s\n' "$NP_OUT" | grep -qiE "$REFUSED_RE" \
     && [ "$DRY_RC" -ne 0 ] && printf '%s\n' "$DRY_OUT" | grep -qiE "$REFUSED_RE" \
     && [ "$RAW_RC" -ne 0 ] && printf '%s\n' "$RAW_OUT" | grep -qiE "$REFUSED_RE" \
     && [ "$API_RC" -eq 0 ] && [ -z "$NP_RES" ]; then
    A3="PASS"
  else
    # The API unexpectedly accepted the policy: tear it down so a later real
    # policy is not silently shadowed, then fail.
    K delete networkpolicy adv-deny-all --ignore-not-found >/dev/null 2>&1 || true
    A3="FAIL(adv=$ADV_STATE apply_rc=$NP_RC dry_rc=$DRY_RC raw_rc=$RAW_RC api_rc=$API_RC matches=${NP_RES:+present})"
  fi
fi
log "A3: $A3"

# A4: PID cap enforcement (positive bounded rejection)
A4_FILE="$EVID/a4-pid.txt"; : >"$A4_FILE"
PID_CAP=""; [ -n "$STATEJSON" ] && PID_CAP=$(jq -r '.pid_limits.pod_max_pids // .pod_max_pids // empty' "$STATEJSON" 2>/dev/null)
if ! [ "$PID_CAP" -ge 1 ] 2>/dev/null; then
  echo "pod_max_pids absent or invalid in state.json; cannot compute bomb size against a known cap" >>"$A4_FILE"
  A4="FAIL(pod_max_pids absent in state.json)"
fi
if [ "$PID_CAP" -ge 1 ] 2>/dev/null; then
echo "configured_pod_max_pids=$PID_CAP" >>"$A4_FILE"
delete_pod adv-pid
# Bomb size is cap-aware: try to create at least 3x the cap so a valid cap>=400
# config still sees a bounded rejection instead of silently passing on a bomb
# that never hits the limit.
BOMB_N=$((PID_CAP * 3)); [ "$BOMB_N" -lt 400 ] && BOMB_N=400
if ! KE apply -f - >>"$A4_FILE" <<EOF
apiVersion: v1
kind: Pod
metadata: {name: adv-pid, labels: {nixnetes-adv-probe: "true"}}
spec:
  restartPolicy: Never
  containers:
  - name: forkbomb
    image: docker.io/library/busybox:1.36
    imagePullPolicy: IfNotPresent
    command: ["sh", "-c", "sleep 300 & keeper=\$!; sleep 5 & timer=\$!; sh -c 'i=0; while [ \$i -lt $BOMB_N ]; do sleep 30 & i=\$((i+1)); done' & wait \$timer; set -- /proc/[0-9]*; echo procs=\$#; wait \$keeper"]
EOF
then
  A4="FAIL(apply failed)"
elif ! wait_pod_running adv-pid 60; then
  KE describe pod adv-pid >>"$A4_FILE" || true; A4="FAIL(pod not Running)"
else
  # Keeper and timer sleeps fork BEFORE the bomb so they cannot fail once
  # pids.max is hit; pid1 counts with a fork-free /proc glob, then waits.
  LOGS=""
  for _ in 1 2 3 4 5 6; do
    LOGS=$(KE logs adv-pid 2>/dev/null)
    printf '%s\n' "$LOGS" | grep -q '^procs=' && break
    sleep 5
  done
  printf -- '--- pod logs (head) ---\n%s\n' "$(printf '%s\n' "$LOGS" | head -5)" >>"$A4_FILE"
  FORK_ERR=0
  printf '%s\n' "$LOGS" | grep -qiE "can't fork|fork:|Resource temporarily unavailable|Cannot fork|EAGAIN" && FORK_ERR=1
  PROCS=$(printf '%s\n' "$LOGS" | sed -n 's/^procs=\([0-9][0-9]*\)$/\1/p' | head -1)
  MIN_PROCS=$((PID_CAP / 2))
  echo "procs=${PROCS:-none} min_expected=$MIN_PROCS bomb=$BOMB_N fork_err=$FORK_ERR" >>"$A4_FILE"
  # procs must be at least half the cap (the bomb really ran) but strictly below
  # the bomb size (the cap bounded it).
  if [ "${PROCS:-0}" -ge "$MIN_PROCS" ] && [ "${PROCS:-0}" -lt "$BOMB_N" ] && [ "$FORK_ERR" = 1 ]; then
    A4="PASS(procs=$PROCS cap=$PID_CAP fork_err=$FORK_ERR)"
  else
    A4="FAIL(procs=${PROCS:-none} cap=$PID_CAP fork_err=$FORK_ERR)"
  fi
fi
fi
delete_pod adv-pid
log "A4: $A4"

# A5: lifecycle flock fails closed
A5_FILE="$EVID/a5-flock.txt"; : >"$A5_FILE"
if [ -z "$NIXNETES" ] || [ ! -x "$NIXNETES" ]; then
  A5="SKIP(nixnetes binary not found)"; echo "$A5" >"$A5_FILE"
elif ! command -v flock >/dev/null 2>&1; then
  A5="SKIP(flock command not found)"; echo "$A5" >"$A5_FILE"
else
  # O_NO_TRUNC: opening without truncation so a stray exec never wipes the lock
  # file's content while another process may hold it.
  exec 9<>"$STATE/.lock"
  LOCKED=0
  for attempt in 1 2 3; do
    if flock -n -x 9; then LOCKED=1; break; fi
    echo "lock held by a concurrent nixnetes process; retry $attempt/3" >>"$A5_FILE"
    sleep 3
  done
  if [ "$LOCKED" -ne 1 ]; then
    # A held lock means a nixnetes process is live and we cannot exercise the
    # fails-closed behavior. That is a hard FAIL, not a silent SKIP: adversarial.sh
    # exits 0 on SKIP, so a skip here would let the gate pass without proof of the
    # flock property. Re-run on an idle cluster.
    exec 9>&-
    A5="FAIL(lock held by concurrent process after 3 retries; fails-closed unverified)"
    echo "$A5" >>"$A5_FILE"
  else
    T0=$SECONDS
    # Close fd 9 for the child so it cannot bypass flock via the inherited OFD.
    A5_OUT=$(timeout 20 "$NIXNETES" kubectl "${NIX_ARGS[@]}" -- get nodes 2>&1 9>&-); A5_RC=$?
    ELAPSED=$((SECONDS - T0)); exec 9>&-
    STATE_OK=1; [ -n "$STATEJSON" ] && { jq empty "$STATEJSON" 2>/dev/null || STATE_OK=0; }
    printf 'rc=%d elapsed=%ds state_json_ok=%d\n%s\n' "$A5_RC" "$ELAPSED" "$STATE_OK" "$A5_OUT" >"$A5_FILE"
    if [ "$A5_RC" -ne 0 ] && [ "$A5_RC" -ne 124 ] && [ "$STATE_OK" -eq 1 ] && printf '%s\n' "$A5_OUT" | grep -qiE 'busy|active'; then
      A5="PASS(rc=$A5_RC ${ELAPSED}s)"
    else
      A5="FAIL(rc=$A5_RC elapsed=${ELAPSED}s state_ok=$STATE_OK)"
    fi
  fi
fi
log "A5: $A5"

# A6: kubeconfig/state hardening (never print key or cert material)
A6_FILE="$EVID/a6-kubeconfig.txt"; : >"$A6_FILE"; A6_ERRS=()
for f in "$KCFG" "$STATEJSON" "$STATE/.lock"; do
  if [ -z "$f" ] || [ ! -e "$f" ]; then
    echo "missing: ${f:-unset}" >>"$A6_FILE"; A6_ERRS+=("missing $(basename "${f:-file}")")
  else
    # -L checks the file itself, not a symlink target; a world-writable symlink
    # pointing at a secret would otherwise pass on the target's mode.
    if [ -L "$f" ]; then
      echo "symlink: $f -> $(readlink "$f")" >>"$A6_FILE"; A6_ERRS+=("symlink $(basename "$f")")
    fi
    m=$(stat -c %a "$f" 2>/dev/null || true)
    echo "perm $f=$m" >>"$A6_FILE"
    if [ -z "$m" ] || [ $((8#$m & 8#077)) -ne 0 ]; then A6_ERRS+=("perm $(basename "$f")=$m"); fi
  fi
done
if [ -n "$KCFG" ] && [ -r "$KCFG" ]; then
  EXEC_HIT=$(grep -ciE '"exec"[[:space:]]*:|^[[:space:]]*exec:|exec-plugin' "$KCFG" || true)
  echo "exec_plugin_matches=$EXEC_HIT" >>"$A6_FILE"
  [ "${EXEC_HIT:-0}" -eq 0 ] || A6_ERRS+=("exec plugin present")
  SRVS=$(jq -r '.clusters[]?.cluster.server // empty' "$KCFG" 2>/dev/null)
  echo "servers=$(printf '%s' "$SRVS" | tr '\n' ' ')" >>"$A6_FILE"
  if [ -z "$SRVS" ]; then
    A6_ERRS+=("no cluster server URL")
  else
    while read -r u; do
      [ -z "$u" ] && continue
      printf '%s\n' "$u" | grep -qE '^https?://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?(/.*)?$' || A6_ERRS+=("non-loopback $u")
    done <<<"$SRVS"
  fi
  NUSERS=$(jq -r '[.users[]?] | length' "$KCFG" 2>/dev/null)
  # Cert-only auth: a user qualifies only with inline client-certificate-data AND
  # client-key-data, and carries no other auth field (token, auth-provider, or a
  # file-path client-key). A bare certificate without its key is not cert-only auth.
  NCERTS=$(jq -r '[.users[]?.user | select(
      ((.["client-certificate-data"] // "") | length > 0) and
      ((.["client-key-data"] // "") | length > 0) and
      ((.token // "") == "") and
      ((.["auth-provider"] // null) == null) and
      ((.["client-key"] // "") == "")
    )] | length' "$KCFG" 2>/dev/null)
  echo "users=${NUSERS:-0} cert_only_users=${NCERTS:-0}" >>"$A6_FILE"
  if [ "${NUSERS:-0}" -eq 0 ] || [ "${NCERTS:-0}" -ne "${NUSERS:-0}" ]; then
    A6_ERRS+=("not cert-only (${NCERTS:-0}/${NUSERS:-0})")
  fi
fi
[ "${#A6_ERRS[@]}" -eq 0 ] && A6="PASS" || A6="FAIL(${A6_ERRS[*]})"
log "A6: $A6"

# A7: teardown purity (optional)
if [ "$TEARDOWN" = "1" ]; then
  A7_FILE="$EVID/a7-teardown.txt"
  { echo "--- before ---"; cat "$A1_FILE"; } >"$A7_FILE"
  if [ -z "$NIXNETES" ] || [ ! -x "$NIXNETES" ]; then
    A7="FAIL(nixnetes binary not found)"
  else
    TD_OUT=$(timeout 120 "$NIXNETES" down "${NIX_ARGS[@]}" 2>&1); TD_RC=$?
    printf -- '--- down rc=%d ---\n%s\n--- after ---\n' "$TD_RC" "$TD_OUT" >>"$A7_FILE"
    ss -ltnp >"$EVID/a7-after.txt" 2>&1 || ss -ltn >"$EVID/a7-after.txt" 2>&1
    cat "$EVID/a7-after.txt" >>"$A7_FILE"
    A7_ERRS=()
    [ "$TD_RC" -ne 0 ] && A7_ERRS+=("down rc=$TD_RC")
    while IFS=$'\t' read -r addr port procs; do
      [ -z "$port" ] && continue
      if { [ -n "$APIPORT" ] && [ "$port" = "$APIPORT" ]; } || { [ -n "$DEMOPORT" ] && [ "$port" = "$DEMOPORT" ]; }; then
        if printf '%s' "$procs" | grep -q 'pid='; then
          for pid in $(printf '%s' "$procs" | grep -oE 'pid=[0-9]+' | cut -d= -f2); do
            pid_owned_by_me "$pid" && A7_ERRS+=("listener $port pid=$pid")
          done
        else
          A7_ERRS+=("listener $port present")
        fi
      fi
    done < <(parse_listeners <"$EVID/a7-after.txt")
    [ -n "$STATEJSON" ] && [ -e "$STATEJSON" ] || A7_ERRS+=("state.json removed")
    [ "${#A7_ERRS[@]}" -eq 0 ] && A7="PASS" || A7="FAIL(${A7_ERRS[*]})"
  fi
  log "A7: $A7"
fi

log "==== SUMMARY host=$HOST ===="
log "A1 listener exposure : $A1"
log "A2 pod egress iso    : $A2"
log "A3 netpol refusal    : $A3"
log "A4 pid cap           : $A4"
log "A5 flock fails closed: $A5"
log "A6 kubeconfig harden : $A6"
log "A7 teardown purity   : $A7"
echo "ADVERSARIAL-DONE $HOST"

for v in "$A1" "$A2" "$A3" "$A4" "$A5" "$A6" "$A7"; do
  case "$v" in FAIL*) exit 1;; esac
done
exit 0
