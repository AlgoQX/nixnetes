# Cold startup timing and immutable asset experiments (research-only)

Goal: under 60 s from invoking an already acquired Nixnetes closure on
a supported host with completely empty cluster state to real Hello HTTP,
all existing readiness checks and successful return. Nix build/download
time is a separate metric, not silently omitted from overall user cost.
No sub-60-second claim exists; independently observed cold stock c4
trials were about 211 s and 202 s for the two pinned versions. These
observations do not establish a distribution or improvement.

## Instrumentation

The optional `up --timing` flag records the following fixed JSON lines
on stderr. The schema is `elapsed_ms` (integer, nondecreasing,
from monotonic Go time after argument parsing), `source` ("marker")
and `message` (fixed enum). No raw server logs, hostnames, paths,
ports, credentials or exception text are included. Ordinary CLI stdout
and errors are unchanged. Example shape (synthetic, not a benchmark):

    {"elapsed_ms":0,"source":"marker","message":"up_start"}

Markers (first observation; absent means not observed):

- `up_start`: parsed up before manager/profile/host prerequisites.
- `preflight_done`: exact profile, required host capabilities,
  and existing early free-port check completed.
- `archive_prepare_done`: private data preparation, immutable archive
  links, manifest copy and scoped prior credential removal completed.
- `unit_launch_observed`: newly launched exact unit/cgroup and swap
  policy verified and ownership metadata persisted.
- `api_ready`: pinned kubectl readyz command returned success.
- `node_ready`: pinned kubectl node Ready wait returned success.
- `hello_rollout_ready`: pinned kubectl deployment rollout returned success.
- `hello_http_ok`: actual direct loopback HTTP status and exact body
  check passed. This does not replace the readiness gate.
- `up_success` / `up_failure`: one terminal return marker, success
  only with positive Hello observation and successful up return.

Markers are buffered (at most ten fixed events) and flushed on terminal
return after the lifecycle lock and signal watcher are released; I/O is
not added to the critical readiness/gate sequence. Interruption that
cannot gracefully finish or a broken output pipe yields incomplete or
absent evidence, never a synthetic ready record. Drain stdout and stderr
concurrently as usual. A failed preflight after parsing produces failure
without intermediate marks. CLI parse failures do not start a timing run.
Repeated up of an existing generation does not emit new launch/prepare
markers; the lab must separately label empty, retained and existing state.

No extra API polls, readiness changes, host namespace changes, service
changes or internal K3s timestamp claims. CoreDNS readiness, containerd
start, image import/extraction and kubelet internals must come from exact
independent lab evidence (redacted, timestamp-correlated); missing
milestones stay null. CLI probe observations may occur later than
underlying events, especially because all probes follow verified
loopback listeners. Do not derive internal timings by subtracting
unrelated milestones. External process monotonic wall time is the
authoritative total, including CLI/wrapper/telemetry overhead. Measure
Nix acquisition separately and document page-cache conditions.
Ordinary stderr shares the stream: retain the external CLI exit status
independently, normalize only valid marker-envelope JSON lines for each
invocation (do not feed arbitrary stderr or raw logs to the strict parser),
and merge any separately redacted kernel/K3s evidence only after verifying
a common monotonic origin and chronological ordering. Keep actual command
wall time separately. A successful measured trial requires exactly one
`up_success`, no `up_failure`, real CLI exit 0 and full independent
readiness/Hello and acceptance checks. A marker alone cannot certify
success or infer omitted phases.

## Candidate A: smaller immutable offline image archive

K3s documents that initial archive imports precede kubelet startup
([airgap](https://docs.k3s.io/installation/airgap#enable-conditional-image-imports),
[import images](https://docs.k3s.io/add-ons/import-images)).
Both upstream pinned [1.35.10](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/scripts/airgap/image-list.txt)
and [1.36.6](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/scripts/airgap/image-list.txt)
list eight matching tags. Nixnetes disables the bundled Helm controller,
service LB, local storage, Traefik and metrics server. A candidate subset
is CoreDNS 1.14.7 and pause 3.10.2 plus the unchanged application
Hello archive; retain a separately pinned BusyBox 1.37.0 only if required
for the lab DNS/resource fixture. These are tag observations, not digests
or proof the images suffice. Flannel is a K3s runtime dependency;
do not remove it, CoreDNS or any readiness/isolation check.

On authorized lab compute, inspect the already pinned official archive
for each exact release and architecture. Derive the required reference set
from the actual image inventory and installed manifests/options, not
from an assumed list. Verify OCI indexes, platform (linux/amd64),
manifest/config/layer digests and image tag aliases. Construct a
deterministic curated archive in a Nix derivation from the pinned original
archive only, with no mutable tag fetch, unverified registry fallback,
remote image pull at runtime or new store trust. Keep every layer and
manifest needed by selected references; verify digest closure and
reproducible archive hash. Retain attribution/licenses and measure
original and curated sizes, Nix acquisition cost, import CPU and disk
time. If actual image reference inventory cannot be proven complete,
refuse the experiment, keep the stock full archive. Use an explicitly
different experimental profile identity/state, never silently choose it.

K3s conditional archive imports improve retained-state restarts only;
they do not establish empty-state startup and can leave pruned images
unavailable. Do not count a pre-created image cache as cold cluster
state, create a misleading .cache.json, or skip first import verification.

## Candidate B: immutable runtime asset extraction at build time

The pinned K3s multicall CLI first looks for an existing extracted asset
directory and otherwise unpacks its embedded archive and sets up stable
CNI links ([1.36.6 source](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/cmd/k3s/main.go#L232-L348),
[1.35.10 source](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/cmd/k3s/main.go)).
A build-time derivation could materialize only immutable runtime binaries,
libraries and verified ancillary assets by deriving them from the exact
generated bindata, validating content hashes and upstream data verifier.
Separate mutable Kubernetes state (datastore, TLS, credentials, kubelet,
CNI configs, filesystem snapshots, image store) from immutable assets.
No existing containerd state, database, token, kubeconfig, prestarted
service or warm image store can be copied into the cold benchmark.

Potential blocker: the upstream extract fast path tests for the server
binary then returns without regenerating stable CNI links. It also
falls back to the default data directory. Before any executable profile
is proposed, verify that RootlessKit copy-up cannot expose a host's
same-version default assets, that the namespace-private default lookup
cannot follow a host symlink, and that the immutable tree contains
every required binary/link with the correct ownership/mode. Do not
blindly copy an extracted directory or rely merely on the server binary
existing. Evaluate exact Nixpkgs K3s packaging output, relative vs
absolute CNI symlink behavior, and whether to use an upstream-supported
asset location or a narrow reviewed package patch. All writable stable
CNI state must remain private per cluster. No mutable shared mount or
unsafe deletion, no bypass of upstream verification. Host fallback
behavior must fail closed, not reuse arbitrary host binaries.

Cold launch must still execute namespace guards, actual controller
preflight, pinned runtime, full image import, scoped process service,
private cache, exact API/node/rollout/Hello checks. Time only saved by
moving immutable distribution work into the acquired Nix closure is
legitimate; report increased acquisition time/store footprint.

## Experiment matrix

Same disposable supported Linux host, versions, caps, workload, image
references and independently inspected input digests. Use distinct state
names/directories, empty state verified before each trial; do not
garbage collect shared caches. Compare full stock, curated image only,
pre-extracted asset only, then combination **after** both demonstrate
correctness separately. Separate Nix cold acquisition and runtime
filesystem page-cache conditions; record warm restart separately.
Record p50/p95/max and actual success/attempt denominator (10 repeated
empty-state trials per profile/resource tier before claims), no omission
of failures or warmup reclassification. Record cgroup memory peak
including cache and steady process memory separately, CPU, swap/PIDs,
state/store growth, cleanup residue, external wall time and internal
observed markers. Preserve previous tests for: scoped down/cancel/kill,
exact generation, other cluster unchanged, actual pod CPU/memory/PIDs,
host and distinct LAN positive controls, pod/hostNetwork denial,
IPv4/IPv6, internal DNS success, no global HOME spill, safe purge.

If any security or correctness invariant differs, reject candidate;
performance is not a justification for weakening isolation or skipping
a readiness probe. No actual archive extraction/build, K3s launch,
hardware load, public CI or publication performed in this branch.
