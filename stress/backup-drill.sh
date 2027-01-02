#!/usr/bin/env bash
# Production-support drill: pg_dump backup -> restore into a fresh database ->
# checksum invariance vs the live table. Lock-free client (no nixnetes CLI).
set -u
STATE=${STATE:?set STATE to the nixnetes state root}
EVID=${EVID:-/tmp/backup-drill-evidence}
DB=${DB:-postgres}
NEWDDB=${NEWDDB:-restore_drill}
mkdir -p "$EVID"; RUNLOG="$EVID/run.log"
log() { printf '[%(%H:%M:%S)T] %s\n' -1 "$*" | tee -a "$RUNLOG"; }

STATEJSON=$(ls "$STATE"/*/state.json 2>/dev/null | head -1)
KCFG=$(ls "$STATE"/*/kubeconfig.json 2>/dev/null | head -1)
KCLIENT=$(jq -r '.client // empty' "$STATEJSON" 2>/dev/null)
KCLIENT=${KCLIENT:-$(command -v kubectl)}
K() { timeout 300 "$KCLIENT" --kubeconfig "$KCFG" "$@" 2>/dev/null; }
PG() { K exec pod/pg19 -- psql -U postgres "$@"; }

B=PASS; note=""
fail() { B=FAIL; note="$1"; log "B-FAIL: $1"; }

log "host=$(hostname) client=$KCLIENT"

# B0: prerequisites
K wait --for=condition=Ready pod/pg19 --timeout=120s >/dev/null 2>&1 || fail "pg19 not Ready"
[ "$B" = PASS ] || { log "==== SUMMARY host=$(hostname) ===="; log "backup drill: $B ($note)"; exit 1; }

# B1: baseline checksum of the live table (use existing crash_t if present)
HAS=$(PG -tAc "SELECT to_regclass('public.crash_t') IS NOT NULL" 2>/dev/null)
if [ "$HAS" != "t" ]; then
  PG -c "CREATE TABLE crash_t (id int primary key, payload text NOT NULL)" >/dev/null 2>&1
  PG -c "INSERT INTO crash_t SELECT g, md5(g::text) FROM generate_series(1,5000) g" >/dev/null 2>&1
fi
SUM="SELECT md5(string_agg(payload,'')) FROM (SELECT payload FROM crash_t ORDER BY id) s"
BASE=$(PG -tAc "$SUM" 2>/dev/null)
[ -n "$BASE" ] || fail "cannot compute baseline checksum"
log "B1 baseline md5=${BASE:0:12}…"

# B2: pg_dump (data + schema) to the evidence dir
DUMP="$EVID/backup-$(date +%Y%m%d-%H%M%S).sql"
if ! K exec pod/pg19 -- pg_dump -U postgres --no-owner --no-privileges "$DB" >"$DUMP" 2>"$EVID/b2-dump.err"; then
  fail "pg_dump failed: $(tail -1 "$EVID/b2-dump.err")"
fi
DSZ=$(stat -c %s "$DUMP" 2>/dev/null || wc -c <"$DUMP")
[ "${DSZ:-0}" -gt 1000 ] || fail "dump too small ($DSZ bytes)"
chmod 600 "$DUMP" 2>/dev/null
grep -q "crash_t" "$DUMP" || fail "dump lacks crash_t"
log "B2 dump ok: $DSZ bytes, $(du -h "$DUMP" | cut -f1)"

# B3: restore into a fresh database on the same server
PG -c "DROP DATABASE IF EXISTS $NEWDDB" >/dev/null 2>&1
PG -c "CREATE DATABASE $NEWDDB" >/dev/null 2>&1 || fail "cannot create $NEWDDB"
K exec -i pod/pg19 -- psql -U postgres -d "$NEWDDB" -v ON_ERROR_STOP=0 <"$DUMP" >"$EVID/b3-restore.log" 2>&1
grep -qiE "error|fatal" "$EVID/b3-restore.log" && { log "B3 restore warnings:"; grep -iE "error|fatal" "$EVID/b3-restore.log" | head -3 | tee -a "$RUNLOG"; }

# B4: checksum invariance in the restored database
RST=$(K exec pod/pg19 -- psql -U postgres -d "$NEWDDB" -tAc "$SUM" 2>/dev/null)
if [ "$RST" != "$BASE" ]; then fail "restored md5 ${RST:0:12}… != baseline ${BASE:0:12}…"; fi
log "B4 restored md5=${RST:0:12}… invariant=$([ "$RST" = "$BASE" ] && echo yes || echo NO)"

# B5: dump file perms are private
PERM=$(stat -c %a "$DUMP" 2>/dev/null)
case "$PERM" in 600|400) log "B5 dump perms $PERM ok";; *) fail "dump perms $PERM not private";; esac

# cleanup: drop the drill database, keep the dump as evidence
PG -c "DROP DATABASE IF EXISTS $NEWDDB" >/dev/null 2>&1
log "cleanup: $NEWDDB dropped; dump kept at $DUMP"

log "==== SUMMARY host=$(hostname) ===="
log "backup drill: $B${note:+ ($note)}"
log "evidence: $EVID"
[ "$B" = PASS ] && echo "BACKUP-DRILL-PASS $(hostname)" || echo "BACKUP-DRILL-FAIL $(hostname)"
exit $([ "$B" = PASS ] && echo 0 || echo 1)