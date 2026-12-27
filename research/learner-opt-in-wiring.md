# Explicit learner activation wiring (experimental review)

This local candidate wires the previously non-wired policy, API and
credential transaction into existing exact-generation readiness/cleanup.
**No actual cluster has been tested. Do not merge or advertise as safe
runtime until independently reviewed and both pinned K3s lab gates pass.**

Stock schema 4 remains unchanged. Experimental learner state uses schema
5 plus an explicit learner flag: an older CLI rejects that state rather
than silently exposing its admin kubeconfig. Use the exact candidate for
status/down/purge. Initial-only; no restart, adoption, renewal or profile
switch of retained learner state. Once its short-lived token expires, the
normal learner command refuses at its local cutoff; workload and retained
state stay intact. Renewal/restart remain unsupported, so use a separate
fresh name if needed. Purge explicitly deletes data; it is not expiry
recovery. Trusted-admin remains explicit; no silent admin fallback. The
server-reported nominal timestamp is not a guaranteed bearer cutoff. See
[learner expiry and renewal research](learner-expiry-renewal.md).

Proposed lab invocation (only after independent review):
`nix run .#v1-35 -- up --experimental-learner --name learner`
(or v1-36). Same stock resource limits and all existing isolation checks.
The initial API arg receives the private generated PSA configuration only
when the exact optional launcher learner flag is passed. No changes to
stock launcher argument count. Missing, linked or wrong-mode policy file
fails before inner network mutation.

The private admin config remains necessary for readiness and trusted
bootstrap. Normal learner kubeconfig and kubectl paths use separate
anchored learner config, private cache/home, exact generation+expiry
verification; no alternate identity/namespace overrides. Explicit
`kubectl --trusted-admin -- ...` and `kubeconfig --trusted-admin` use the
owner's admin credentials and warn. The local owner can always deliberately
inspect their private admin files; this is not security against that user.
Stock commands remain admin by default; trusted-admin flag only applies
to learner clusters.

After actual stock API/Node/Hello and exact owned cap checks, learner
activation runs with trusted initial PSA/owned admin config, bounded
TokenRequest, bearer SelfSubjectReview, SSAR and dry-run admission probes,
then stages separate learner credential. Recheck exact owned unit and
resource caps before gate commit. Atomic no-replace publication with
deadline/cancel under the existing mutex; failures use existing exact
owned-generation finishCheckFailure / allowStop policy. Unknown or
untestable ownership retains state rather than stopping an unrelated
unit. Explicit down handles bounded anchored learner/stage cleanup;
no new privileged operations. Cancellation after ready is a normal
explicit down, not implicit deletion. No token/credential printed.

Independent P0 review corrections: duplicate same staged commit after
ready is idempotent and cannot delete committed credential; other terminal
attempts refuse without disposing of a committed file. Strict recursive
JSON duplicate rejection, exact key spellings and reconstruction solely
from checked typed fields; published extension keys also checked. This
prevents case-insensitive decoder aliases/duplicate ambiguous config from
being retained.

Required full real acceptance: both pins actual initial PSA bootstrap and
CoreDNS exempt namespace, restricted Hello and positive learner deployment,
actual negative permission/admission probes, API identity, usable token
kubeconfig extension parsing, expiration, no admin fallback, trusted admin
warning, canceled boot and exact scoped down/purge, stock unchanged.
Namespace-scoped learner permissions are not hostile multi-tenant
isolation: no admin secrets or privileged ServiceAccounts may occupy the
learner namespace, pod creators may mount namespace-local data, own pods
can override automount, and Services can expose traffic within the cluster.
No blanket privileged/hostPath or hostile host-admin guarantee. Record
actual runtime acceptance and failures, not synthetic results as runtime
proof.

