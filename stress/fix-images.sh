#!/usr/bin/env bash
# Re-export image tars WITH RepoTags: earlier skopeo exports produced
# RepoTags:[] so `ctr images import` registered digest-only names and pods
# with tagged image references fell through to (offline) registry pulls.
# Gotchas: `nix shell` has no --no-link flag; skopeo refuses to modify an
# existing docker-archive, so the target is replaced atomically via .tmp.
#
# TRUST BOUNDARY (test-bench tooling, not the release pipeline): these are the
# convenience images for the offline stress cluster. Each source is a MUTABLE
# docker.io/library tag and skopeo runs with --insecure-policy, so this repackages
# whatever the tag resolves to at run time — there is no digest pin and no
# signature/trust verification here. Production release images go through the
# separate cosign keyless signing + verification path; do NOT treat these tars as
# verified. For reproducible benches, pin each source to a reviewed @sha256 digest.
set -uo pipefail
cd ~/nixnetes-lab/images || exit 1
echo "WARNING: repackaging mutable docker.io tags with --insecure-policy; archives are UNVERIFIED test images (see header)." >&2
FAILS=0
for spec in "busybox:1.36|busybox136.tar" "postgres:19|postgres19.tar" "postgres:16|postgres16.tar"; do
  src="${spec%%|*}"; out="${spec##*|}"
  echo "--- $src -> $out"
  if ! nix shell 'nixpkgs#skopeo' -c skopeo --insecure-policy copy \
       "docker://docker.io/library/$src" "docker-archive:$PWD/$out.tmp:docker.io/library/$src" 2>&1 | tail -1; then
    echo "FAIL: skopeo copy $src"; FAILS=$((FAILS+1)); rm -f "$out.tmp"; continue
  fi
  # Require a non-empty RepoTags array before replacing the good tar.
  TAGS=$(tar -xOf "$out.tmp" manifest.json 2>/dev/null | grep -o '"RepoTags":\[[^]]*\]' | head -1)
  case "$TAGS" in
    *'"RepoTags":[]'*) echo "FAIL: $out.tmp has empty RepoTags"; FAILS=$((FAILS+1)); rm -f "$out.tmp"; continue;;
    '') echo "FAIL: $out.tmp manifest has no RepoTags field"; FAILS=$((FAILS+1)); rm -f "$out.tmp"; continue;;
    *) mv -f "$out.tmp" "$out"; echo "$out $TAGS";;
  esac
done
echo "--- load generators:"
nix shell 'nixpkgs#bombardier' -c sh -c 'command -v bombardier' 2>&1 | tail -1
nix shell 'nixpkgs#wrk' -c sh -c 'command -v wrk' 2>&1 | tail -1
if [ "$FAILS" -eq 0 ]; then echo FIX-IMAGES-DONE; else echo "FIX-IMAGES-FAILED ($FAILS)"; exit 1; fi