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
