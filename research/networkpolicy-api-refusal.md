# Fail-closed unsupported NetworkPolicy API (candidate, native acceptance in progress)

The isolated stock and learner launchers intentionally disable the K3s
network-policy controller. Keeping the NetworkPolicy API available in
that configuration can falsely imply that a manifest actually isolates
traffic. Kubernetes states that creating a NetworkPolicy has no effect
without a supporting implementation; see the [official NetworkPolicy
documentation](https://kubernetes.io/docs/concepts/services-networking/network-policies/).
K3s's [networking documentation](https://docs.k3s.io/networking/networking-services)
identifies the embedded kube-router network-policy controller and its
iptables side effects. Do not enable a controller or modify host iptables
to make the test pass.

The candidate leaves --disable-network-policy in place and adds a
specific API resource toggle to the isolated K3s apiserver invocation:

    --kube-apiserver-arg=runtime-config=networking.k8s.io/v1/networkpolicies=false

This is intended to remove only NetworkPolicy REST storage/routes, not
the entire networking/v1 group, and not to alter the network topology,
the CNI, firewall or user namespace. Both selected upstream
[1.35.10 resource config parser](https://github.com/kubernetes/kubernetes/blob/v1.35.10/staging/src/k8s.io/apiserver/pkg/server/resourceconfig/helpers.go)
and [1.36.6 resource config parser](https://github.com/kubernetes/kubernetes/blob/v1.36.6/staging/src/k8s.io/apiserver/pkg/server/resourceconfig/helpers.go)
explicitly interpret the three-component resource key and apply resource
preferences after version preferences. The exact K3s builds still require
native proof; this is not a guarantee based on the docs alone.

The separate proposed native workload harness, before namespace/Secret/Pod
creation, positively reads the networking/v1 discovery list, requires
Ingress discovery to remain intact, and requires NetworkPolicy missing as
resource name and kind. Stock, after verified trusted admin authentication,
also requires that direct list-route GET and create/update dry-run requests
be refused with a pinned kubectl Kubernetes NotFound result; success,
Forbidden, transport failure, malformed output or ambiguous status are
not evidence. Learner discovery checks only, because an RBAC denial would
not distinguish missing API from ineffective policy. Resource disablement
is intended to reject all verbs; eventual both-pin native acceptance
must independently confirm direct authenticated GET/list, POST
dryRun=All, PUT dryRun=All, PATCH dryRun=All, discovery absence,
and Ingress discovery positive control. Use fixed synthetic names and
direct authenticated read-only/dry-run API transport; no proxy listener
or actual policy mutation. Scope the checks to fresh disposable exact
generation, not existing clusters that may still have stored policies or
old server config. Never assume old binaries or prior cluster generations
apply this gate.

No claim of inter-pod ingress/egress filtering or practical NetworkPolicy
teaching is allowed until an independently reviewed isolated enforcement
profile and positive/negative traffic tests exist. The base networking
is intentionally offline; this is not a multi-tenant or hostile-workload
boundary. Unsupported APIs must be presented as unavailable; they must
not appear to succeed silently. Stable release remains blocked by native
acceptance on both pins.
