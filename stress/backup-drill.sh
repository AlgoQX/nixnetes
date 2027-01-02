#!/usr/bin/env bash
# Production-support drill: pg_dump backup -> restore into a fresh database ->
# checksum invariance vs the live table. Lock-free client (no nixnetes CLI).
# Env: STATE (req) EVID DB NEWDDB CLUSTER
set -u
STATE=${STATE:?set STATE to the nixnetes state root}
EVID=${EVID:-/tmp/backup-drill-evidence}
DB=${DB:-postgres}
NEWDDB=${NEWDDB:-restore_drill}
# The drill DB name must look like a drill name; a typo must not drop a real DB.
case "$NEWDDB" in
  *[!A-Za-z0-9_]*) echo "backup-drill: NEWDDB must be [A-Za-z0-9_]; got '$NEWDDB'" >&2; exit 1;;
  *drill*|*Drill*|*backup*) ;;
  *) echo "backup-drill: NEWDDB '$NEWDDB' does not look like a drill name (want *drill*); refusing to drop it" >&2; exit 1;;
esac
mkdir -p "$EVID"; RUNLOG="$EVID/run.log"
(umask 077; : >>"$RUNLOG")
log() { printf '[%(%H:%M:%S)T] %s\n' -1 "$*" | tee -a "$RUNLOG"; }
# One jq resolver: every state read must work on hosts without system jq.
if command -v jq >/dev/null 2>&1; then jqx(){ jq "$@"; }; else jqx(){ nix shell nixpkgs#jq -c jq "$@"; }; fi

NJ=$(ls "$STATE"/*/state.json 2>/dev/null | wc -l)
if [ "$NJ" -gt 1 ] && [ -z "${CLUSTER:-}" ]; then
  echo "backup-drill: $STATE holds $NJ clusters; set CLUSTER=<name>" >&2; exit 1
fi
STATEJSON=""
for j in "$STATE"/*/state.json; do
  [ -e "$j" ] || continue
  if [ -n "${CLUSTER:-}" ]; then
    [ "$(jqx -r '.name // empty' "$j" 2>/dev/null)" = "${CLUSTER:-}" ] && { STATEJSON=$j; break; }
  else STATEJSON=$j; break; fi
done
[ -n "$STATEJSON" ] || { echo "backup-drill: no state.json under $STATE" >&2; exit 1; }
CLDIR=$(dirname "$STATEJSON")
KCFG="$CLDIR/kubeconfig.json"
KCLIENT=$(jqx -r '.client // empty' "$STATEJSON" 2>/dev/null)
[ -n "$KCLIENT" ] || { echo "backup-drill: state.json has no .client; refusing generic kubectl fallback" >&2; exit 1; }
K() { timeout 300 "$KCLIENT" --kubeconfig "$KCFG" "$@"; }
# -d "$DB" so every psql call targets the configured database, not the default.
PG() { K exec pod/pg19 -- psql -U postgres -d "$DB" "$@"; }

B=PASS; note=""
fail() { B=FAIL; note="${note:+$note; }$1"; log "B-FAIL: $1"; }

log "host=$(hostname) client=$KCLIENT db=$DB newddb=$NEWDDB"

# B0: prerequisites
K wait --for=condition=Ready pod/pg19 --timeout=120s >/dev/null 2>&1 || fail "pg19 not Ready"
[ "$B" = PASS ] || { log "==== SUMMARY host=$(hostname) ===="; log "backup drill: $B ($note)"; exit 1; }

# Refuse to run if the drill DB name collides with an existing database —
# we cannot prove an existing one is ours, so never drop it blindly.
EXIST=$(PG -tAc "SELECT 1 FROM pg_database WHERE datname='$NEWDDB'" 2>/dev/null)
if [ "$EXIST" = "1" ]; then
  fail "$NEWDDB already exists; drop it manually if stale, or set NEWDDB"
  log "==== SUMMARY host=$(hostname) ===="; log "backup drill: $B ($note)"; exit 1
fi

# B1: baseline checksum of the live table (use existing crash_t if present).
# Same id:payload formula as roast-server.sh so drill and roast agree.
# If this branch creates crash_t, cleanup must drop it again — a drill run against
# a database that had no crash_t must not leave 5,000 test rows behind.
CREATED_TABLE=0
HAS=$(PG -tAc "SELECT to_regclass('public.crash_t') IS NOT NULL" 2>/dev/null)
if [ "$HAS" != "t" ]; then
  # Set the flag only once CREATE actually succeeded: a concurrent drill can
  # own the table, and cleanup must never drop one this run did not create.
  if PG -v ON_ERROR_STOP=1 -c "CREATE TABLE crash_t (id int primary key, payload text NOT NULL)" >/dev/null 2>&1; then
    CREATED_TABLE=1
    PG -v ON_ERROR_STOP=1 -c "INSERT INTO crash_t SELECT g, md5(g::text) FROM generate_series(1,5000) g" >/dev/null 2>&1 || fail "crash_t insert failed"
  else
    fail "cannot create crash_t"
  fi
fi
SUM="SELECT md5(string_agg(id::text||':'||payload,'')) FROM (SELECT id, payload FROM crash_t ORDER BY id) s"
BASE=$(PG -tAc "$SUM" 2>/dev/null)
[ -n "$BASE" ] || fail "cannot compute baseline checksum"
log "B1 baseline md5=${BASE:0:12}…"

# B2: pg_dump (data + schema) to the evidence dir. Create 0600 up front so the
# dump is never world-readable, even for a moment.
DUMP="$EVID/backup-$(date +%Y%m%d-%H%M%S).sql"
: >"$DUMP" && chmod 600 "$DUMP"
if ! K exec pod/pg19 -- pg_dump -U postgres --no-owner --no-privileges "$DB" >"$DUMP" 2>"$EVID/b2-dump.err"; then
  fail "pg_dump failed: $(tail -1 "$EVID/b2-dump.err")"
fi
DSZ=$(stat -c %s "$DUMP" 2>/dev/null || wc -c <"$DUMP")
[ "${DSZ:-0}" -gt 1000 ] || fail "dump too small ($DSZ bytes)"
grep -q "crash_t" "$DUMP" || fail "dump lacks crash_t"
log "B2 dump ok: $DSZ bytes, $(du -h "$DUMP" | cut -f1)"

# B3: restore into a fresh database on the same server. ON_ERROR_STOP=1: the
# first restore error must fail the drill, not scroll by.
PG -v ON_ERROR_STOP=1 -c "CREATE DATABASE $NEWDDB" >/dev/null 2>&1 || {
  fail "cannot create $NEWDDB; aborting before restore"
  log "==== SUMMARY host=$(hostname) ===="; log "backup drill: $B ($note)"; exit 1
}
if ! K exec -i pod/pg19 -- psql -U postgres -d "$NEWDDB" -v ON_ERROR_STOP=1 <"$DUMP" >"$EVID/b3-restore.log" 2>&1; then
  fail "restore errored: $(grep -iE 'error|fatal' "$EVID/b3-restore.log" | head -1)"
  log "B3 restore log tail:"; tail -3 "$EVID/b3-restore.log" | tee -a "$RUNLOG"
else
  grep -qiE "error|fatal" "$EVID/b3-restore.log" && { log "B3 restore warnings:"; grep -iE "error|fatal" "$EVID/b3-restore.log" | head -3 | tee -a "$RUNLOG"; }
fi

# B4: checksum invariance in the restored database
RST=$(K exec pod/pg19 -- psql -U postgres -d "$NEWDDB" -tAc "$SUM" 2>/dev/null)
if [ "$RST" != "$BASE" ]; then fail "restored md5 ${RST:0:12}… != baseline ${BASE:0:12}…"; fi
log "B4 restored md5=${RST:0:12}… invariant=$([ "$RST" = "$BASE" ] && echo yes || echo NO)"

# B5: dump file perms are private
PERM=$(stat -c %a "$DUMP" 2>/dev/null)
case "$PERM" in 600|400) log "B5 dump perms $PERM ok";; *) fail "dump perms $PERM not private";; esac

# cleanup: drop the drill database and any table this run created, keep the dump
if PG -v ON_ERROR_STOP=1 -c "DROP DATABASE $NEWDDB" >/dev/null 2>&1; then
  log "cleanup: $NEWDDB dropped"
else
  fail "cleanup: could not drop $NEWDDB (left behind)"
fi
if [ "$CREATED_TABLE" = 1 ]; then
  if PG -v ON_ERROR_STOP=1 -c "DROP TABLE IF EXISTS crash_t" >/dev/null 2>&1; then
    log "cleanup: drill-created crash_t dropped"
  else
    fail "cleanup: could not drop drill-created crash_t (left behind)"
  fi
fi
log "dump kept at $DUMP"

log "==== SUMMARY host=$(hostname) ===="
log "backup drill: $B${note:+ ($note)}"
log "evidence: $EVID"
[ "$B" = PASS ] && echo "BACKUP-DRILL-PASS $(hostname)" || echo "BACKUP-DRILL-FAIL $(hostname)"
exit $([ "$B" = PASS ] && echo 0 || echo 1)