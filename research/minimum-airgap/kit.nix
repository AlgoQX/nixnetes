# Explicit research build only. Not exposed as a product flake package.
{ pkgs, labProbe ? false }:
let
  mk = runtime:
    let
      source = runtime."airgap-images-amd64-tar-zst";
      expected = {
        "1.35.10+k3s1" = "c10a9f07c357cfc41488f29c15872621ac8664c9864b3d1148a10155c9a1c2ff";
        "1.36.6+k3s1" = "b3029b1a682b8597587e89f5b1c48493e579a6ea1d0ec6a9aac718a8c356e5be";
      }.${runtime.version};
    in assert source.outputHash == expected;
    pkgs.runCommand "nixnetes-minimum-airgap-research-${runtime.version}${if labProbe then "-lab" else ""}" {
      nativeBuildInputs = [ pkgs.python3 pkgs.zstd pkgs.coreutils ];
      passthru = { inherit expected; sourceArchive = source; runtimeVersion = runtime.version; };
    } ''
      set -euo pipefail
      printf '%s  %s\n' '${expected}' '${source}' | sha256sum --check --strict -
      zstd --no-progress -T1 --long=25 -d -c '${source}' | python3 ${./split_oci.py} --copy-bounded source.tar
      python3 ${./split_oci.py} --source source.tar --output kit --version '${runtime.version}' ${if labProbe then "--lab-probe" else ""}
      cp -r -- kit "$out"
    '';
in {
  v1-35 = mk pkgs.k3s_1_35;
  v1-36 = mk pkgs.k3s_1_36;
}
