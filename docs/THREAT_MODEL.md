# Threat model (prototype)

Earlier direct-patched prototype controls are described first; the stock
outer experiment below supersedes the direct port patch/SLiRP design.

Goal: avoid interference with existing host Kubernetes and accidental external
listener exposure; protect cluster credentials and state from accidental misuse.
Trust the host user, reviewed Nix inputs and workloads.

- No root/sudo, global config/service/sysctl/firewall changes or ID allocations.
- Existing user namespace helpers and rootlesskit separate namespace root from
  host root; delegated user cgroups bound server and forwarding resources.
- Random private service names plus description/invocation IDs; stop only those
  units, never host Kubernetes processes or global killall scripts.
- Reconstruct certificate-only kubeconfig: no exec plugins or arbitrary endpoints.
- Explicit loopback patch, ServiceLB disabled, localhost port-forward, kernel
  listener checks. If unexpectedly non-loopback, request scoped shutdown.
- Native snapshotter requires no FUSE. Purge after stop, retain state on failure.

Out of scope: malicious same-user process, kernel exploit, hostile manifest/image,
software supply-chain compromise, production multi-tenancy. Rootless shares
host kernel. SLiRP host-loopback restrictions do not establish complete
host/LAN isolation; DNS gateway and egress can still reach other resources.
Test controlled host gateway, DNS, LAN and nonlocal port access before release.

## Outer stock experimental variant

The outer path removes direct patched rootless K3s and SLiRP egress: network
none, internal dummy veth and port-driver only, explicitly selected parent
IPv4 loopback API and NodePort. Actual service-parent net/mount/user/PID IDs
must differ in child, root mount private, copy-up roots private tmpfs, initial
network lo-only/no default route before any mutation. Only then set namespace
IPv4 forwarding and bind managed kubelet/log directories. Before any
mutation, verify the direct copy-up parents are canonical private tmpfs
mounts and each private child is not a separate mount or a mounted subtree.
Unlink leaf symlinks only within these parents; refuse unexpected files,
nonempty or unowned directories. This includes the legacy K3s
/var/lib/rancher asset fallback and a fresh /run/nixnetes-home for
the server's HOME/XDG paths and compatibility kubeconfig symlink.
Never use host
IP forwarding or modify system settings. Network policy enforcement is disabled. The candidate removes the
NetworkPolicy API resource to prevent false policy guarantees; native
API refusal on both pins is mandatory (see research/networkpolicy-api-refusal.md).
This still shares host kernel and is not hostile-workload isolation. Source guards tested separately; real pinned-profile proof pending.

Rootless shares the host kernel: independent testing observed automatic kernel
module loading that remained after teardown. No claim of zero host state
changes, even when operating system network and mount configuration fingerprints match.

### Canonical runtime IPC and offline DNS (candidate; runtime pending)

The outer launcher removes inherited socket-activation and common socket
selector variables before RootlessKit. Before K3s launch, the child checks
the active private procfs mount and verifies PID 1 has the same PID and
mount namespace. It compares the old runtime directory's device/inode with
both /var/run and /proc/1/root/run. A new private, nosuid, nodev, noexec
tmpfs covers /run in the **same** child mount namespace. The active mount
is identified by an opened directory's kernel mount ID; its identity
must differ from the old directory's. Both runtime aliases must resolve
to the new directory. No old copy-up links are recreated. State beneath
/run is rejected before RootlessKit is launched, rather than hiding its
managed state or port-driver socket.

An explicitly specified, namespace-local resolver file uses a reserved
TEST-NET upstream address, with no real external gateway. For RootlessKit's network-none path, a missing or copied resolver leaf
(including dangling symlinks) is replaced only inside verified private /etc.
Unexpected real files or mounts are refused, and the new file is verified
against its opened descriptor. No original target is opened or changed.
This avoids K3s's automatic public resolver fallback; Go DNS is selected
as defense in depth, not a general NSS restriction: cgo helpers can still
consult other services (for example SSSD under /var/lib). The claim is
limited to canonical runtime IPC and the explicit DNS input. Cluster-local CoreDNS and both stock K3s versions
still require real acceptance.

This limits **canonical** runtime path exposure, not arbitrary host
filesystem/data access, privileged or hostile workloads, or every possible
inherited descriptor. Standard streams are retained for normal service
logs. No external socket/packet isolation claim follows from mocked
fixtures. A disposable independent lab must check the real active mounts,
supervisor alias, loopback mappings, cluster DNS and absence of access to
a controlled host socket/DNS canary, then teardown and verify unrelated
host state. No host security policy changes are needed.

## Finite PID budget gate (source and fixture acceptance only)

The service has explicit finite TasksMax and exact `pids.max` readback,
plus fixed validated kubelet node pod-count and pod-PID caps. The temporary
preflight unit checks its own finite cap; outer launch checks the real cap
before namespace setup. The defaults reserve 768 non-pod tasks beyond the
maximum aggregate per-pod budgets. This is conservative admission arithmetic,
not measured capacity or evidence of kernel enforcement. Verify actual
per-pod cgroups and positive bounded PID rejection on both pinned versions
before calling the profile runtime-ready. Unbounded or missing caps and
legacy adoption fail closed; scoped down/purge remains available. No host
config changes, no no-cpuset fallback, no hostile-workload guarantee.
