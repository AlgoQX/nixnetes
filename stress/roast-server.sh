#!/usr/bin/env bash
# Roast a running nixnetes cluster: HTTP load, horizontal-scaling curve, heavy
# pgbench on PG19, PG19 REPACK probe, SIGKILL crash-recovery, mixed load.
# Runs against an already-up cluster. Config via env:
#   STATE (req) DEMOPORT (req) PGSCALE PG_CLIENTS BOMB_C BOMB_D EVID REPO
#   CLUSTER (optional) cluster name under STATE; required when STATE holds >1.
set -uo pipefail
# nix-managed tools (bombardier, jq) are not on PATH in a non-interactive shell.
[ -f "$HOME/.nix-profile/etc/profile.d/nix.sh" ] && . "$HOME/.nix-profile/etc/profile.d/nix.sh" 2>/dev/null || true
REPO=${REPO:-$HOME/nixnetes-lab/nixnetes}
STATE=${STATE:?STATE required}
DEMOPORT=${DEMOPORT:?DEMOPORT required}
PGSCALE=${PGSCALE:-10}
PG_CLIENTS=${PG_CLIENTS:-16}
BOMB_C=${BOMB_C:-40}
BOMB_D=${BOMB_D:-20s}
EVID=${EVID:-$HOME/nixnetes-lab/evidence/stress-2027-01-02}
mkdir -p "$EVID"
BIN="$REPO/result/bin/nixnetes"
HOST=$(hostname -s)
SUMMARY="$EVID/roast-summary-$HOST-$(date +%Y%m%d-%H%M%S).txt"
RUNLOG="$EVID/roast-$HOST.log"
: >"$SUMMARY"; : >"$RUNLOG"
log() { local m="[$(date +%H:%M:%S)] $*"; echo "$m" | tee -a "$SUMMARY" | tee -a "$RUNLOG" >&2; }
# The nixnetes CLI takes an exclusive lifecycle flock for EVERY command (incl.
# kubectl), so a backgrounded `kubectl port-forward` deadlocks all later calls.
# Bypass it: drive the API directly with the cluster's pinned standalone kubectl +
# the private kubeconfig. No lock, so a port-forward coexists with other calls.
NJ=$(ls "$STATE"/*/state.json 2>/dev/null | wc -l)
if [ "$NJ" -gt 1 ] && [ -z "${CLUSTER:-}" ]; then
  echo "roast: $STATE holds $NJ clusters; set CLUSTER=<name>" >&2; exit 1
fi
STATEJSON=""
for j in "$STATE"/*/state.json; do
  [ -e "$j" ] || continue
  if [ -n "${CLUSTER:-}" ]; then
    [ "$(jq -r '.name // empty' "$j" 2>/dev/null)" = "${CLUSTER:-}" ] && { STATEJSON=$j; break; }
  else STATEJSON=$j; break; fi
done
[ -n "$STATEJSON" ] || { echo "roast: no state.json under $STATE" >&2; exit 1; }
CLDIR=$(dirname "$STATEJSON")
KCFG="$CLDIR/kubeconfig.json"
KCLIENT=$(jq -r '.client // empty' "$STATEJSON" 2>/dev/null)
[ -n "$KCLIENT" ] || { echo "roast: state.json has no .client; refusing generic kubectl fallback" >&2; exit 1; }
K() { timeout 300 "$KCLIENT" --kubeconfig "$KCFG" "$@" 2>/dev/null; }
k() { K "$@"; }
bb() { nix shell nixpkgs#bombardier -c bombardier "$@"; }
token() {
  local f="$1"
  if command -v jq >/dev/null 2>&1; then jq -r .token "$f"
  elif command -v python3 >/dev/null 2>&1; then python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["token"])' "$f"
  else nix shell nixpkgs#jq -c jq -r .token "$f"; fi
}
TOKEN=$([ -n "$STATEJSON" ] && token "$STATEJSON")
[ -n "$TOKEN" ] || { echo "roast: empty cluster token in state.json; refusing to run" >&2; exit 1; }
log "host=$HOST state=$STATE demo=$DEMOPORT client=$KCLIENT kubeconfig=${KCFG:+set} token=${TOKEN:0:8}… pgscale=$PGSCALE clients=$PG_CLIENTS"
PF=""
pf_stop() { [ -n "$PF" ] && kill "$PF" 2>/dev/null; PF=""; }
cleanup_workload() {
  pf_stop
  k delete deployment scale-http --ignore-not-found >/dev/null 2>&1
  k delete service scale-http --ignore-not-found >/dev/null 2>&1
  k delete configmap httpd-index --ignore-not-found >/dev/null 2>&1
  for i in $(seq 1 12); do k delete pod "churn-$i" --ignore-not-found --wait=false >/dev/null 2>&1; done
  for i in $(seq 1 30); do
    n=$(k get pods --no-headers 2>/dev/null | grep -cE '^(churn|scale-http)' || true)
    [ "${n:-0}" -eq 0 ] && break; sleep 2
  done
}
trap cleanup_workload EXIT
# ---------- Phase 1: PG19 pod + baseline ----------
log "PHASE 1: PG19 pod + PVC"
k apply -f - <<'EOF' >/dev/null 2>&1
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: pgdata}
spec:
  accessModes: [ReadWriteOnce]
  storageClassName: nixnetes-static
  resources: {requests: {storage: 1Gi}}
  volumeName: nixnetes-postgres
---
apiVersion: v1
kind: Pod
metadata: {name: pg19, labels: {app: pg19}}
spec:
  restartPolicy: Always
  containers:
  - name: pg
    # Single-writer fencing: hold writer.lock via flock(2) for the container's
    # lifetime, then run the stock entrypoint. A second postmaster pointed at the
    # same PGDATA fails to acquire the lock and exits loudly instead of writing.
    # The nixnetes-pg-lock binary lives in the nixnetes-postgres:16 image, not in
    # the stock postgres:19 image, so we fence with flock here and pg-lock where
    # it is baked in.
    command: ["/bin/sh", "-c"]
    args:
      - |
        set -e
        LOCK=/var/lib/postgresql/data/writer.lock
        if [ -x /bin/nixnetes-pg-lock ]; then
          exec /bin/nixnetes-pg-lock "$LOCK" -- docker-entrypoint.sh
        fi
        exec 9>"$LOCK"
        flock -n 9 || { echo "nixnetes: writer.lock already held; refusing second writer" >&2; exit 1; }
        exec docker-entrypoint.sh
    image: docker.io/library/postgres:19
    imagePullPolicy: IfNotPresent
    env:
    - {name: POSTGRES_PASSWORD, value: roast-not-secret}
    - {name: PGDATA, value: /var/lib/postgresql/data/pgdata}
    volumeMounts: [{name: data, mountPath: /var/lib/postgresql/data}]
  volumes: [{name: data, persistentVolumeClaim: {claimName: pgdata}}]
EOF
if k wait --for=condition=Ready pod/pg19 --timeout=240s >/dev/null 2>&1; then
  for i in $(seq 1 60); do k exec pod/pg19 -- pg_isready -U postgres >/dev/null 2>&1 && break; sleep 2; done
  VER=$(k exec pod/pg19 -- psql -U postgres -tAc 'select version()' 2>&1)
  case "$VER" in PostgreSQL\ 19.*) log "P1 PG19 pod Ready, version ok"; P1=PASS;;
    *) log "P1 PG19 pod Ready but version unexpected: ${VER:0:40}"; P1=FAIL;; esac
else
  log "P1 PG19 pod NOT Ready"; k describe pod pg19 2>/dev/null | tail -8 | tee -a "$RUNLOG"; P1=FAIL
fi
# crash-recovery baseline table (checksummed rows)
k exec pod/pg19 -- psql -U postgres -d postgres -v ON_ERROR_STOP=1 -c "DROP TABLE IF EXISTS crash_t; CREATE TABLE crash_t (id int PRIMARY KEY, payload text NOT NULL);" >/dev/null 2>&1
k exec pod/pg19 -- psql -U postgres -d postgres -v ON_ERROR_STOP=1 -c "INSERT INTO crash_t SELECT g, md5(g::text) FROM generate_series(1,5000) g;" >/dev/null 2>&1
BASE_MD5=$(k exec pod/pg19 -- psql -U postgres -tAc "SELECT md5(string_agg(id::text||':'||payload,'')) FROM (SELECT id, payload FROM crash_t ORDER BY id) s;" 2>/dev/null)
[ -n "$BASE_MD5" ] || { log "P1 baseline checksum empty; aborting"; P1=FAIL; }
log "P1 baseline crash_t md5=${BASE_MD5:0:12}…"
# ---------- Phase 2: HTTP baseline on demo port ----------
log "PHASE 2: HTTP baseline (bombardier -> demo :$DEMOPORT)"
curl -si --max-time 5 "http://127.0.0.1:$DEMOPORT/" 2>&1 | head -1 | tee -a "$RUNLOG"
BBOUT=$(bb -c "$BOMB_C" -d "$BOMB_D" "http://127.0.0.1:$DEMOPORT/" 2>&1)
echo "$BBOUT" >>"$RUNLOG"
HTTP_TPS=$(echo "$BBOUT" | grep -iE 'Reqs/sec|Requests/sec' | head -1 | awk '{for(i=1;i<=NF;i++) if ($i ~ /^[0-9]+([.][0-9]+)?$/) {print $i; exit}}')
HTTP_FAIL=$(echo "$BBOUT" | grep -iE 'Failed|errors' | head -1)
# Bombardier's summary has no total-error line; error counts live in the HTTP
# codes block. Require 2xx traffic and zero 4xx/5xx/other.
HTTP_2XX=$(echo "$BBOUT" | grep -oE '2xx - [0-9]+' | grep -oE '[0-9]+' | head -1 || true)
HTTP_BAD=$(echo "$BBOUT" | grep -oE '(4xx|5xx|others) - [0-9]+' | grep -oE '[0-9]+$' | paste -sd+ - | bc || true)
HTTP_ERRS=${HTTP_BAD:-}
log "P2 HTTP tps=${HTTP_TPS:-?} ${HTTP_FAIL:+($HTTP_FAIL)}"
if [ -n "$HTTP_TPS" ] && [ "${HTTP_ERRS:-0}" -eq 0 ]; then P2=PASS; else P2=FAIL; fi
# ---------- Phase 3: horizontal scaling 1->2->4->5 ----------
log "PHASE 3: scaling deployment 1->2->4->5 (busybox httpd + Service)"
k apply -f - <<'EOF' >/dev/null 2>&1
apiVersion: v1
kind: ConfigMap
metadata: {name: httpd-index}
data:
  index.html: |
    <!doctype html><html><body>ok</body></html>
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: scale-http}
spec:
  replicas: 1
  selector: {matchLabels: {app: scale-http}}
  template:
    metadata: {labels: {app: scale-http}}
    spec:
      containers:
      - name: httpd
        image: docker.io/library/busybox:1.36
        args: ["httpd","-f","-p","8080","-h","/www"]
        ports: [{containerPort: 8080}]
        volumeMounts: [{name: idx, mountPath: /www}]
      volumes: [{name: idx, configMap: {name: httpd-index}}]
---
apiVersion: v1
kind: Service
metadata: {name: scale-http}
spec:
  selector: {app: scale-http}
  ports: [{port: 8080, targetPort: 8080}]
EOF
PFPORT=${PFPORT:-18099}
wait_port() { for i in $(seq 1 20); do (exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null && { exec 3>&-; return 0; }; sleep 1; done; return 1; }
# Load the scaled Service through a single long-lived port-forward to svc/scale-http.
# The standalone kubectl client holds no lifecycle lock, so the forward coexists
# with the scale/rollout/endpoint calls below. The forward targets the Service, so
# kube-proxy re-resolves endpoints on every new connection as replicas change —
# bombardier's fresh connections fan out across all N replicas.
# port-forward resolves its pod immediately and dies if that pod is not yet
# Running, so wait for the first replica to be Ready before opening the forward.
if ! k rollout status deployment/scale-http --timeout=120s >/dev/null 2>&1; then
  log "P3 initial rollout failed (see apply log)"; P3=FAIL
elif (exec 3<>"/dev/tcp/127.0.0.1/$PFPORT") 2>/dev/null; then
  exec 3>&- 2>/dev/null || true
  log "P3 port $PFPORT already in use by another service; set PFPORT"; P3=FAIL
else
  "$KCLIENT" --kubeconfig "$KCFG" port-forward svc/scale-http "$PFPORT:8080" >"$EVID/p3-portforward.log" 2>&1 &
  PF=$!
  if ! wait_port "$PFPORT"; then
    log "P3 port-forward to :$PFPORT never came up; see $EVID/p3-portforward.log"
    pf_stop
    P3=FAIL
  else
    SCALE_CURVE=""; SCALED_OK=0
    for N in 1 2 4 5; do
      if ! k scale deployment/scale-http --replicas="$N" >/dev/null 2>&1; then
        log "P3 N=$N scale command FAILED"; SCALE_CURVE="$SCALE_CURVE N=$N-SCALE-FAIL"; continue
      fi
      if k rollout status deployment/scale-http --timeout=150s >/dev/null 2>&1; then
        SCALED_OK=$((SCALED_OK+1))
        EP=$(k get endpoints scale-http -o jsonpath='{.subsets[*].addresses[*].ip}' 2>/dev/null | wc -w)
        [ "${EP:-0}" -eq "$N" ] || log "P3 N=$N endpoint count $EP != $N"
        sleep 2
        O=$(bb -c 30 -d 10s "http://127.0.0.1:$PFPORT/" 2>&1); echo "$O" >>"$RUNLOG"
        TPS=$(echo "$O" | grep -iE 'Reqs/sec|Requests/sec' | head -1 | awk '{for(i=1;i<=NF;i++) if ($i ~ /^[0-9]+([.][0-9]+)?$/) {print $i; exit}}')
        ERS=$(echo "$O" | grep -oiE '[0-9]+ errors?' | head -1 | grep -oE '^[0-9]+' || true)
        SCALE_CURVE="$SCALE_CURVE N=$N ready_ep=$EP tps=${TPS:-?}"
        log "P3 N=$N endpoints=$EP tps=${TPS:-?}"
        [ -n "$TPS" ] && [ "${ERS:-0}" -eq 0 ] || { log "P3 N=$N load FAILED tps=${TPS:-none} errors=${ERS:-?}"; SCALE_CURVE="$SCALE_CURVE LOAD-FAIL"; }
      else
        log "P3 N=$N rollout FAILED"; SCALE_CURVE="$SCALE_CURVE N=$N-ROLLOUT-FAIL"
      fi
    done
    log "P3 curve:$SCALE_CURVE"
    pf_stop
    P3=$([ "$SCALED_OK" -eq 4 ] && echo PASS || echo "FAIL($SCALED_OK/4)")
  fi
fi
# ---------- Phase 4: heavy pgbench on PG19 ----------
log "PHASE 4: pgbench heavy (scale=$PGSCALE, clients=$PG_CLIENTS)"
if k exec pod/pg19 -- pgbench -U postgres -d postgres -i -s "$PGSCALE" >/dev/null 2>&1; then
  PGOUT=$(k exec pod/pg19 -- pgbench -U postgres -d postgres -c "$PG_CLIENTS" -j 4 -T 30 2>&1)
  echo "$PGOUT" >>"$RUNLOG"
  PGTPS=$(echo "$PGOUT" | grep -iE '^tps' | head -1)
  PGFAIL=$(echo "$PGOUT" | grep -iE 'failed transactions' | head -1)
  PGFAILN=$(echo "$PGFAIL" | sed -nE 's/.*failed transactions: *([0-9]+).*/\1/p')
  log "P4 $PGTPS | $PGFAIL"
  if [ -n "$PGTPS" ] && [ "${PGFAILN:-0}" -eq 0 ]; then P4=PASS; else P4=FAIL; fi
else
  log "P4 pgbench init FAILED"; P4=FAIL
fi
# ---------- Phase 5: PG19 REPACK probe ----------
log "PHASE 5: PG19 REPACK probe (new in PG19)"
k exec pod/pg19 -- psql -U postgres -d postgres -c "CREATE TABLE IF NOT EXISTS repack_t (id bigint PRIMARY KEY, pad text NOT NULL);" >/dev/null 2>&1
k exec pod/pg19 -- psql -U postgres -d postgres -c "INSERT INTO repack_t SELECT g, repeat('x', 200) FROM generate_series(1,20000) g ON CONFLICT DO NOTHING;" >/dev/null 2>&1
k exec pod/pg19 -- psql -U postgres -d postgres -c "CREATE INDEX IF NOT EXISTS repack_t_idx ON repack_t (id);" >/dev/null 2>&1
SZ0=$(k exec pod/pg19 -- psql -U postgres -tAc "SELECT pg_size_pretty(pg_relation_size('repack_t'));" 2>/dev/null)
R1=$(k exec pod/pg19 -- psql -U postgres -d postgres -c "REPACK repack_t;" 2>&1)
SZ1=$(k exec pod/pg19 -- psql -U postgres -tAc "SELECT pg_size_pretty(pg_relation_size('repack_t'));" 2>/dev/null)
R2=$(k exec pod/pg19 -- psql -U postgres -d postgres -c "REPACK (CONCURRENTLY) repack_t USING INDEX repack_t_idx;" 2>&1)
CNT=$(k exec pod/pg19 -- psql -U postgres -tAc "SELECT count(*) FROM repack_t;" 2>/dev/null)
{ echo "--- REPACK (plain):"; echo "$R1"; echo "--- REPACK (CONCURRENTLY ... USING INDEX):"; echo "$R2"; echo "--- size $SZ0 -> $SZ1 rows=$CNT"; } >>"$RUNLOG"
if echo "$R1$R2" | grep -qiE 'ERROR|syntax error|does not exist|not supported'; then
  log "P5 REPACK not available/errored (see log); rows=$CNT size $SZ0->$SZ1"; P5=PROBE
elif [ "${CNT:-0}" -lt 20000 ]; then
  log "P5 REPACK ran but rows=$CNT (<20000); data lost"; P5=FAIL
else
  log "P5 REPACK ok: rows=$CNT size $SZ0->$SZ1"; P5=PASS
fi
# ---------- Phase 6: SIGKILL crash recovery ----------
log "PHASE 6: SIGKILL postmaster -> crash recovery + checksum invariance"
RESTARTS0=$(k get pod pg19 -o jsonpath='{.status.containerStatuses[0].restartCount}' 2>/dev/null)
# find our postmaster: postgres procs whose cgroup contains this cluster's token
MYPG=""
for p in $(pgrep -f postgres 2>/dev/null); do
  grep -q -- "$TOKEN" /proc/$p/cgroup 2>/dev/null && MYPG="$MYPG $p"
done
PGPOST=""
for p in $MYPG; do
  ppid=$(awk '/^PPid:/{print $2}' "/proc/$p/status" 2>/dev/null)
  case " $MYPG " in *" $ppid "*) ;; *) PGPOST=$p;; esac
done
if [ -z "$PGPOST" ]; then
  log "P6 postmaster not found in cgroup (token=${TOKEN:0:8}…); skipping kill"; P6=SKIP
else
  log "P6 killing postmaster host-pid=$PGPOST (restarts before=$RESTARTS0)"
  if ! kill -9 "$PGPOST" 2>/dev/null; then
    log "P6 kill -9 $PGPOST failed"; P6=FAIL
  else
  BACK=0
  for i in $(seq 1 60); do
    timeout 15 "$KCLIENT" --kubeconfig "$KCFG" exec pod/pg19 -- pg_isready -U postgres >/dev/null 2>&1 && { BACK=1; break; }
    sleep 3
  done
  RST=$(k get pod pg19 -o jsonpath='{.status.containerStatuses[0].restartCount}' 2>/dev/null)
  NEWMD5=$(k exec pod/pg19 -- psql -U postgres -tAc "SELECT md5(string_agg(id::text||':'||payload,'')) FROM (SELECT id, payload FROM crash_t ORDER BY id) s;" 2>/dev/null)
  k logs pod/pg19 --tail=40 2>&1 | grep -iE 'interrupted|redo|recover|ready to accept' | head -6 >>"$RUNLOG"
  if [ "$BACK" = "1" ] && [ -n "$NEWMD5" ] && [ "$NEWMD5" = "$BASE_MD5" ] && [ -n "$RESTARTS0" ] && [ -n "$RST" ] && [ "$RST" -gt "$RESTARTS0" ]; then
    log "P6 crash recovery PASS: DB back (restarts $RESTARTS0->$RST), checksum invariant ${NEWMD5:0:12}…"; P6=PASS
  elif [ "$BACK" = "1" ]; then
    log "P6 DB back but checksum/restart evidence bad old=${BASE_MD5:0:12} new=${NEWMD5:-none} restarts=${RESTARTS0:-?}->$RST"; P6=FAIL
  else
    log "P6 DB did not come back within 180s (restarts $RESTARTS0->$RST)"; P6=FAIL
  fi
  fi
fi
# ---------- Phase 7: mixed concurrent load ----------
log "PHASE 7: mixed load (HTTP + pgbench + API poll + pod churn) for 30s"
MIXDIR=$(mktemp -d)
bb -c 20 -d 30s "http://127.0.0.1:$DEMOPORT/" >"$MIXDIR/http.log" 2>&1 &
P_HTTP=$!
k exec pod/pg19 -- pgbench -U postgres -d postgres -c 8 -j 2 -T 30 >"$MIXDIR/pg.log" 2>&1 &
P_PG=$!
( for i in $(seq 1 15); do k get nodes --no-headers >/dev/null 2>&1 && echo "api-ok $i" >>"$MIXDIR/api.log"; sleep 2; done ) &
P_API=$!
( for i in $(seq 1 12); do k run "churn-$i" --image=docker.io/library/busybox:1.36 --restart=Never -- true >/dev/null 2>&1; sleep 2; done ) &
P_CHURN=$!
wait "$P_HTTP" "$P_PG" "$P_API" "$P_CHURN" 2>/dev/null
HTTPM=$(grep -iE 'Reqs/sec|Requests/sec' "$MIXDIR/http.log" | head -1 | awk '{for(i=1;i<=NF;i++) if ($i ~ /^[0-9]+([.][0-9]+)?$/) {print $i; exit}}')
PGTPS=$(grep -iE '^tps' "$MIXDIR/pg.log" | head -1 | awk '{for(i=1;i<=NF;i++) if ($i ~ /^[0-9]+([.][0-9]+)?$/) {print $i; exit}}')
PGFAILS=$(grep -iE 'number of failed transactions' "$MIXDIR/pg.log" | head -1)
PGFAILN=$(echo "$PGFAILS" | sed -nE 's/.*failed transactions: *([0-9]+).*/\1/p')
APIOK=$(grep -c api-ok "$MIXDIR/api.log" 2>/dev/null || true)
DBALIVE=$(k exec pod/pg19 -- psql -U postgres -tAc 'select 1' >/dev/null 2>&1 && echo alive || echo dead)
CHURNED=$(k get pods --no-headers 2>/dev/null | grep -c churn || true)
PGER=N; [ -n "$PGFAILN" ] && [ "$PGFAILN" -eq 0 ] && PGER=Y
log "P7 http_tps=${HTTPM:-?} pg_tps=${PGTPS:-?} [$PGFAILS] api_ok=${APIOK:-0}/15 db=$DBALIVE churn_leftover=$CHURNED"
if [ "${APIOK:-0}" -ge 13 ] && [ "$DBALIVE" = alive ] && [ -n "$HTTPM" ] && [ -n "$PGTPS" ] && [ "$PGER" = Y ]; then
  P7=PASS
else
  P7=FAIL
fi
rm -rf "$MIXDIR"
# ---------- cleanup workload resources (keep cluster) ----------
cleanup_workload
log "==== SUMMARY host=$HOST ===="
log "P1 PG19 pod        : $P1"
log "P2 HTTP baseline   : $P2 (tps=${HTTP_TPS:-?})"
log "P3 scaling 1->5    : $P3"
log "P4 pgbench heavy   : $P4 (scale=$PGSCALE clients=$PG_CLIENTS)"
log "P5 REPACK probe    : $P5"
log "P6 SIGKILL recovery: ${P6:-?}"
log "P7 mixed load      : $P7"
log "evidence: $EVID  summary: $SUMMARY"
case " $P1 $P2 $P3 $P4 ${P6:-?} $P7 " in *FAIL*) RC=1;; *) RC=0;; esac
echo ROAST-DONE "$HOST"
exit "$RC"
