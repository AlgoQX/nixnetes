# Generation-scoped learner credential publication (research only)

Two non-wired Go files extend 138059b. The real CLI, admin credential
path, launcher, state schema and runtime remain unchanged.

The transaction stages a single standard learner kubeconfig with a private
extension binding expiry and a digest of the exact generation (root, name,
token, invocation and cgroup), not raw ownership tokens. Strictly typed
credential validation rejects admin credentials and alternate authentication
fields, then rebuilds JSON. The approved local loopback endpoint and CA,
learner namespace/identity and bounded bearer token are kept. The staged
file is random-name exclusive 0600 in an already anchored owned 0700
directory. Fsync before publication, verify its descriptor-derived inode.
Initial publication only: x86_64 Linux renameat2 RENAME_NOREPLACE, no
fallback if unavailable. Existing unrelated or unsafe destination is
refused. Read back generation, canonical format, expiry, inode-independent
private file mode/owner/single link and learner shape; reject expired or
wrong generation. Admin file is never touched.

The research-only readinessGate method uses its existing mutex/terminal
state. It checks deadline/interrupt/generation/expiry, validates stage,
performs no-replace rename, verifies own inode, syncs parent, rechecks
interrupt/deadline/expiry, and only then transitions readyCommitted.
If cancellation/expiry arrives after rename or rename/sync fails, no
ready; discard only the own matching inode and sync directory. Cleanup
uncertainty is explicit. Socket cancel linearizes under the existing
mutex. An uninterruptible local filesystem operation can delay completion;
this is not a guarantee of instant cancellation. Files are owner-private,
not hidden from the trusted host user. Actual generation ownership and
resource validation still must be called immediately before the operation
under existing lifecycle lock.

Offline tests exercise cancel before staging, after stage, during rename,
timeout during rename, wrong generation, expired config, failed rename,
occupied destination, permissions and admin file separation. None uses a
real token, Kubernetes API, or K3s process. No runtime activation claim.

## Remaining exact integration blocker

This is the single-file transaction primitive, not a user-facing profile.
Wire only once reviewed:
* Initial opt-in PSA config/arg, fresh learner state identity and distinct
  cache/client paths. Actual caller must use existing
  credentialDirectories(s, false) with verified recorded data marker/inode
  and root-wide lock, retaining directory descriptors through completion.
* Use exact real learnerActivate API transport and positive/negative
  admission checks, then stage. Validate same invocation/resource caps
  immediately before gate commit. On failure use existing
  finishCheckFailure(m,l,s,gate,endpoint.close,e,allowStop,launchedHere)
  only with exact generation/ownership allowStop; no speculative stop.
  On successful gate commit return learner path, never admin config.
  Add explicit trusted-admin escape hatch and distinct learner client
  accessor which revalidates current generation and short expiry every
  use. Readiness internal admin config remains private, no accidental
  admin fallback.
* Renewal not wired by this initial-only no-replace primitive. Existing
  credentials refuse replacement; a reviewed refresh transaction must
  compare the recorded old generation/inode, stage new bounded identity
  under the same lock, atomically replace only that owned credential,
  and preserve/refuse appropriately on failure/expiry. Never unlink old
  or expose admin merely because renewal failed; stop/recreate is a safe
  explicit fallback, not an automatic action. Add owner-bound cleanup
  on down/purge and stale stage handling without following links.
* Verify real both-pin API bootstrap and TokenRequest, actual admission,
  tenant limitations, exact cancellation/cleanup and host unchanged.
  No changes to stock code paths or public refs before independent review.

The existing trusted admin/workload and rootless shared-kernel threat
model remains. Neither this primitive nor PSA guarantees against a hostile
host user, privileged administrator, or kernel escape.

