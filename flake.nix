{
  description = "Nixnetes: isolated rootless Kubernetes";
  inputs.nixpkgs.url = "github:NixOS/nixpkgs/90465a9eff07498f9617c2a97f2a048a421ea0e7";
  outputs = { self, nixpkgs }:
    let
      system = "x86_64-linux";
      pkgs = import nixpkgs { inherit system; };
      lib = nixpkgs.lib;
      src = lib.cleanSource self;
      build = name: sub: pkgs.buildGoModule {
        pname = name;
        version = "0.1.0";
        inherit src;
        vendorHash = null;
        subPackages = [ sub ];
        env.CGO_ENABLED = "0";
      };
      cli = build "nixnetes" "cmd/nixnetes";
      hello = build "nixnetes-hello" "cmd/hello";
      image = pkgs.dockerTools.buildLayeredImage {
        name = "nixnetes-hello";
        tag = "0.1.0";
        contents = [ hello ];
        config = {
          Cmd = [ "/bin/hello" ];
          User = "65532:65532";
          ExposedPorts."8080/tcp" = {};
        };
      };
      # Keep getsubids, but never place non-setuid Nix shadow mapping helpers in
      # front of the host's already configured privileged mapping helpers.
      subidLookup = pkgs.runCommand "nixnetes-getsubids" {} ''
        mkdir -p $out/bin
        ln -s ${pkgs.shadow}/bin/getsubids $out/bin/getsubids
      '';
      delegationProbe = pkgs.writeShellScript "nixnetes-delegation-probe" ''
        set -eu
        cg="$(${pkgs.coreutils}/bin/cut -d: -f3 /proc/self/cgroup)"
        test -w "/sys/fs/cgroup$cg/cgroup.subtree_control"
        for controller in cpu memory pids cpuset; do
          if ! ${pkgs.gnugrep}/bin/grep -qw "$controller" "/sys/fs/cgroup$cg/cgroup.controllers"; then
            echo "missing delegated controller: $controller" >&2
            exit 1
          fi
        done
      '';
      mkRootless = runtime:
        (runtime.override {
          overrideBundleAttrs = old: {
            patches = (old.patches or []) ++ [ ./patches/k3s-rootless-loopback.patch ];
          };
        }).overrideAttrs (old: {
          k3sRuntimeDeps = (builtins.filter (p: p != pkgs.shadow) old.k3sRuntimeDeps)
            ++ [ pkgs.slirp4netns subidLookup ];
        });
      mkProfile = base: let runtime = mkRootless base; in
        pkgs.symlinkJoin {
          name = "nixnetes-${runtime.version}";
          paths = [ cli ];
          nativeBuildInputs = [ pkgs.makeWrapper ];
          postBuild = ''
            wrapProgram $out/bin/nixnetes \
              --set NIXNETES_K3S ${runtime}/bin/k3s \
              --set NIXNETES_RUNTIME ${runtime.version} \
              --set NIXNETES_HELLO_IMAGE ${image} \
              --set NIXNETES_MANIFEST ${./nix/demo.yaml} \
              --set NIXNETES_SYSTEMCTL ${pkgs.systemdMinimal}/bin/systemctl \
              --set NIXNETES_SYSTEMD_RUN ${pkgs.systemdMinimal}/bin/systemd-run \
              --set NIXNETES_DELEGATION_PROBE ${delegationProbe}
          '';
          meta.mainProgram = "nixnetes";
        };
    in {
      packages.${system} = rec {
        v1-35 = mkProfile pkgs.k3s_1_35;
        v1-36 = mkProfile pkgs.k3s_1_36;
        default = v1-35;
      };
      checks.${system} = { go-unit = cli; };
      devShells.${system}.default = pkgs.mkShell { packages = [ pkgs.go pkgs.git ]; };
    };
}
