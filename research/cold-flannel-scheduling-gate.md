# Cold Flannel scheduling gate (research only)

This opt-in prototype is **not** a boot-speed claim or a production networking
change. It is based on the d60409d runtime and keeps the default profile,
image set, resource caps, offline DNS and mount/network isolation unchanged.
The existing minimal profile excludes Traefik, ServiceLB, metrics-server,
local-storage, Helm controller and network-policy controller; this experiment
does not enable/disable anything further. Do not merge until independent
two-pin runtime testing succeeds.

## Why this might help

Both pinned K3s versions prepare a CNI config before the network backend is
ready. Kubelet starts after CRI; agent networking starts independently after
API readiness, then node registration and PodCIDR assignment. Flannel writes
its subnet environment atomically after its backend setup. A scheduled
CoreDNS pod can attempt CNI before that file exists and enter a retry loop.
The two-pin diagnostic observed this sequence and a recovery delay; no causal
speed improvement has yet been measured by this prototype.

Primary pinned source:

* [K3s 1.35.10 agent run](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/pkg/agent/run.go)
* [K3s 1.36.6 agent run](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/pkg/agent/run.go)
* [1.35.10 Flannel setup](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/pkg/agent/flannel/setup.go)
* [1.36.6 Flannel subnet writer](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/pkg/agent/flannel/flannel.go)
* [K3s 1.35.10 taint configuration](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/pkg/daemons/agent/agent.go#L238-L243)
* [K3s 1.36.6 taint configuration](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/pkg/daemons/agent/agent.go#L238-L243)
* [Actual K3s Kubernetes fork 1.35.10 node registration](https://github.com/k3s-io/kubernetes/blob/v1.35.10-k3s1/pkg/kubelet/kubelet_node_status.go)
* [Actual K3s Kubernetes fork 1.36.6 node registration](https://github.com/k3s-io/kubernetes/blob/v1.36.6-k3s1/pkg/kubelet/kubelet_node_status.go)
* [CoreDNS 1.35.10](https://github.com/k3s-io/k3s/blob/v1.35.10%2Bk3s1/manifests/coredns.yaml) /
  [1.36.6](https://github.com/k3s-io/k3s/blob/v1.36.6%2Bk3s1/manifests/coredns.yaml)
* [Host-gw v0.28.10 interface MTU](https://github.com/flannel-io/flannel/blob/v0.28.10/pkg/backend/hostgw/hostgw.go)

Kubelet includes configured taints in the **initial** Node object before
Create, so there is no separate untainted registration window on a genuinely
fresh node. CoreDNS's bundled tolerations do not accept the custom
NoSchedule taint. Flannel doesn't require a Ready node; waiting for a Ready
workload before releasing would defeat the purpose. Existing nodes do not
reapply registration-only taints. Directly bound pods, wildcard tolerations,
admission changes, hostile privileged workloads and warm restart are outside
this deliberately narrow gate.

## Prototype

Use the opt-in up flag `--experimental-cold-flannel-gate` on a unique,
empty private cluster and pinned v1-35 or v1-36 build. All reuse of its
persisted state is refused, even without the flag. After inspection,
explicit down --purge is required before creating again. Default up passes
the original launcher args and runs no watcher or patch.

* The fresh private runtime proof in the existing inner launcher runs first.
  A bounded helper (up to 1500 polls, 300 seconds of sleep) in that exact
  namespace observes only the newly generated Flannel file, checks canonical
  path, actual open descriptor mount ID, inode, ownership, regular-file
  mode/links and size, and obtains the dummy interface's MTU. It publishes
  a mode-0600 atomic nonce-bound observation in the private managed data.
  It never creates or executes subnet.env. Namespace separation and fresh
  mount are checked again before observing. This relies on trusted
  launcher/K3s and the existing no-concurrent-same-user-mutation threat
  model; it is not a signature or a privileged-workload security boundary.
* The parent under lifecycle lock anchors the private data file,
  validates nonce, exact IPv4 10.42.0.0/16 network, /24 allocated first
  usable address, interface MTU and true masquerade metadata. It uses the
  validated cluster kubeconfig with the pinned client to read the actual
  NodeList, requiring one node with expected name, UID, resourceVersion,
  matching allocation and exactly one own taint. Node Ready is not required.
* A single JSON Patch tests UID, resourceVersion, PodCIDR and exact taint
  entry before removing only that entry. No wildcards. A conflict or
  ambiguous mutation result fails closed and uses the existing owned
  invocation cleanup; no automatic second patch. Unit identity and
  finite resource caps are checked before and after patch. The returned
  node confirms removal. Persist release confirmation before the original
  API/Node/rollout/Hello readiness gate. A stopped/incomplete experimental
  generation is never restarted or auto-untainted.
* The metadata file is a readiness ordering observation, not proof that
  packet routing, Service DNS, NetworkPolicy or pod application correctness
  works. No assertion that a scheduler requeue is faster than kubelet retry.

## Required independent A/B experiment before promotion

Test at minimum three matched empty-state runs per pin per arm (original
d60409d profile vs prototype flag), identical hardware, CPU/RAM/PID/swap
caps, image inventory, no warm mutable DB/image store or warmed sandbox.
Separate image acquisition from runtime and preserve every failed attempt.
Use private disposable compute only; no host-global changes or runtime VM
dependency. Compare all timing markers and end-to-end Hello, and separately
record: node object creation with taint in the first observed event,
PodCIDR allocation, actual fresh subnet.env publication, CAS success,
CoreDNS first binding, first successful pod sandbox, CoreDNS readiness,
pod-to-pod / ClusterIP HTTP, cluster-local DNS A record, and localhost
Hello body. Assert no missing-subnet FailedCreatePodSandBox event in each
successful research run. Preserve full original control profile, no public
speed target claim unless all complete acceptance evidence supports it.

Repeat positive host/LAN/socket canaries (reachable in control environment)
and blocked inside pod, no external network, private /run/proc aliases,
CPU/memory/swap/pids caps, cancellation during watcher/API/patch, force
kill and explicit purge/recreate, unchanged host home/state and zero leaked
resources. Inject missing, stale nonce, malformed, wrong CIDR/MTU/masq,
foreign mount/PID, linked marker and conflict or response failure. Verify
no taint removal without the exact valid checks and no ready claim.
A crash may leave a taint in retained private state: reject reuse and
require explicit inspection and purge, never silently clear it. Test
ordinary profile behavior unchanged. Record failures and scope; an empty
runtime state benchmark does not establish download-to-ready time.

Static/unit/localhost synthetic tests exercise parser, exact CAS
construction, pinned-client transport, conflict, stale/missing/linked
marker and refused existing state. They do **not** exercise Linux
namespace proof for the new watcher, K3s admission, actual scheduling,
flannel readiness or full boot. Those are mandatory lab gates.
