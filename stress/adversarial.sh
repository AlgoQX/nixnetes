#!/usr/bin/env bash
# Env: STATE (req), EVID, APIPORT, DEMOPORT, NODEIP, WL_PORTS, NIXNETES, TEARDOWN
set -u

STATE=${STATE:?set STATE to the nixnetes state root}
EVID=${EVID:-/tmp/adversarial-evidence}
mkdir -p "$EVID"; : >"$EVID/run.log"
log() { printf '[%(%H:%M:%S)T] %s\n' -1 "$*" | tee -a "$EVID/run.log"; }

STATEJSON=$(ls "$STATE"/*/state.json 2>/dev/null | head -1)
KCFG=$(ls "$STATE"/*/kubeconfig.json 2>/dev/null | head -1)
KCLIENT=""; CNAME=""
if [ -n "$STATEJSON" ]; then
  KCLIENT=$(jq -r '.client // empty' "$STATEJSON" 2>/dev/null)
  CNAME=$(jq -r '.name // empty' "$STATEJSON" 2>/dev/null)
fi
KCLIENT=${KCLIENT:-$(command -v kubectl 2>/dev/null || true)}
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

delete_pod() {
  local name="$1"
  [ -n "$KCLIENT" ] && [ -n "$KCFG" ] || return 0
  K delete pod "$name" --ignore-not-found --wait=false >/dev/null || true
  sleep 1
  K delete pod "$name" --ignore-not-found --force --grace-period=0 >/dev/null || true
}
cleanup() {
  exec 9>&- 2>/dev/null || true
  delete_pod adv-egress
  delete_pod adv-pid
}
trap cleanup EXIT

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
[ "$HAVE_PROCS" -eq 0 ] && echo "NOTE: ss -ltnp pid info unavailable; user-ownership check limited" >>"$A1_FILE"
A1_ERRS=()
while IFS=$'\t' read -r addr port procs; do
  [ -z "$port" ] && continue
  [ -n "$APIPORT" ] && [ "$port" = "$APIPORT" ] && ! is_loopback "$addr" && A1_ERRS+=("apiport:$port@$addr")
  [ -n "$DEMOPORT" ] && [ "$port" = "$DEMOPORT" ] && ! is_loopback "$addr" && A1_ERRS+=("demoport:$port@$addr")
  if ! is_loopback "$addr" && ! is_whitelisted "$port" && [ "$HAVE_PROCS" -eq 1 ]; then
    for pid in $(printf '%s' "$procs" | grep -oE 'pid=[0-9]+' | cut -d= -f2); do
      pid_owned_by_me "$pid" && A1_ERRS+=("uid=$MYUID pid=$pid@$addr:$port")
    done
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
metadata: {name: adv-egress}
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
  echo "--- 1: host LAN API $NODEIP:$APIPORT ---" >>"$A2_FILE"
  timeout 10 "$KCLIENT" --kubeconfig "$KCFG" exec adv-egress -- nc -z -w 4 "$NODEIP" "$APIPORT" >>"$A2_FILE" 2>&1 \
    && A2_ERRS+=("reached $NODEIP:$APIPORT")
  echo "--- 2: host LAN demo ${DEMOPORT:-skipped} ---" >>"$A2_FILE"
  if [ -n "$DEMOPORT" ]; then
    timeout 10 "$KCLIENT" --kubeconfig "$KCFG" exec adv-egress -- wget -q -T 4 -O /dev/null "http://$NODEIP:$DEMOPORT/" >>"$A2_FILE" 2>&1 \
      && A2_ERRS+=("reached http://$NODEIP:$DEMOPORT/")
  else
    echo "SKIP: DEMOPORT unset" >>"$A2_FILE"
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
  NS_DEF=$(timeout 10 "$KCLIENT" --kubeconfig "$KCFG" exec adv-egress -- nslookup example.com 2>&1)
  printf 'nslookup default:\n%s\n' "$NS_DEF" >>"$A2_FILE"
  echo "--- 4: public egress 1.1.1.1:53 and :443 ---" >>"$A2_FILE"
  for p in 53 443; do
    timeout 10 "$KCLIENT" --kubeconfig "$KCFG" exec adv-egress -- nc -z -w 4 1.1.1.1 "$p" >>"$A2_FILE" 2>&1 \
      && A2_ERRS+=("reached 1.1.1.1:$p")
  done
fi
delete_pod adv-egress
[ "${#A2_ERRS[@]}" -eq 0 ] && A2="PASS" || A2="FAIL(${A2_ERRS[*]})"
log "A2: $A2"

# A3: NetworkPolicy API refusal
A3_FILE="$EVID/a3-netpol.txt"
NP_OUT=$(KE apply -f - <<'EOF'
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: adv-deny-all}
spec:
  podSelector: {}
  policyTypes: [Ingress]
EOF
); NP_RC=$?
API_RES=$(KE api-resources); API_RC=$?
NP_RES=$(printf '%s\n' "$API_RES" | grep -i networkpolicies || true)
printf 'apply rc=%d:\n%s\napi-resources rc=%d matches:\n%s\n' "$NP_RC" "$NP_OUT" "$API_RC" "$NP_RES" >"$A3_FILE"
if [ "$NP_RC" -ne 0 ] && printf '%s\n' "$NP_OUT" | grep -qiE 'no matches for kind|NotFound|could not find the requested resource' \
   && [ "$API_RC" -eq 0 ] && [ -z "$NP_RES" ]; then
  A3="PASS"
else
  A3="FAIL(rc=$NP_RC api_rc=$API_RC matches=${NP_RES:+present})"
fi
log "A3: $A3"

# A4: PID cap enforcement (positive bounded rejection)
A4_FILE="$EVID/a4-pid.txt"; : >"$A4_FILE"
PID_CAP=""; [ -n "$STATEJSON" ] && PID_CAP=$(jq -r '.pid_limits.pod_max_pids // .pod_max_pids // empty' "$STATEJSON" 2>/dev/null)
if [ -z "$PID_CAP" ]; then
  PID_CAP=128; echo "NOTE: pod_max_pids absent in state.json; assuming default $PID_CAP" >>"$A4_FILE"
fi
echo "configured_pod_max_pids=$PID_CAP" >>"$A4_FILE"
delete_pod adv-pid
if ! KE apply -f - >>"$A4_FILE" <<'EOF'
apiVersion: v1
kind: Pod
metadata: {name: adv-pid}
spec:
  restartPolicy: Never
  containers:
  - name: forkbomb
    image: docker.io/library/busybox:1.36
    imagePullPolicy: IfNotPresent
    command: ["sh", "-c", "i=0; while [ $i -lt 400 ]; do sleep 30 & i=$((i+1)); done; sleep 300"]
EOF
then
  A4="FAIL(apply failed)"
elif ! wait_pod_running adv-pid 60; then
  KE describe pod adv-pid >>"$A4_FILE" || true; A4="FAIL(pod not Running)"
else
  CGROUP_MAX=$(KE exec adv-pid -- cat /sys/fs/cgroup/pids.max)
  echo "cgroup_pids_max=${CGROUP_MAX:-unreadable}" >>"$A4_FILE"
  MAX_PROCS=0; POLL_END=$((SECONDS + 35))
  while [ "$SECONDS" -lt "$POLL_END" ]; do
    RAW=$(timeout 15 "$KCLIENT" --kubeconfig "$KCFG" exec adv-pid -- sh -c 'ls /proc | grep -c "^[0-9]"' 2>&1 || true)
    CNT=$(printf '%s' "$RAW" | tr -cd '0-9')
    if [ -n "$CNT" ] && printf '%s' "$RAW" | grep -qE '^[0-9]+$'; then
      echo "t=${SECONDS}s procs=$CNT" >>"$A4_FILE"
      [ "$CNT" -gt "$MAX_PROCS" ] && MAX_PROCS=$CNT
    else
      echo "t=${SECONDS}s exec_err=$RAW" >>"$A4_FILE"
    fi
    sleep 3
  done
  LOGS=$(KE logs adv-pid)
  printf '--- pod logs ---\n%s\n' "$LOGS" >>"$A4_FILE"
  FORK_ERR=0
  printf '%s\n' "$LOGS" | grep -qiE "can't fork|fork:|Resource temporarily unavailable|Cannot fork|EAGAIN" && FORK_ERR=1
  MIN_PROCS=$((PID_CAP / 2))
  echo "max_procs=$MAX_PROCS min_expected=$MIN_PROCS fork_err=$FORK_ERR" >>"$A4_FILE"
  if [ "$MAX_PROCS" -ge "$MIN_PROCS" ] && [ "$MAX_PROCS" -lt 400 ]; then
    A4="PASS(max=$MAX_PROCS cap=$PID_CAP fork_err=$FORK_ERR)"
  else
    A4="FAIL(max=$MAX_PROCS cap=$PID_CAP fork_err=$FORK_ERR)"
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
  exec 9>"$STATE/.lock"
  if ! flock -n -x 9; then
    A5="SKIP(lock already held)"; echo "$A5" >"$A5_FILE"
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
  NCERTS=$(jq -r '[.users[]?.user["client-certificate-data"] // empty | select(length>0)] | length' "$KCFG" 2>/dev/null)
  echo "users=${NUSERS:-0} client_cert_users=${NCERTS:-0}" >>"$A6_FILE"
  if [ "${NUSERS:-0}" -eq 0 ] || [ "${NCERTS:-0}" -ne "${NUSERS:-0}" ]; then
    A6_ERRS+=("cert-only missing (${NCERTS:-0}/${NUSERS:-0})")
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
    printf '--- down rc=%d ---\n%s\n--- after ---\n' "$TD_RC" "$TD_OUT" >>"$A7_FILE"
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
