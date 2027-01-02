#!/usr/bin/env bash
# Re-export image tars WITH RepoTags: earlier skopeo exports produced
# RepoTags:[] so `ctr images import` registered digest-only names and pods
# with tagged image references fell through to (offline) registry pulls.
# Gotchas: `nix shell` has no --no-link flag; skopeo refuses to modify an
# existing docker-archive, so rm the target first.
set -uo pipefail
cd ~/nixnetes-lab/images
for spec in "busybox:1.36|busybox136.tar" "postgres:19|postgres19.tar" "postgres:16|postgres16.tar"; do
  src="${spec%%|*}"; out="${spec##*|}"
  echo "--- $src -> $out"
  rm -f "$out"
  nix shell 'nixpkgs#skopeo' -c skopeo --insecure-policy copy "docker://docker.io/library/$src" "docker-archive:$PWD/$out:docker.io/library/$src" 2>&1 | tail -1
  echo -n "$out "; tar -xOf "$out" manifest.json | grep -o '"RepoTags":\[[^]]*\]' | head -1 || echo "(no RepoTags)"
done
echo "--- load generators:"
nix shell 'nixpkgs#bombardier' -c sh -c 'command -v bombardier' 2>&1 | tail -1
nix shell 'nixpkgs#wrk' -c sh -c 'command -v wrk' 2>&1 | tail -1
echo FIX-IMAGES-DONE