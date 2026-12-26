# Nixnetes — local outer RootlessKit experiment

Version-pinned local Kubernetes without a VM or separately installed container
engine. Nixnetes uses unprivileged single-node k3s and its embedded containerd,
with isolated rootless namespaces, delegated user cgroups, private cluster data,
and explicit localhost access.

**Local outer-RootlessKit design skeleton; startup intentionally disabled.** The direct K3s prototype remains in draft PR #2. Do not run this variant until the exact stock K3s invocation and host-safety assumptions are independently reviewed. Go tests
cover lifecycle primitives, not Kubernetes behavior. Use trusted workloads only.

## Intended quick start

On x86-64 Linux with Nix flakes, pure cgroup v2, existing delegated systemd user
manager (cpu, memory, pids, cpuset), user namespaces, subordinate UID/GID mappings and host mapping helpers:

    nix run .#v1-35 -- up
    curl http://127.0.0.1:18080/

Expected successful response: Hello from Nixnetes!

Default k3s v1.35.10+k3s1; alternate v1.36.6+k3s1. Both pinned in flake.lock.
A small patch forces the embedded rootless port manager to bind IPv4 loopback.
An uncached patched k3s build can take considerable RAM, time and disk; reviewed
binary-cache distribution is future work. Nix itself must already be installed.
No VM, KVM, Docker or Podman engine is required.

    nix run .#v1-35 -- doctor
    nix run .#v1-35 -- status
    nix run .#v1-35 -- kubectl -- get pods -A
    nix run .#v1-35 -- down
    nix run .#v1-35 -- down --purge
    nix run .#v1-36 -- up --name newer --api-port 16444 --demo-port 18081

Use nix build .#v1-35 and keep the result symlink while a cluster runs to
retain its closure through garbage collection.

## Host requirements and safety

K3s rootless remains experimental. Host IPv4 forwarding must already be
enabled; Nixnetes never changes sysctls, subordinate ID files, global cgroups,
system services, firewall rules, or default kubeconfig. Missing prerequisites
fail before cluster-state creation. A tiny ephemeral user service checks actual delegated controllers; no lingering is enabled. On the tested NixOS laptop the parent kernel offered cpuset, but the user systemd service did not delegate it, so this host is currently unsupported. Nixnetes reports this rather than changing system-wide delegation.

Default 2 GiB and two CPU equivalents for server cgroup; port-forward unit
limited to 128 MiB and 25% of one CPU. Upstream K3s documents 2 GiB, two cores
as server minimum. Explicit experimental-low-memory allows 1–1.5 GiB solely
for benchmarks; 4 GiB total-host compatibility is not confirmed.

Native containerd snapshotter avoids FUSE but can cost extra disk/time.
Rootless shares the kernel: it is not a hostile-workload security boundary.
See [threat model](docs/THREAT_MODEL.md).

Private XDG state contains data, logs and certificate kubeconfig. Both API and
demo use selected loopback ports; kernel listener checks reject unexpected
addresses. Bundled Nix-built OCI greeting archive is imported by k3s; private
ClusterIP and explicit loopback port-forward expose Hello World. K3s core
image pulls may still need network. ServiceLB is disabled.

Shutdown stops only recorded identity-checked user units. Force explicitly
kills these units; purge removes managed data after stop. Subordinate-owned
files may resist ordinary deletion: report failure and retain state, no sudo
or global killall.

## Development

    go test -race ./...
    go vet ./...
    nix flake check --no-build

[Benchmark protocol](BENCHMARKS.md) · [ADR](docs/ADR-0001-rootless.md) ·
[Contributing](CONTRIBUTING.md) · [Governance](GOVERNANCE.md) ·
[Security](SECURITY.md) · [Release policy](RELEASING.md)

Licensed [Apache-2.0](LICENSE).
