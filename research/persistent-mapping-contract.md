# Experimental persistent mapping and backing gate (private candidate)

Not native-verified; this is a deliberately narrow compatibility/refusal
contract for the opt-in trusted static volume only. Do not tag as stable
without both pinned K3s native PostgreSQL tests, actual storage/backup and
resource acceptance. No stock/learner mapping policy or existing ordinary
cleanup command is changed by this proposal.

- Accept exactly one canonical numeric, disjoint subordinate allocation for
  UID and GID (one matching username or numeric UID line per file, no aliases
  giving multiple matching ranges). Both ranges must cover namespace ID 999
  and exclude the root-mapped host owner; overflow, zero, malformed or
  unsupported records fail closed. Require process's real/effective IDs and
  system user record to agree. RootlessKit v2.3.6's static map implementation
  maps namespace ID 0 to the user's UID/GID and starts the subordinate
  range at inner ID 1; ID999 is start+998. See [pinned RootlessKit source](https://github.com/rootless-containers/rootlesskit/blob/v2.3.6/pkg/parent/parent.go).
- Store canonical digest of the complete expected UID/GID maps and the
  translated workload UID/GID999 (not raw mapping ranges); verify actual
  full kernel UID and GID maps inside the child guard before any volume
  ownership mutation, require private volume's actual host group on reuse.
  If an allocated experimental schema6 state has no mapping receipt,
  ordinary down may stop and retain data; no reuse, live credential/client
  operation or purge based on guessed legacy mappings. Inspect manually;
  no auto-adoption or remapping.
- For explicit purge only, after existing ownership, stop, listener,
  mount and marker checks, recompute same canonical supported mapping,
  require it matches stored digest/translated IDs, request explicit numeric
  nonoverlapping inner-1 subordinate ranges with pinned util-linux 2.42.4
  plus root mapping. Numeric format is inner:outer:count; avoid ambiguous
  --map-auto overlap with inner 0. The pinned volume guard in that actual
  cleanup user namespace again verifies full kernel maps and exact data
  and recorded volume device/inode/mode/GID before exec of pinned rm.
  The latter replaces guard PID (no shell, fork or separate mutator).
  Different actual map means refusal before deletion. See [pinned util-linux
  source](https://github.com/util-linux/util-linux/blob/v2.42.4/sys-utils/unshare.c).
  Launch and cleanup still require actual native verification. A map that
  can be constructed on one host may be unavailable on another.
- Persistent-only reject nested /tmp, /var/tmp, /dev/shm and existing masked
  paths. Fail on tmpfs/ramfs or unavailable filesystem metadata from opened
  private data/state descriptors. Other filesystems are not automatically
  proven durable (overlay/removable/network storage, quotas, backup and
  actual host restart remain separate evidence). Existing stock and
  learner path policies are unchanged.
- Child mount readback must include exact rw, nosuid, nodev, noexec and no
  ro token; verify the same at actual kubelet/Pod mounts in native tests.
  No remount of host storage and no privileged fallback.

Focused Go fixture tests cover canonical/invalid/mismatched UID/GID maps,
numeric ownership, map digest and ID999 translation, record/reuse refusal,
legacy unrecorded volume purge refusal, command shape (mapping guard
required for persistent only), temporary path and volatile magic rejection,
and a synthetic command executing only the pure mount option predicate.
These are not actual namespace, database, disk-quota or filesystem
durability tests.
