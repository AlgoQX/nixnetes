#!/usr/bin/env bash
# Hard release gate: build + roast + adversarial + backup drill must ALL pass
# on every host, or the release is blocked. Run this ON each release host
# (workstation, server) against its running cluster; aggregate the results.
#   Usage: STATE=<state-root> DEMOPORT=<host demo port> [PGSCALE=.. PG_CLIENTS=..] bash release-gate.sh
# Exit 0 only when every phase PASSes (SKIP is allowed only where noted).
set -u
[ -f "$HOME/.nix-profile/etc/profile.d/nix.sh" ] && . "$HOME/.nix-profile/etc/profile.d/nix.sh" 2>/dev/null || true
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=${REPO:-$HOME/nixnetes-lab/nixnetes}
STATE=${STATE:?STATE required}
DEMOPORT=${DEMOPORT:?DEMOPORT required}
PGSCALE=${PGSCALE:-10}
PG_CLIENTS=${PG_CLIENTS:-16}
BOMB_C=${BOMB_C:-40}
BOMB_D=${BOMB_D:-20s}
EVID=${EVID:-$HOME/nixnetes-lab/evidence/release-gate-$(date +%Y%m%d)}
mkdir -p "$EVID"
HOST=$(hostname -s)
log() { printf '[%(%H:%M:%S)T] %s\n' -1 "$*" | tee -a "$EVID/gate-$HOST.log"; }
FAILS=0; SKIP=0
res() { # res <phase> <PASS|FAIL|SKIP> <detail>
  log "$1: $2 ${3:+($3)}"
  [ "$2" = FAIL ] && FAILS=$((FAILS+1)); [ "$2" = SKIP ] && SKIP=$((SKIP+1)); return 0
}

STATEJSON=$(ls "$STATE"/*/state.json 2>/dev/null | head -1)
KCFG=$(ls "$STATE"/*/kubeconfig.json 2>/dev/null | head -1)
KCLIENT=$([ -n "$STATEJSON" ] && jq -r '.client // empty' "$STATEJSON" 2>/dev/null)
KCLIENT=${KCLIENT:-$(command -v kubectl)}

# G0 preflight: cluster reachable, scripts present
if [ -z "$STATEJSON" ] || ! timeout 60 "$KCLIENT" --kubeconfig "$KCFG" get nodes >/dev/null 2>&1; then
  res G0-preflight FAIL "no reachable cluster under $STATE"; log "==== GATE $HOST: BLOCKED ===="; exit 1
fi
for s in roast-server.sh adversarial.sh backup-drill.sh; do
  [ -f "$HERE/$s" ] || { res G0-preflight FAIL "missing $HERE/$s"; }
done
[ "$FAILS" = 0 ] && res G0-preflight PASS "cluster up, scripts present"

# G1 build both pinned profiles
if command -v nix >/dev/null 2>&1 && [ -d "$REPO" ]; then
  if (cd "$REPO" && nix build --no-link .#v1-35 .#v1-36 >>"$EVID/gate-$HOST.log" 2>&1); then
    res G1-build PASS "v1-35 + v1-36"
  else res G1-build FAIL "nix build failed (see log)"; fi
else res G1-build SKIP "no nix/repo on this host (CI covers build)"; fi

# G2 unit tests (only when a go toolchain is present; CI runs them otherwise)
if command -v go >/dev/null 2>&1 && [ -f "$REPO/go.mod" ]; then
  # writer-lock tests require an ext-family temp dir; /tmp may be tmpfs
  mkdir -p "$HOME/gate-tmp"
  if (cd "$REPO" && TMPDIR="$HOME/gate-tmp" go test ./... >>"$EVID/gate-$HOST.log" 2>&1); then
    res G2-tests PASS "go test ./..."
  else res G2-tests FAIL "go test failed (see log)"; fi
else res G2-tests SKIP "no go toolchain (CI covers tests)"; fi

# G3 roast (7-phase stress)
log "G3 roast starting…"
ROAST_OUT=$(STATE="$STATE" DEMOPORT="$DEMOPORT" PGSCALE="$PGSCALE" PG_CLIENTS="$PG_CLIENTS" \
  BOMB_C="$BOMB_C" BOMB_D="$BOMB_D" EVID="$EVID" REPO="$REPO" \
  bash "$HERE/roast-server.sh" 2>&1 || true)
if echo "$ROAST_OUT" | grep -q "ROAST-DONE" && ! echo "$ROAST_OUT" | sed -n '/==== SUMMARY/,/ROAST-DONE/p' | grep -q "FAIL"; then
  res G3-roast PASS
else res G3-roast FAIL "see $EVID/roast-$HOST.log"; fi

# G4 adversarial vectors (exit 0 only when all vectors pass)
log "G4 adversarial starting…"
if STATE="$STATE" EVID="$EVID/adversarial" bash "$HERE/adversarial.sh" >"$EVID/g4-$HOST.out" 2>&1 \
   && grep -q "ADVERSARIAL-DONE" "$EVID/g4-$HOST.out"; then
  res G4-adversarial PASS
else res G4-adversarial FAIL "see $EVID/g4-$HOST.out"; fi

# G5 backup/restore drill (exits nonzero on any failure)
log "G5 backup drill starting…"
if STATE="$STATE" EVID="$EVID/backup-drill" bash "$HERE/backup-drill.sh" >"$EVID/g5-$HOST.out" 2>&1; then
  res G5-backup PASS
else res G5-backup FAIL "see $EVID/g5-$HOST.out"; fi

log "==== SUMMARY gate host=$HOST ===="
log "phases: G0-G5, FAILS=$FAILS SKIPs=$SKIP"
log "evidence: $EVID"
if [ "$FAILS" = 0 ]; then
  echo "GATE-PASS $HOST"; exit 0
else
  echo "GATE-BLOCKED $HOST (fails=$FAILS)"; exit 1
fi