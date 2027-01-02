# Static PostgreSQL single-writer gate (research, release NO-GO)

## Problem and scope

The current experimental schema6 static local PV has RWO access mode,
Retain, filesystem volume and one node. RWO does not fence competing
same-node readers or writers. Kubernetes's [persistent volume access mode
documentation](https://kubernetes.io/docs/concepts/storage/persistent-volumes/)
and [RWOP GA explanation](https://kubernetes.io/blog/2023/12/18/read-write-once-pod-access-mode-ga/)
explicitly distinguish these semantics: RWOP is CSI-only. The current
in-tree static local PV cannot acquire that guarantee by replacing the
accessModes field. A replica count of one, StatefulSet name, Pod counts
or postgres.pid are not a fencing mechanism (force-deleted, overlapping
or stale processes and independent PID namespaces are possible).
The reported Ubuntu 16.16 two-process data-loss experiment is a risk
finding, not native Kubernetes evidence or a Nixnetes fix validation.

**Do not start valuable PostgreSQL data on legacy schema6.** The proposed
updated native harness explicitly refuses the old static DB path before
Secret/PVC/StatefulSet/exec; simple read-only declaration and HTTP checks
are still possible. Existing schema6 data must be retained, not migrated
by a helper, chmod/chowned, force-purged or automatically adopted.
A new, separately reviewed schema and fresh synthetic cluster are
required; backup/restore is the eventual supported migration path.

## Smallest defensible candidate: layered cooperating writer profile

Scope: trusted stock owner controls node/admin/host and must not bypass
the profile; learner remains independently restricted with no storage.
This is not hostile-admin isolation, generic OCI/CSI exclusivity,
distributed fencing, HA, or a claim of corruption prevention. The
candidate combines a non-replaceable inode, actual executable lifetime
lock retention and API-level accidental-consumer refusal. All three are
necessary.

1. New schema explicitly records volume-root, lock-directory and lock
   inode/device identities alongside existing canonical user namespace
   mapping. The rootless volume guard must create these objects once,
   by anchored no-follow descriptors, fsync files/directories and record
   identities before exposing the profile. A proposed **fresh** layout
   inside the private volume:
   - /data directory root:999, 0750 (not writable to database UID).
   - /data/pgdata directory 999:999, 0700 (only DB files writable).
   - /data/writer-lock directory root:999, 0550.
   - /data/writer-lock/writer.lock empty single-link file root:999, 0440.
   The exact lock path is outside PGDATA; neither its containing directory
   nor its parent is writable by UID/GID999. Lock pathname/inode cannot
   be silently removed or replaced by the cooperating DB identity.
   Verify owner/mode/link count/mount identities from open descriptors in
   both host and child; refuse replacement or unsupported backing, no
   fallback and no legacy reinterpretation. Initial supported backing
   should be independently verified local ext4; exclude network FS
   including SMB/NFS, ramfs/tmpfs, overlay, and unvalidated semantics.
2. The exact immutable PostgreSQL image must acquire a nonblocking
   file-description exclusive flock on the checked read-only lock
   inode **before any initialization or database write**, and preserve
   that same open file description across exec. No retry using a second
   path, stale PID removal, lock-file truncation, or PID-file fallback.
   See [Linux flock(2)](https://man7.org/linux/man-pages/man2/flock.2.html)
   and [execve(2)](https://man7.org/linux/man-pages/man2/execve.2.html):
   file-description locks survive exec if the referenced FD survives
   and release only on explicit unlock or final descriptor close. They
   are advisory, so do not protect against a consumer that ignores them.
   Do not rely on a shell/flock parent alone: a dead wrapper can release
   an FD before a child stops, and an application may close or unlock
   inherited descriptors. The real reviewed postmaster must retain the
   lock FD for its full lifetime, including initialization/recovery,
   signal handling, exec and termination. If the chosen image does not
   retain the descriptor reliably, a purpose-built instrumented/patched
   image must assert the inherited lock before touching PGDATA and keep
   it open for all database writers. A health/readiness check detecting
   early closure is necessary operationally but not a substitute for
   holding the lock continuously. Exact accepted image digest/source,
   command, dependency list, and renderer contract must be pinned;
   image unavailability fails before data use.
3. Adopt a Kubernetes admission policy only on the new opt-in persistent
   profile, not an ad hoc permission relaxation on learner. Prebind
   the protected PV to a fixed reserved namespace and claim name;
   prevent other claims/PV path aliases in that profile. Require the
   exact locked workload shape on Pod CREATE and UPDATE including
   controller-generated Pods, and explicitly cover ephemeral-container
   subresource operations. For protected claim volumes, permit only the
   reviewed immutable image digest (Never pull), exact lock command,
   expected PGDATA, UID/GID999, no fsGroup remap, no other init/sidecar/
   ephemeral consumer or alternate volume mount/subPath/volumeDevice
   alias, no privileged/host namespace/hostPath alternate access,
   no extra capabilities or service-account token. Deny unauthorized
   claims, PV aliases and namespace reassignment before binding. Restrict
   ordinary users from changing PVs, protected claim, workload command,
   policy/binding, exec/attach or admission bypass. A cluster admin able
   to remove policies or access the host is outside the guarantee.
   [ValidatingAdmissionPolicy](https://kubernetes.io/docs/reference/access-authn-authz/validating-admission-policy/)
   can express object constraints on these pins with failurePolicy Fail
   and Deny binding, but it does not implement cross-Pod transactional
   writer locking; do not check Pod counts through an admission webhook.
   The admission profile must be native-tested before enabling the
   workload and must handle trusted system bootstrap separately, without
   silently excluding arbitrary namespaces. A generic CEL manifest
   without exact native behavior is expressly not implemented here.

## What the detached prototype proves

research/writer-lock-prototype implements only no-follow, exact-mode,
same-mount, local filesystem allowlist, nonblocking flock and a
same-PID exec primitive on the proposed fresh layout. The prototype
never creates or modifies managed data; only test-controlled synthetic
fixtures are created. It is not exported in the Nix runtime or wired
into schema6. It must not be called with arbitrary executable as
production launch authorization; a future pinned entrypoint is needed.
The test suite proves owner-controlled layout refusal, linked or
writable/incomplete lock rejection, distinct descriptor contention,
refusal of replaced same-mode lock inode or missing trusted recorded identity, actual exec-surviving FLOCK WRITE in a synthetic process's fdinfo, and
acquisition only after exact synthetic child SIGKILL and reap. Tests
use the local current user for owner/group/workload fixture (no host
chown or namespace entry); actual UID999 permission boundary,
application FD retention and K8s mount semantics remain unverified.
The source is deliberately not a PostgreSQL binary or image build.
The experimental persistent implementation now uses the volumeguard
writer-lock guard (internal/volumeguard/guard_linux.go) and
cmd/nixnetes-pg-lock. It remains design evidence; production release remains
NO-GO.

## Native gates before even a scoped stable release

In separately authorized disposable labs on both 1.35.10+k3s1 and
1.36.6+k3s1, start from fresh protected layout and lock image, never
valuable data. Require:
- Verified exact root/lock inode/mount UID/GID, non-replaceability from
  the DB identity (negative rename/unlink/recreate on a separate
  synthetic fixture), actual local flock behavior and no NFS/overlay.
- Bounded actual locked-image initialization; inspect actual initdb,
  temporary and final postmaster processes' inherited lock FD and
  /proc/<pid>/fdinfo for exact same inode and FLOCK WRITE. Test actual
  independent second cooperating exact image refusing to acquire lock
  before initializing/writing. This experiment must use a disposable
  controlled admission test profile, not relax protection in production.
  Verify row counts and checksum before/after contention.
- Direct admission dry-run negative tests for another image, command
  override, arbitrary Pod and controller template using protected claim,
  sidecar/init/ephemeral consumers, alternate mount/path alias, namespace
  or PV alias, and forbidden host access. Positive exact workload control.
  Test no arbitrary consumer mounts the data; replica=1 is not proof.
- Old process vs new Pod overlap, graceful stop, SIGKILL, short
  force-deletion/stale invocation simulation only in separate synthetic
  environment with explicit destructive-lab authorization. Prove lock
  remains held while any actual writer is alive, new writer starts only
  when old writer is fully gone, no possible lock-release window while
  a child survives, and committed checksums/rows survive restart.
  If actual lock application semantics cannot be proven, fail/no-start,
  or choose a separately reviewed CSI RWOP implementation rather than
  claim this approach is sufficient.
- Bounded load, actual pod+cluster restart, backup and fresh restore,
  identity/purge journal, resource bounds and original isolation matrix.
  NetworkPolicy disabled API must be positively rejected separately.
  Retain is not backup, no quotas or distributed guarantees claimed.

**Release NO-GO:** native application locking/admission, direct competitor
test, actual crash/restart and durable database acceptance are absent.
No production, full conformance, hostile workload or stable release
claim. Do not present RWO as a single-writer feature in README or
training material.
