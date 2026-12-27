# Static storage maintenance and recovery (proposal, not implemented)

This is a fail-closed operating note for the legacy experimental schema6
static backing. No PostgreSQL runtime, writable maintenance or automatic
repair is supported. Preserve the original exact root and data. Never
clear a PV's claimRef/finalizers, modify its spec, edit the managed
StorageClass, repoint the volume, weaken link/mapping/path guards, or purge
a database to make readiness pass.

## Current boundary and safe operator decision

- On exact profile/launcher, volume identity, deletion or class/PV
  declaration refusal: retain state; review the fixed diagnostic. A newly
  launched owned unit stops on local readiness refusal; an already-running
  owned generation is not implicitly stopped. Use normal explicit down
  with the exact original profile only when ownership checks permit it.
  Do not use force, purge, manual mount/chown, stale administrative exports
  or older CLI to bypass refusal. Partial deletion can persist across
  restart; repeated up is not a repair.
- The current readiness flow uses an owner-private administrative probe
  credential before SC/PV validation. Existing stock kubectl/kubeconfig
  commands on a running generation verify ownership and mapping but do not
  themselves recheck SC/PV declaration readiness. A previously handed-out
  admin credential may remain valid. Therefore do **not represent this
  release as withholding all credentials on unsafe storage**. Do not use
  these commands to perform maintenance on a refused volume.
- In a separately approved future disposable acceptance lab, while a
  *healthy*, exact supported profile is verified, quiesce application
  writes using supported database controls, take a consistent logical
  dump with verified database tooling, include required globals/roles and
  configuration, and keep backup outside cluster state. Record DB/image
  version, inventory, dump tool success, artifact bytes/hash and expected
  committed rows/checksum. Verify restore into a separate fresh owned
  disposable cluster; a hash is not a successful restore.
- If old cluster is already refused/stopped, has unexpected hardlinks or
  original launcher/store closure is unavailable, do not launch unsafely
  just to obtain a dump. Preserve root unchanged, seek independent recovery
  review; absent a verified backup, recovery is not established. Never
  automatically migrate/import raw old PGDATA or remove the old root after
  restore failure.
- Recovery is a **verified logical backup restore into an explicitly
  distinct fresh owned state root** using a separately accepted immutable
  image and new cluster identity/claim. Validate version compatibility,
  schema, roles, rows, committed checksum, application checks and independent
  fresh restart before cutover. Retain old root and backup for human review;
  deletion is a separately authorized operation. No production migration or
  backup/restore success claimed.

## Future narrow maintenance gate (design only)

Require exact owned, stopped generation, no writers/listeners, verified
recorded volume/mapping/identity and no pending purge or other mutation.
If any check fails, report a fixed reason and stop; never unlock, adopt or
start the unsafe volume. Inspect retained metadata without opening
unverified database files. A future healthy-volume maintenance session
would use only a scoped internal private credential after re-verifying
exact generation and all safety conditions. Do not print/export kubeconfig,
hand out a generic admin client, or open arbitrary mutating commands during
unsafe/refused state. A safe backup path requires separate verification
and authorization; if identity/readiness cannot be established, restore a
previously verified logical backup into a fresh root instead. Not an
implemented credential revocation or destructive repair procedure.

Before release, prove with both pins that unfinished PV deletion,
mutated/default class or replaced PV, Released claim, mapping/identity or
launcher mismatch, and missing offline image fail closed under the
proposed gate. Prove no unsafe startup, claimRef mutation or credential
handoff in maintenance refusal, old-root bytes retained, no leaked ports,
and a separate successful dump-and-restore rehearsal. Preserve explicit
PostgreSQL 16+ candidate-image review and refusal of hardlinked files; old
14/15 builds excluded by test policy, not asserted universally vulnerable.
All database runtime, eviction and recovery tests must be native
experiments with disposable synthetic data. No live database commands
provided here.
