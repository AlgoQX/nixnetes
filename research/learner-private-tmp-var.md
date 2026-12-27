# Canonical temporary and variable-state masks (learner research)

Scope: explicit experimental learner only; stock profile is unchanged.
This is not a host/privileged-workload security boundary. It does not
prevent the host owner, a namespace administrator with relevant mount
capability, deliberate unmounting of overmounts, inherited descriptors
or arbitrary other host paths. No real cluster has been tested here.

The earlier real lab found ordinary server processes could reach host
socket canaries at canonical /tmp and /var paths even after /run was
masked. This branch adds fresh tmpfs mounts after existing independent
user/mount/PID/net namespace, proc supervisor, private propagation and
offline checks, before network mutation. Existing /tmp and /var must
be canonical directory paths, their covering mounts private, and their
object identities must agree with the existing supervisor. No old
files or mounts are removed, copied, read recursively or unmounted.

Fresh /var and /tmp mask old paths. Create only /var/lib, /var/log and
/var/tmp, each a fresh verified tmpfs, and /var/run -> /run. The /var,
lib and log mounts are root-owned 0755; /tmp and /var/tmp root-owned
1777. Every new mount must be actual descriptor-selected tmpfs with
private propagation, rw,nosuid,nodev,noexec, filesystem root /, no
visible child mounts, a new dev/inode identity, empty initial listing,
and matching supervisor view. Hidden old mount branches are ignored
by parent-ID ancestry, not textual path exclusions. Existing guarded
kubelet and pod/containers log sources are bound from the original
managed data; /var/lib/rancher fallback, CNI and runtime state stay on
private paths. No Nix store, proc, sysfs or cgroup changes. The launcher
retains existing private RootlessKit state and data path outside the
masks. Learner shell uses cwd / and TMPDIR,TMP,TEMP=/tmp. The outer and
inner reject actual canonical managed data under /tmp,/var,/run; CLI
rejects those state-root prefixes before creating a cluster directory.
Existing config/state permissions and namespace checks remain.

The exact two pinned Linux x86_64 K3s versions must be lab-tested
independently. Verify actual initial PSA, API, Node, CoreDNS, restricted
Hello, learner identity and actual safe learner workload; log binds
and reboot/cleanup; verify Nix executable/store paths still available.
Check benign isolated lab canonical /tmp and /var canaries from the
ordinary server/normal no-hostPath pod, without host mutation or real
credentials. Do not attempt privileged hostPath or mount escape
probes on an actual host. No broad isolation claim: this is a canonical
path mask, not an allowlisted filesystem/root pivot or hostile admin
boundary. A host-owned accessible file elsewhere remains outside scope.
If K3s/RootlessKit requires an omitted directory, fail closed and add
only an independently justified private replacement; never re-expose
the host tree. No cold performance claim. Cgroup memory limits bound
tmpfs usage; capacity/pressure must be measured on real lab separately.

Synthetic fixtures run the production script with kernel-facing paths
redirected and mount/network/K3s commands replaced with stand-ins.
They test stock and learner behavior, preserved hidden old content,
state prefix conflicts, mount reuse/visible descendants/wrong mode/
missing flag/supervisor disagreement, noncanonical paths and propagation
refusal before server/network operations. Synthetic mount simulation is
not real kernel mount evidence. Do not promote until independently
reviewed and both actual pinned runtime gates are successful.
