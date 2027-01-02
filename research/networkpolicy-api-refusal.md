# Fail-closed unsupported NetworkPolicy API (candidate, native acceptance verified on both pins)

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
direct authenticated API transport; no proxy listener. Write probes
default to dryRun=All; non-dry-run POST/DELETE probes are permitted only
against a fresh disposable exact generation with fixed synthetic names on
the offline base network, where a regressed refusal gate cannot affect
live traffic: a synthetic object created by a regressed POST is removed by
the following DELETE probe, and the disposable cluster is purged after
acceptance. No mutation of a live or shared cluster. Scope the checks to
fresh disposable exact generation, not existing clusters that may still
have stored policies or old server config. Never assume old binaries or
prior cluster generations apply this gate.

## Native acceptance evidence (2027-01-02)

Executed on the isolated Linux lab host (Ubuntu 26.04.1 LTS, x86_64, Nix
2.36.1) against repo commit `38b547b` (development). Each check ran on a
fresh disposable state directory (`mktemp`), with per-profile isolated
loopback ports, fixed synthetic names (`nixnetes-probe-np`,
`nixnetes-probe-ing`), and no controller enabled and no host iptables
change, per the constraints above. Raw logs and harness scripts are
retained on the lab host under `~/nixnetes-lab/evidence/`
(`verify-np3.sh`, `verify-np-learner.sh`, and their logs).

Stock profile, both pins (`v1.36.6+k3s1` up in 25s, `v1.35.10+k3s1` up in
22s), identical results:

| Check | Result |
|---|---|
| Discovery: `networkpolicies` as resource name | absent |
| Discovery: `ingresses` (positive control) | present |
| Ingress control GET (registered route, absent object) | HTTP 404 (route alive) |
| Direct authenticated GET list + GET one (pinned kubectl `get --raw`) | server-side `NotFound` |
| `POST /apis/networking.k8s.io/v1/networkpolicies?dryRun=All` | HTTP 404 `kind=Status reason=NotFound` |
| `POST .../namespaces/default/networkpolicies?dryRun=All` | HTTP 404 `kind=Status reason=NotFound` |
| `PUT .../namespaces/default/networkpolicies/nixnetes-probe-np?dryRun=All` | HTTP 404 `kind=Status reason=NotFound` |
| `PATCH .../namespaces/default/networkpolicies/nixnetes-probe-np?dryRun=All` | HTTP 404 `kind=Status reason=NotFound` |
| `POST` / `DELETE` without dry-run | HTTP 404 `kind=Status reason=NotFound` |
| Cluster-added host listeners (LC_ALL=C baseline diff) | loopback only (API + demo ports); no non-loopback addition |

Write-verb refusals were measured with direct authenticated HTTPS transport
(client certificate extracted from the private `kubeconfig.json`, which
never left the host), because pinned kubectl's client-side discovery
short-circuits unregistered resources with a client-side "resource mapping
not found" error before any request is sent; that client error is not
server-side evidence. Every verb returned `404 Status NotFound`, and the
Ingress control confirms the networking/v1 group itself is intact.

An object-specific 404 alone is not proof that storage is unregistered: the
Ingress control shows a registered route with no object also returns 404 for
GET one. The unambiguous evidence is the combination — collection-level LIST
returns 404 for NetworkPolicy (a registered collection with no objects
returns `200` with an empty item list, which the intact Ingress route would
show), together with discovery absence of the resource name.

The non-dry-run `POST`/`DELETE` row is deliberate: dry-run-only probes could
pass even if a regressed gate handled non-dry-run writes differently. They
are safe only under the contract above — fresh disposable generation, fixed
synthetic name, offline base network, DELETE probe cleanup, and purge of the
disposable cluster after acceptance — so a regressed gate leaves at most a
synthetic object in a datastore that is then destroyed, never a policy
affecting live traffic.

Learner profile, discovery-only per the clause above, both pins
(`--experimental-learner`, fresh disposable state directories under `$HOME`
after the learner guard rejected `/tmp`): `ingresses` present,
`networkpolicies` absent as a resource name. No write-verb check is claimed
for learner credentials, since an RBAC denial would not distinguish a
missing API from an ineffective policy.

Both pins now satisfy the mandatory acceptance list: direct authenticated
GET/list, POST dryRun=All, PUT dryRun=All, PATCH dryRun=All, discovery
absence, and Ingress discovery positive control.

No claim of inter-pod ingress/egress filtering or practical NetworkPolicy
teaching is allowed until an independently reviewed isolated enforcement
profile and positive/negative traffic tests exist. The base networking
is intentionally offline; this is not a multi-tenant or hostile-workload
boundary. Unsupported APIs must be presented as unavailable; they must
not appear to succeed silently. Native acceptance on both pins is complete;
stable release remains blocked by the remaining release gates (see
RELEASING.md).
