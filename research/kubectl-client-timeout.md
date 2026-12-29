# Provisional user kubectl timeout separation

Independent native report on earlier 941c baseline described an ordinary
`kubectl apply` request timing out under Kubernetes 1.36.6's fixed 5-second
client setting. This is **not** an independently reproduced native failure.
Exact 07a560f source confirms static reason: stock `clientArgs`, learner
`learnerClientArgs` both forced 5s, and `validateKubectlArgs` refuses a
downstream timeout override. Internal readiness probes need that short
setting; it should not dictate normal user operations.

Proposed new wrapper options on **kubectl only**, before `--`:

```text
nixnetes kubectl --name learner --request-timeout=60s --operation-timeout=3m -- apply -f manifest.yaml
```

Defaults: 30s per API request, 180s total **pinned client process** wall time,
configurable request 1s–120s and operation 1s–10m, request <= operation.
Zero/negative/overlimit/invalid values refused. Successful operations do not
wait for the cap. Existing bounded state/identity checks precede subprocess;
this is not a guarantee that arbitrary filesystem stalls or host scheduler
delays are bounded by its process deadline. Existing `up --timeout` readiness
budget, `down --timeout`, preflight, internal 5s request flag and status
readiness checks are unchanged. Kubernetes wait/rollout subcommand-specific
`--timeout` is still distinct. A long watch/stream/exec under trusted stock
now has the finite process cap; choose an explicit allowed cap or consciously
use separately exported config outside wrapper guarantees.

Stock and learner use their same exact owner-validated pinned kubectl and
private config/cache/environment. The wrapper constructs one bounded
`--request-timeout` instead of accepting arbitrary raw flags. Raw timeout
and underscore variants after `--` remain denied, as do server/credential/
context/cache/plugin/identity overrides. Invalid wrapper flag diagnostics
are fixed and do not echo user-supplied values. No additional token grants,
admin fallback, namespace changes, TLS bypass or privilege relaxation.

Ordinary kubectl process now observes Ctrl-C/SIGTERM and a finite context
deadline, with earlier validated learner-local cutoff if applicable (derived
from current server-reported timestamp under existing wall-clock assumptions).
The cutoff is not a server-side bearer revocation promise: copied tokens,
time skew/cache and in-flight requests are outside this local process cap.
Retain inherited root lifecycle flock, Pdeathsig and locked OS thread through
Start/Wait; no shell, no new process group, no broad kill, no retry. Bound I/O
drain; direct client reaped before release. Timeout after start/cancel means
the server mutation could have committed; report uncertainty and inspect
exact owned resources before retry. No automatic rollback/purge/false success.
Ordinary kubectl's stdout/stderr remain the user's console output (never
recorded by this wrapper); wrapper-generated errors do not embed that output,
args, manifest or credentials. Individual request timeout may surface as
ordinary nonzero kubectl exit; don't guess failure category from arbitrary
stderr. The direct client wall limit is reported separately.

Official references: [kubectl apply flags](https://kubernetes.io/docs/reference/kubectl/generated/kubectl_apply/),
[kubectl global flags](https://kubernetes.io/docs/reference/kubectl/kubectl/),
[Go exec CommandContext and WaitDelay](https://pkg.go.dev/os/exec).
Exact K3s fork client-go config
[1.35.10](https://github.com/k3s-io/kubernetes/blob/v1.35.10-k3s1/staging/src/k8s.io/client-go/tools/clientcmd/client_config.go)
and [1.36.6](https://github.com/k3s-io/kubernetes/blob/v1.36.6-k3s1/staging/src/k8s.io/client-go/tools/clientcmd/client_config.go)
map the parsed timeout to rest client config. Per-request and operation caps
are separate.

## Native gate, not yet run

On both exact pins in separately authorized disposable rootless labs,
reproduce original ordinary apply timeout if possible with sanitized version,
elapsed and diagnostic; do not invent latency or use real workloads.
Confirm new default applies reviewed synthetic learner/stock manifest and
exact resulting owner/resource UID without privileges, explicit 60s
request override works when a verified delayed request takes longer than
5s, bounded deliberately slow response fails, canceled apply is nonzero
and produces uncertain outcome (inspect actual resource before any retry).
No duplicate mutations. Test exact permission/admission/identity negatives,
no direct raw overrides, learner local cutoff before/during command without
renewal/admin fallback, normal readiness 5s unchanged and old config/
lock/Pdeathsig/busy-down contracts. Measure actual user request duration
separately from cold boot. Existing lab source result merely motivated the
change; native success of this provisional candidate remains open.
