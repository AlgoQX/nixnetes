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
IP forwarding or modify system settings. Network policy disabled for local
isolated cluster; this still shares host kernel and is not hostile-workload
isolation. Source guards tested separately; real pinned-profile proof pending.

Rootless shares the host kernel: independent testing observed automatic kernel
module loading that remained after teardown. No claim of zero host state
changes, even when operating system network and mount configuration fingerprints match.
