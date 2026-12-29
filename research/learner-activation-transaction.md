# Learner activation transport prototype

Successor of pure policy commit 458d504. Existing stock launcher, CLI,
state schema, credential helpers and default behavior are unchanged.
This is **not enabled** by a runtime flag. No real cluster has exercised
this code.

The new bounded transport uses the existing strict certificate-only
kubeconfig sanitizer, exact loopback server and CA, TLS 1.2+, no proxy or
redirect, bounded 5s requests / 35s transaction and finite response bodies.
The admin transport uses its private client cert; learner bearer transport
has no client certificate. Bootstrap uses a fixed five-object server-side
apply list without force, and fails closed on any error. A scoped 900-second
TokenRequest to the fixed namespace/account is followed by an actual
bearer-authenticated SelfSubjectReview, 11 exact positive/negative
SelfSubjectAccessReviews, and dry-run restricted control plus prohibited
hostPath/privileged/host PID/network/IPC/escalation pod specs. Positive dry-run
must succeed as a Pod; prohibited specs must yield real Kubernetes Status
Forbidden (403), not a generic API error. No probe creates a real pod.
Renewal skips apply but obtains a new token and repeats identity, access and
admission checks. Every failure returns no credential or expiry, never
admin fallback. Test transport mocks HTTP; real cluster acceptance pending.

## Blocker before live opt-in

The existing readinessGate commits ready before the CLI prints the
single exported admin config. Credential publication is a new external
effect; simply calling a function before or after commitReady is unsafe:
a cancel can win after a learner file was published, or ready can be
committed before a failing rename. Additionally both current public
kubeconfig command and kubectl path always use admin config. A live flag
must not be added until this entire transaction is reviewed.

Required exact integration:
1. Add strictly fresh opt-in learner state identity and private PSA
   config, verified with anchored existing data descriptors before launch.
   Pass only that config path to the *initial* API via the reviewed
   launcher argument; default launcher args remain identical.
2. Keep admin config owner-private for readiness and bootstrap; publish
   and use separate learner kubeconfig and client/cache root. Default
   commands in this explicit learner profile must not expose admin;
   require explicit trusted-admin opt-in for admin client/config, warn
   that local owner/administrator is trusted and policy can be changed.
   Reject profile mismatch and no fallback to admin. Existing stock
   remains unchanged.
3. Run activation under lifecycle lock using a factory calling
   newLearnerHTTP with the verified current admin config. Independently
   verify current generation, caps and API/Hello before and after.
   The fixed observed bearer credential identity and current API response
   are from trusted TLS transport, not JWT parsing. Test actual K3s
   TokenRequest audience, apply ordering and PodSecurity response.
4. Stage final learner credential and bound expiry/generation record in
   anchored owner-private mode0600 storage; no stdout, environment, argv or
   log token. Review one coherent atomic publication protocol (single
   envelope or verified generation/commit marker for paired files).
   Extend readiness gate to serialize cancellation/deadline with final
   publication and terminal transition under its existing mutex. Stage
   outside mutex, only a bounded commit operation inside it; recheck
   monotonic deadline and interrupt before ready. If publication/commit
   fails or cancel wins, remove only own staging/credential if confirmed,
   report cleanup uncertainty if not verified; no ready or exposed
   learner path. Do not stop unknown/foreign generation; use existing
   finishCheckFailure with actual ownership allowStop and launchedHere.
   No implicit deletion of administrator's Kubernetes objects on refresh.
5. Renewal is a fresh bounded token/identity/access/admission transaction
   under exact generation lock, above publication discipline, no expired
   token fallback. Cleanup down/purge must treat learner artifacts as
   distinct anchored files, and old issued tokens are bounded to 15m
   (no minted static Secret). Prevent wrong profile or stale token
   re-adoption. Ensure explicit admin mode truly separate from learner
   client argv/config/context and cache.

These are larger lifecycle/credential changes, not safe to smuggle into a
pure-policy branch. Require independent review of real integration and
deterministic cancellation/publication/rollback races plus real lab on both
pins before exposing a user-facing flag. Existing b06 trusted workload
limitations remain; this is not hostile administrator or multi-tenant
isolation.

