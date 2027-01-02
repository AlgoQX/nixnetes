#!/usr/bin/env bash
# Hard release gate: build + roast + adversarial + backup drill must ALL pass
# on every host, or the release is blocked. Run this ON each release host
# (workstation, server) against its running cluster; aggregate the results.
#   Usage: STATE=<state-root> DEMOPORT=<host demo port> [PGSCALE=.. PG_CLIENTS=..] bash release-gate.sh
# Exit 0 only when every phase PASSes. A SKIP counts as a FAIL unless
# GATE_ALLOW_SKIP=1 — a gate that silently skipped build/test proves nothing.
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
EVID=${EVID:-$HOME/nixnetes-lab/evidence/release-gate-$(date +%Y%m%d)-$$}
mkdir -p "$EVID"
HOST=$(hostname -s)
log() { printf '[%(%H:%M:%S)T] %s\n' -1 "$*" | tee -a "$EVID/gate-$HOST.log"; }
FAILS=0; SKIP=0
res() { # res <phase> <PASS|FAIL|SKIP> <detail>
  log "$1: $2 ${3:+($3)}"
  # SKIP fails the gate unless explicitly allowed: an unrun phase is not proof.
  [ "$2" = FAIL ] && FAILS=$((FAILS+1))
  if [ "$2" = SKIP ]; then SKIP=$((SKIP+1)); [ "${GATE_ALLOW_SKIP:-0}" = 1 ] || FAILS=$((FAILS+1)); fi
  return 0
}

# One jq resolver: every state read must work on hosts without system jq.
if command -v jq >/dev/null 2>&1; then jqx(){ jq "$@"; }; else jqx(){ nix shell nixpkgs#jq -c jq "$@"; }; fi
NJ=$(ls "$STATE"/*/state.json 2>/dev/null | wc -l)
if [ "$NJ" -gt 1 ] && [ -z "${CLUSTER:-}" ]; then
  log "gate: $STATE holds $NJ clusters; set CLUSTER=<name>"; echo "GATE-BLOCKED $HOST (ambiguous cluster)"; exit 1
fi
STATEJSON=""
for j in "$STATE"/*/state.json; do
  [ -e "$j" ] || continue
  if [ -n "${CLUSTER:-}" ]; then
    [ "$(jqx -r '.name // empty' "$j" 2>/dev/null)" = "${CLUSTER:-}" ] && { STATEJSON=$j; break; }
  else STATEJSON=$j; break; fi
done
# kubeconfig paired with its own state dir; never globbed independently.
KCFG=""; [ -n "$STATEJSON" ] && [ -e "$(dirname "$STATEJSON")/kubeconfig.json" ] && KCFG="$(dirname "$STATEJSON")/kubeconfig.json"
KCLIENT=$([ -n "$STATEJSON" ] && jqx -r '.client // empty' "$STATEJSON" 2>/dev/null)
[ -n "$KCLIENT" ] && [ -n "$KCFG" ] || { log "gate: no .client/kubeconfig under $STATE"; echo "GATE-BLOCKED $HOST (no cluster credentials)"; exit 1; }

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
  # writer-lock tests require an ext-family temp dir (fs magic 0xef53); /tmp and
  # $HOME may be tmpfs, which would fail G2 for the environmental reason this gate
  # exists to avoid. Default under the canonical checkout, allow an explicit
  # override, and validate the filesystem type before using it as TMPDIR.
  GATE_TMPDIR=${GATE_TMPDIR:-$REPO/.gate-tmp}
  mkdir -p "$GATE_TMPDIR"
  FSTYPE=$(stat -f -c %T "$GATE_TMPDIR" 2>/dev/null || true)
  case "$FSTYPE" in
    [Ee][Xx][Tt]*) : ;;
    *) res G2-tests FAIL "GATE_TMPDIR fs '$FSTYPE' is not ext-family"; GATE_TMPDIR="" ;;
  esac
  if [ -n "$GATE_TMPDIR" ]; then
    if (cd "$REPO" && TMPDIR="$GATE_TMPDIR" go test ./... >>"$EVID/gate-$HOST.log" 2>&1); then
      res G2-tests PASS "go test ./..."
    else res G2-tests FAIL "go test failed (see log)"; fi
  fi
else res G2-tests SKIP "no go toolchain (CI covers tests)"; fi

# G3 roast (7-phase stress). roast-server.sh exits nonzero when any phase
# FAILs, so the exit code is the verdict; the summary grep is belt-and-braces.
log "G3 roast starting…"
ROAST_OUT=$(STATE="$STATE" DEMOPORT="$DEMOPORT" PGSCALE="$PGSCALE" PG_CLIENTS="$PG_CLIENTS" \
  BOMB_C="$BOMB_C" BOMB_D="$BOMB_D" EVID="$EVID" REPO="$REPO" \
  bash "$HERE/roast-server.sh" 2>&1); ROAST_RC=$?
# roast exits 0 even when a phase SKIPs, so require the SIGKILL-recovery phase
# (P6) to be explicitly PASS — a gate that never proved crash recovery is worthless.
ROAST_SUM=$(echo "$ROAST_OUT" | sed -n '/==== SUMMARY/,/ROAST-DONE/p')
if [ "$ROAST_RC" -eq 0 ] && echo "$ROAST_OUT" | grep -q "ROAST-DONE" \
   && ! echo "$ROAST_SUM" | grep -q "FAIL" \
   && echo "$ROAST_SUM" | grep -q "P6 SIGKILL recovery: PASS"; then
  res G3-roast PASS
else
  # Strip the [HH:MM:SS] log prefix before cutting at the " : " separator;
  # otherwise sed's first colon match lands inside the timestamp.
  RFAIL=$(echo "$ROAST_SUM" | grep -E ': *(FAIL|SKIP)' | sed -E 's/^\[[0-9:]+\] +//; s/ *:.*//' | paste -sd, -)
  res G3-roast FAIL "rc=$ROAST_RC (phases not PASS: ${RFAIL:-unknown}) see $EVID/roast-$HOST.log"
fi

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
log "phases: G0-G5, FAILS=$FAILS SKIPs=$SKIP allow_skip=${GATE_ALLOW_SKIP:-0}"
log "evidence: $EVID"
if [ "$FAILS" = 0 ]; then
  echo "GATE-PASS $HOST"; exit 0
else
  echo "GATE-BLOCKED $HOST (fails=$FAILS)"; exit 1
fi