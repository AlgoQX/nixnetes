# Minimum immutable airgap kit — research record

**Integration note:** this file retains the historical research rationale; the
recipe and splitter are unchanged from the independently inspected revision
2484e6ecfe0901412bb8c55206fc887860c26136. See the root README for the distinct
opt-in experimental flake outputs and their unverified rootless runtime gate.

This prototype is not part of the product flake packages, runtime profile
or launcher. The full official archive remains the unchanged default;
there is no runtime fallback to a mutable image tag, a registry or a
previous cluster. Do not run a real cluster or publish a kit before
independent validation against the actual pinned export.

## Exact evidence and hypothesis

Both supported upstream K3s release tags list the same eight image
references ([1.35.10](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/scripts/airgap/image-list.txt),
[1.36.6](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/scripts/airgap/image-list.txt)).
Their [packaging script](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/scripts/package-airgap)
uses containerd `ctr images export` with the release architecture
and compresses the resulting tar. The research recipe binds the exact
Nixpkgs archive fetchurl hashes:

| K3s | Compressed official archive SHA-256 |
| --- | --- |
| 1.35.10+k3s1 | c10a9f07c357cfc41488f29c15872621ac8664c9864b3d1148a10155c9a1c2ff |
| 1.36.6+k3s1 | b3029b1a682b8597587e89f5b1c48493e579a6ea1d0ec6a9aac718a8c356e5be |

Neither archive is realized on the development host; disk is pressured.
No full archive was downloaded or built for this research.

The launcher disables service LB, Helm controller, local storage, Traefik
and metrics. Candidate initial system-image kit:

- `00-pause.tar`: docker.io/rancher/mirrored-pause:3.10.2.
- `10-coredns.tar`: docker.io/rancher/mirrored-coredns-coredns:1.14.7.
- `15-busybox-lab.tar` (optional, lab only): the exact upstream
  BusyBox 1.37.0 image for DNS/resource fixture checks.
- The existing immutable application Hello archive must remain unchanged
  in any future profile, suggested filename `20-hello.tar.gz`.
  This research kit intentionally does not rebuild or substitute it.

Independent stock 1.36.6 observations on slow lab VM: roughly 47 s
runtime unpack (K3s at 55 s), server up at 104 s, archive import
complete at 148 s (65 s import), Hello running at 198 s, complete CLI
up at 211 s. Those timings are not this research prototype's timings.
The goal remains <60 s empty-state up, including all existing checks.

## Verification design

The Nix recipe takes the existing pinned archive as its only image source.
Verify the compressed hash again before a single-thread bounded-window
Zstd decompression in the authorized build sandbox. A bounded stream copier
rejects input beyond 4 GiB + 8 MiB (including headers, padding, terminators
and trailing data), before writing excess bytes. Raw POSIX USTAR only:
reject GNU/PAX/hidden extension headers, malformed checksum/octal fields,
nonzero member padding and trailing data, and missing double-zero terminator.
These constraints may reject actual upstream exports pending inspection. The Python splitter
accepts a local uncompressed OCI tar, verifies the exact eight full
containerd image names and matching ref annotations, checks all available
content-addressed blobs against SHA-256 and sizes, and verifies the
linux/amd64 platform selection and config platform, manifest, config
and layer descriptor closure. Rootfs diff ID inventory is validated
structurally, not decompressed/recomputed; no layer execution or extraction.
Reject duplicated/out-of-inventory image names, conflicting Docker
compatibility metadata, ambiguous/missing platform, missing/wrong-size
or wrong-hash blobs, unexpected unreferenced source blobs, remote descriptor
URLs/data, unknown descriptor fields, nonfinite JSON constants, noninteger
schema versions, unknown index/manifest keys (including any `subject` or
`artifactType` regardless of value), links, path traversal and unrecognized
tar formats. At the export root, exactly the containerd image-name, OCI ref-name and
`containerd.io/distribution.source.docker.io` annotations are required.
The source label must equal the one repository portion of the approved
`docker.io/<repo>:<tag>` image name, without registry prefix, tag, comma
or any second repository. The original exact label is retained on output.
Independent lab inspection of both pinned original archives observed this
third label on every root image; the prior strict two-label revision
correctly refused it until inspected. The lab diagnostic on a modified
copy (label removed) was not actual authenticated kit acceptance. Actual
unmodified input validation and real import remain mandatory. Other recognized document or
nested descriptor annotation maps must contain string values, but their
keys are not interpreted or independently authenticated by the splitter;
the original pinned blobs remain content-addressed.
An OCI export with unknown layout/referrers or extra platform blobs
will fail closed pending review; never bypass validation to ship a kit.

Output archives have a deterministic tar encoding, original named image
descriptor, exact original multi-platform index blob (when relevant)
and only the verified platform's content closure. Original top-level
digest and selected platform digest are recorded separately; no rewrite
of the original image manifest/index. Off-platform content referenced by
the original index is intentionally omitted, as upstream platform-specific
exports may do. Compatible OCI layout is emitted without Docker compatibility
manifest to avoid extra tag aliases. K3s' pinned importer uses
`WithAllPlatforms(true), WithSkipMissing()` ([source](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/pkg/agent/containerd/containerd.go#L147-L179));
actual acceptance of this exact subset by both pinned containerd runtimes
is mandatory, not established by the fixture.

The output directory contains `images/` and a separate `inventory.json`
with expected official compressed hash, actual input tar SHA-256/bytes,
named image identity, root and selected manifest digests, exact included
blob list, deterministic kit archive SHA-256 and bytes. The standalone
splitter does **not** authenticate a compressed archive; only the Nix
recipe checks it. It requires a trusted immutable regular input in a
private build directory (no concurrent writer). One no-follow regular
file descriptor is used for validation and copying and the entire tar
is rehashed with identity/size/timestamps rechecked before publication.
This detects ordinary mutation, not a malicious same-UID racing writer.
Nix stages the verified output entirely in its private build directory
then copies the completed kit to the declared output, never creating
temporary sibling directories under the store. Synthetic fixture outputs are not official or releasable
provenance. No metadata file is placed in the images directory. Keep
license/notice and dependency attestations when reviewing a real release.

## Preload ordering; not a readiness shortcut

Both exact pinned [watcher source](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/pkg/agent/containerd/watcher.go)
([1.35.10](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/pkg/agent/containerd/watcher.go))
uses one worker, sorted os.ReadDir and a workqueue on startup. Numbered
files favor pause first, then DNS and application. The current upstream
startup wait polls workqueue Len, which can be zero while a worker is
processing the final item (or root directory). Therefore order is a
mitigation, **not** a completion barrier; it does not prove no pod can
attempt to start before pause is available. Actual early startup
attempt failure occurred in the independent lab. To guarantee preloads,
independently review a narrowly scoped upstream completion barrier that
observes successful import and pinned required-image presence; do not
suppress an image error, bypass node health, invent a queue guarantee or
modify the primary runtime. A proven barrier would be separate from
this archive kit. No network/remote pull or mutable warm image state.

Potential separate improvement: the current Hello readinessProbe uses
Kubernetes' default 10-second probe interval. A research variant with
explicit periodSeconds: 1 preserves the same HTTP path, timeout semantics,
security and CPU/memory checks, but it is a hypothesis only. It may
reduce observation latency, not import time. No manifest change is
made here; compare exact full-stock with 10 s vs 1 s probe in isolation
using actual empty-state repeated trials before claiming a speedup.

## Reproduce fixture and offline derivation checks

    PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s research/minimum-airgap -p 'test_*.py' -v

Fixture contains tiny synthetic containerd-like OCI exports including
an original multi-platform index with absent off-platform blob, Docker
and OCI manifests, deterministic output and hostile variants. No real
K3s image content was used.

    nix eval --offline --impure --json --expr 'let pkgs=import (builtins.getFlake (toString ./.)).inputs.nixpkgs {system="x86_64-linux";}; normal=import ./research/minimum-airgap/kit.nix {inherit pkgs;}; probe=import ./research/minimum-airgap/kit.nix {inherit pkgs;labProbe=true;}; get=p:{drv=p.drvPath;hash=p.expected;version=p.runtimeVersion;}; in {normal=builtins.mapAttrs (_:get) normal;probe=builtins.mapAttrs (_:get) probe;}'

Offline evaluation does not realize archives, run the splitter on actual
inputs, or prove containerd import. Only on separately authorized
disposable lab compute with the verified archive already present, first
inspect actual source member inventory and format. If the strict
splitter refuses, treat that as a blocker and review the exact structure;
do not expand acceptance blindly. Build twice from exact inputs and
compare output archive/inventory hashes. Verify actual pinned containerd
imports every expected named reference from each kit, no unapproved unique
image digests or tag mappings (containerd may create expected
repo@rootDigest aliases; verify their target rather than removing them),
no remote requests or silent fallback; capture source digest provenance.

Only then design a distinct experimental profile identity and state
format, prelink all immutable ordered archives (including same Hello) in
the verified private state before launching, and require actual in-cluster
DNS and real Hello plus existing loopback/API/node/rollout readiness,
graceful cancel/kill/purge, resource caps, host + LAN negative controls
with live positive controls, unchanged unrelated cluster/home, no host
namespace or permission weakening. Empty-state 10-trial comparison
versus full archive on same hardware/caps/pins/workload, separate Nix
acquisition, disk, cgroup memory/CPU and all wall time; report failures
and denominators. No sub-60s, resource or full functionality claim
without the complete independent evidence. No actual image build,
runtime, profile wiring, public CI or publication performed here.
