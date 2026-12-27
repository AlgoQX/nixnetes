# Immutable embedded runtime kit: build-only research

Two separate flake package outputs, neither referenced by default, v1-35/v1-36,
nor CLI. **Not built or boot-tested.** Synthetic tests and Nix syntax parsing
do not establish realization or runtime compatibility. No runtime linker.

```bash
# On authorized disposable Nix compute only, after independent review:
nix build .#embedded-runtime-research-v1-35
nix build .#embedded-runtime-research-v1-36
python3 research/test-verify-embedded-runtime.py
```

## Provenance and exact gate

Nixpkgs is pinned by flake.lock to
[90465a9e package builder](https://github.com/NixOS/nixpkgs/blob/90465a9eff07498f9617c2a97f2a048a421ea0e7/pkgs/applications/networking/cluster/k3s/builder.nix).
The builder embeds K3s runtime and makes absolute store links to its CNI and
containerd-shim packages. These packages are exposed as passthru, so Nix
supplies the matching target paths without hardcoding laboratory store paths.

Both pinned upstream implementations:
[1.35.10 extract](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/cmd/k3s/main.go#L232-L340),
[1.36.6 extract](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/cmd/k3s/main.go#L232-L340),
[1.35.10 verifier](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/pkg/dataverify/dataverify.go),
[1.36.6 verifier](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/pkg/dataverify/dataverify.go),
[1.35.10 packaging](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/scripts/package-cli),
[1.36.6 packaging](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/scripts/package-cli)
name the embedded tar.zst after its compressed SHA-256 and call their verifier
after genuine extraction. The existing-directory shortcut bypasses that
verification and creates neither current nor stable CNI links. Never preseed
an empty directory or trust an unverified extracted tree.

Independent lab inspected exact Nix binaries and extracted assets for both
pins. These figures are observations from that inspection, not our build.

| Pin | Asset SHA prefix | Compressed bytes | Tar bytes | Embedded ELF bytes |
|---|---|---:|---:|---:|
| 1.35.10+k3s1 | 8c448c5782b6 | 82,800,462 | 321,003,520 | 320,964,328 |
| 1.36.6+k3s1 | 880d831b7dc8 | 84,212,627 | 326,010,880 | 325,975,688 |

Full exact hashes, expected file sizes/modes and inventory appear in
`verify-embedded-runtime.py`. No fixed ELF offset assumed. Unexpected binary
rebuild, link path, changed bytes, new/absent/linked/hardlinked entry,
manifest mismatch, mutable state or mode mismatch are failures requiring
new evidence, not a relaxed allowlist.

## Builder protocol

1. Match pin and exact real outer `.k3s-wrapped` digest, store-owned executable
   mode, CNI and shim exact content digests and paths from runtime passthru.
   Nix store package identity supplies wrapper and closure provenance.
2. Refuse a visible global K3s data directory: upstream can fall back to it.
   Run only pinned wrapper `ctr --version` with isolated scratch HOME, TMPDIR,
   K3S_DATA_DIR and empty config; no credentials or inherited PATH. Actual
   upstream fresh extraction calls its own `dataverify.Verify` before
   executing the embedded CLI. Timeout 120s. Require fresh output tree,
   exact upstream-created current/CNI links, private lock and no other
   state. Derivation failure produces no usable kit.
3. Independently require 27 exact entries (3 directories, 4 regular files,
   20 links). Verify all four regular file hashes, sizes and modes; exact
   complete manifests; relative aliases and both external pinned targets.
   No symlink traversal into unknown data, hardlinks, special entries,
   missing paths or extras.
4. Copy only verified asset directory into the new store output. Set data
   0444, executable files and directories 0555. Preserve exact symlinks;
   reverify bytes, types and modes. Add deterministic provenance JSON outside
   asset (no scratch paths or timestamps). Do not copy current/previous,
   stable CNI, lock, home, config, tokens, kubeconfig, certs, image/content DB,
   containerd state or cluster DB. Artifact is immutable prepared runtime.

Successful build would not establish K3s server operates with readonly tree.
No capability or startup timing claim.

## Required future runtime experiment (not implemented)

Only after reviewed common runtime correctness fixes are integrated:
separate opt-in profile; fresh owned data root and locked lifecycle; stage the
entire private data/k3s/data parent atomically from an owned temporary
directory. Use exact asset SHA link to immutable kit, private current link
to asset and private stable CNI directory with all eight upstream links to
private path/asset/bin/cni. Verify all names, types, targets, ownership,
path/mount identity before publication; reject existing state and unknown
entries. Never use host default path, arbitrary symlink, global Nix trust
change or copied mutable state. Review existing purge for new symlink
structure; it must unlink owned links without traversing store target.

On both pins, independently reproduce actual verified Nix build; compare
final inventory, provenance and materialized modes; capture all server/agent
writable paths and errors under existing namespace controls. No attempt may
relax store immutability, disable necessary features, change host settings
or silently fall back to make result faster. A failed attempt must retain
diagnostic scope and clean only its owned state. Confirm CNI resolution,
pod/Service/DNS and local Hello; test cold identity, IPC, ingress/egress,
resource caps, cancel/kill/purge and host unchanged. Unexpected asset writes
or incompatibility are NO-GO. Compare matched fresh-state stock vs kit
runs; separate Nix acquisition/build preparation from measured up. Do not
infer end-to-end startup time from extracted byte counts.
