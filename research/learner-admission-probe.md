# Reproduced learner admission dry-run correction

The independent lab reported both actual pinned API servers rejecting
the prior privileged negative probe with HTTP 422 Invalid: ordinary
Pod validation forbids privileged:true with allowPrivilegeEscalation:false.
Omitting allowPrivilegeEscalation only in that *server-side dry-run*
negative probe produced HTTP 403 PodSecurity refusal, followed by
3/3 activation transactions per pin in the isolated lab. That was a
diagnostic correction, not a verified full boot of this exact commit.

This local successor makes only that negative probe syntactically
valid. It preserves the positive Restricted control, explicit
dryRun=All, bearer-only identity, all existing access checks, every
other negative probe, timeouts, activation transaction and failure
cleanup. No permissions, namespace labels, exemptions or deployment
specifications are loosened. No real privileged workload is created.

A generic Forbidden or invalid spec is not evidence of enforced PSA.
Require existing typed HTTP403/v1 Status/Forbidden/code403 and the
exact canonical PodSecurity enforcement message prefix for the fixed probe name and runtime-derived Restricted policy version, with nonempty violation suffix. Both pinned API responses independently confirmed this prefix. The privileged probe also requires the observed privileged violation marker in the suffix, distinguishing the actual privileged rule from an escalation-omission-only refusal. The exact Kubernetes
v0.35.10 and v0.36.6 upstream admission implementation forms an
explicit rejection message in EvaluatePod; apimachinery NewForbidden
adds the resource forbidden prefix. This check distinguishes ordinary
RBAC denial, warnings and Invalid from the known trusted pinned API
server enforcement result; it does not authenticate arbitrary admission
webhook messages or defend against a compromised/hostile administrator.
Do not print raw response text. Errors use fixed local phase names or
probe mode + numeric HTTP status + fixed category. Final publication
remains fail closed.

Primary source:
- https://github.com/kubernetes/pod-security-admission/blob/v0.35.10/policy/check_privileged.go#L51-L69
- https://github.com/kubernetes/pod-security-admission/blob/v0.36.6/policy/check_privileged.go#L51-L69
- https://github.com/kubernetes/pod-security-admission/blob/v0.35.10/admission/admission.go#L442-L450
- https://github.com/kubernetes/pod-security-admission/blob/v0.36.6/admission/admission.go#L442-L450
- https://github.com/kubernetes/apimachinery/blob/v0.35.10/pkg/api/errors/errors.go#L193-L212

Mock tests inspect the actual request body, verify only the privileged
probe omits the conflicting key, and reject 422, generic RBAC403 and
warning text, wrong name/version, embedded marker, empty violation and escalation-only privileged rejection while preserving credential nondisclosure. Both supported pins are covered by positive mocked activation. An unrelated state-fixture mode is explicitly set with chmod to avoid a false rejection expectation under the CLI umask077; production state behavior is unchanged. Exact two-pin
real runtime acceptance remains mandatory before promoting this branch.
