# Experimental build-only output; no default profile or runtime dependency.
{ pkgs, runtime }:
assert pkgs.stdenv.hostPlatform.system == "x86_64-linux";
assert builtins.elem runtime.version [ "1.35.10+k3s1" "1.36.6+k3s1" ];
pkgs.runCommand "nixnetes-embedded-runtime-research-${runtime.version}" {
  nativeBuildInputs = [ pkgs.python3 ];
  meta.description = "Research only: exact immutable extracted K3s assets, no cluster state";
} ''
  umask 022
  python3 ${../research/verify-embedded-runtime.py} \
    --version ${runtime.version} \
    --runtime ${runtime} \
    --cni ${runtime.k3sCNIPlugins}/bin/cni \
    --shim ${runtime.k3sContainerd}/bin/containerd-shim-runc-v2 \
    --output "$out"
''
