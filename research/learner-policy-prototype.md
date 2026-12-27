# Restricted learner policy — non-wired prototype

This research branch is based on exact b06f1d9. It changes no launcher,
runtime configuration, default CLI behavior, credentials, Kubernetes
installation or source baseline. Pure Go builders are fixture-tested only.
**Do not describe existing stock clusters as restricted or hostile-workload
isolated.** Both pinned stock cold starts observed, but broader lifecycle
and security gate is still pending. Existing admin mode is unchanged.

## Observable design

- Exact pin-specific initial PodSecurityAdmission configuration
  (`apiserver.config.k8s.io/v1`, `PodSecurity`, defaults enforce/audit/warn
  restricted at v1.35 or v1.36; unknown K3s pin refuses). Initial API
  startup arg `--kube-apiserver-arg=admission-control-config-file=<verified
  owned private file>` is required in future integration. Do not rely on a
  late namespace label. Only the trusted kube-system bootstrap namespace
  is exempt; no user, controller identity, RuntimeClass or learner
  exemption. Pinned CoreDNS uses NET_BIND_SERVICE and drop-all but does not
  explicitly set all Restricted fields.
- One fixed learner namespace, labeled restricted for all three modes;
  namespace-only Role and RoleBinding to the fixed learner ServiceAccount.
  Default and learner SA have automount false. No wildcard, cluster roles,
  namespaces/labels, RBAC, nodes/proxy, token creation/impersonation,
  secrets, exec/attach, admission settings, privileged bootstrap access.
  Basic pods, deployments/replicasets/scale, services, configmaps and
  read-only logs/events supported. Cluster discovery may be granted by
  Kubernetes built-in authenticated discovery roles; not administrative
  permission. No arbitrary other service accounts or secrets may exist
  inside the learner namespace: pod creators may mount namespace-local
  data even without direct Secret GET, and can override automount in their
  own pod. No separate tenant or secret isolation claim.
- Research credential-envelope builder accepts only a validated loopback
  cluster CA/endpoint, a bounded short-lived token (planned 15 minutes,
  maximum accepted remaining lifetime 16 minutes) and exact reviewed
  authenticated identity: system:serviceaccount:nixnetes-learner:learner,
  exactly the two expected serviceaccount groups and system:authenticated.
  Rebuild a separate kubeconfig containing only that token, exact namespace
  and approved CA/endpoint; never carry admin key/certificate, exec plugin
  or TLS override. Input token/identity must be supplied by real trusted
  API calls; string shape/expiry checks are NOT authentication.

## Why no live flag yet

Current b06 readiness, kubeconfig and kubectl paths share the reconstructed
admin certificate config. Merely generating policy files or adding an
option would expose that same admin identity behind a misleading learner
label, or start a partially configured cluster. This prototype deliberately
has no runtime caller. Existing default behavior is byte-for-byte unchanged
in runtime source. Explicit opt-in and live credentials require independent
review of their own lifecycle changes.

Proposed subsequent opt-in: `up --experimental-learner` on strictly fresh
owned state, pinned profile identity, policy file created atomically in
anchored private data before any launch. Pass the verified fixed config
to the initial K3s API, then use the private, existing admin transport
under root-wide lifecycle lock to apply/verify exact manifest and confirm
the learner namespace/RBAC/PodSecurity behavior. Issue a bounded
TokenRequest to exactly the fixed ServiceAccount (15 min, actual pinned
API audience verified; no persisted static SA token Secret). Independently
perform authenticated SelfSubjectReview through pinned existing endpoint
CA, confirm exact identity and negative authorization/admission checks.
Only then atomically publish a separate anchored mode-0600 learner config,
separate client/cache context and readiness result. Refresh via same
trusted, bounded internal issuance and generation checking, never
output token in CLI/debug logs/process arguments, never silently use
expired token or fall back to admin. Existing admin credentials remain
private for health/management; expose admin kubeconfig or kubectl only
through explicit `--trusted-admin` option with an unambiguous warning.
A local owner can intentionally read its private admin files: not a
security boundary against malicious same-user/admin. No profile reuse,
cross-adoption or accidental admin config from a learner command. Add
actual tests against CLI override flags/config/env as well as RBAC.

This is not a multi-tenant security product. Restricted Pod Security blocks
hostPath, privileged/host namespaces, unsafe capabilities and escalation;
it does not sandbox arbitrary Linux kernel exploits or hostile manifests
with admin access. RootlessKit shares the kernel; namespace-root can
unmount masks, and broad host-root/hostPath or cluster-admin access is
trusted escape-hatch behavior. No public egress or general filesystem
claim. Private /tmp and /var mounts are separate research.

## Required real acceptance before use

- Both pinned K3s boot with exact initial admission config and genuine
  CoreDNS + ordinary non-root Hello pod, actual DNS and HTTP.
- Verify positive create/get/deploy/log, negative cluster-wide permissions,
  namespace label and policy change, kube-system, RBAC create/bind/escalate,
  node/proxy, tokens/secret retrieval and impersonation. Attempt hostile
  pod specs as learner and confirm admission rejects hostPath (including
  read-only), privileged, hostPID/network/IPC, escalation, inappropriate
  capabilities and policy-breaking init/ephemeral containers and workload
  controllers. Allowed system bootstrap remains scoped to trusted admin.
- Actual short-lived token identity and expiry, failed/revoked/expired
  credential, interrupted bootstrap, no config publication before success,
  scoped refresh and cancellation, no admin fallback or leaked token.
- Existing stock default behavior, exact lifecycle/cgroup limits and
  canonical IPC controls unchanged. All failures preserve existing owned
  generation cleanup. Measure additional cold overhead; no speed claim.

## Sources

[K3s hardening guide](https://docs.k3s.io/security/hardening-guide);
[Kubernetes built-in PSA setup](https://kubernetes.io/docs/tasks/configure-pod-container/enforce-standards-admission-controller/);
[Pod Security Standards](https://kubernetes.io/docs/concepts/security/pod-security-standards/);
[RBAC good practices](https://kubernetes.io/docs/concepts/security/rbac-good-practices/);
[pinned CoreDNS 1.35.10](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/manifests/coredns.yaml)
and [1.36.6](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/manifests/coredns.yaml).

