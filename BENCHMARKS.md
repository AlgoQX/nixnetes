# Acceptance and benchmark protocol

Measure rootless Nixnetes versus rootless kind/Podman and VM prototype on
same dedicated Linux host, versions, single node, exact hello workload and
disjoint private state/ports. Include separate engine/runtime overhead.

- Cold Nix downloads/build/time/peak RAM/store disk separately from warm
  cached startup. Record exact versions and host hardware.
- 10 independent cold and warm starts at 1, 1.5, 2, 4 GiB caps, two CPUs.
  1/1.5 GiB are unsupported upstream; explicit experimental flag only.
  4 GiB total-host support requires 10/10 starts with host headroom;
  if only 2 GiB works, do not claim 4 GiB-host support.
- Readiness time to API, node Ready and actual HTTP Hello; cgroup peak
  memory/CPU, idle/loaded footprint, separate forwarder overhead, disk
  allocation and residue. Do not substitute estimates.
- Actual loopback-only bind and second-host denial; host gateway/DNS/LAN
  checks with benign test workloads; existing kubeconfigs/cluster unchanged.
- Graceful and force stop, restart and purge, verify no residual units, ports,
  mounts or child processes. Occupied ports, invalid invocation, absent
  prerequisites, failed startup and subordinate-owned data cleanup tests.
- Retain raw results and failure counts, no false success.

No complete rootless boot yet. Tiny userns and delegated scope succeeded on
NixOS laptop (~4.4 GiB available RAM, 15 GiB free disk). Workstation had only
~5.3 GiB available, nearly full 8 GiB swap, no Nix. Heavy compile/boot deferred.

The actual user-service controller set did not contain cpuset, even when
explicitly requested in a transient service; this host is unsupported under
the current K3s prerequisites. A Nix dry run for patched v1.36 profile reported
18 derivations to build, 30 fetch paths, 78.0 MiB download and 689.3 MiB unpacked
incremental. This is not peak compiler usage, total closure or measured
startup footprint.

## Exact measurement procedure (proposed, not run)

On a dedicated non-root runner, record kernel, delegated controller set,
CPU model/logical count, available RAM/swap, Nix revision, runtime version and
image digest. Fix two CPU equivalents and comparable workload; use separate
state/config/ports and no existing cluster. Use the same host for both
backends; compare with [rootless kind/Podman](https://kind.sigs.k8s.io/docs/user/rootless/)
and record separate engine/node-image setup costs. K3d is a useful lightweight
container-engine baseline only on an appropriate dedicated runner, not by
changing the user's existing host Docker service. KuberNix already offers
Nix-managed rootless bootstrap/version overlays; no novelty claim.

1. Cold dependency acquisition: use a clean disposable image/store snapshot,
   not garbage collection of a shared machine. Distinguish actual download
   bytes from Nix dry-run estimates; record closure allocated bytes with
   nix path-info and per-cluster state allocated bytes with du. Our stock
   1.36 dry-run was 11 fetched paths, 169.8 MiB download, 435.0 MiB unpacked
   on one existing store; the patched direct candidate needed 18 derivations
   plus incremental downloads. These are not measured totals.
2. For a cached cold start (new state) and warm restart (retained state),
   timestamp with a monotonic clock before up, at Kubernetes API /readyz,
   all nodes Ready, exact Hello HTTP status/body. Record exit/result and
   median/p95 of 10 trials for each supported tier. Count every failure.
3. Sample whole owned user-service cgroup, not just parent PID. Obtain
   its ControlGroup from systemctl --user show; read memory.current,
   memory.peak, memory.events, cpu.stat, pids.current and io.stat when
   present. The server cgroup includes RootlessKit, SLiRP, K3s, containerd
   and descendants; separately collect demo-forward cgroup. Sum simultaneous
   memory.current samples to get observed aggregate peak; sum separate
   memory.peak values only as upper bound. Report sample interval (e.g.
   100 ms), oom/oom_kill deltas, CPU usage_usec delta, and unavailable
   metrics explicitly. Treat escaped/unaccounted runtime process as
   invalid measurement, not zero cost. Include Podman engine/containers
   and QEMU child processes in comparator accounting.
4. Repeat idle (after readiness) and bounded workload, record host baseline
   and available/swap change. Measure 1, 1.5, 2 and 4 GiB caps; 1/1.5 GiB
   are experimental, upstream K3s minimum is 2 GiB/two cores. Do not claim
   compatibility of a 4 GiB total host unless 10/10 controlled trials work
   with real runtime plus host headroom. If not, document unsupported.
5. Before and after shutdown: check exact owned unit/cgroup identity,
   no residual listener/mounts/process descendants, and verify existing
   host kubeconfig fingerprint unchanged. Measure shutdown duration,
   warm retained-state bytes, then separate purge duration/residue and
   clean-state behavior. Test both graceful and forced shutdown.
6. Record results as JSONL rows including source revision, profile, cap,
   trial, cold/warm, success/failure reason, milestone times, cgroup metrics,
   allocated state bytes, listener/mount/teardown checks. Preserve raw logs;
   don't invent missing values. Run non-loopback and host gateway/DNS/LAN
   tests against disposable benign fixtures only.

Current actual evidence is limited to bounded harmless RootlessKit HTTP
and teardown, successful namespace cleanup fixture, Nix package evaluation,
Go-only build and unit tests. No Kubernetes startup/footprint comparative
result is available from this laptop.
