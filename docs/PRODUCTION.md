# Production guide

Scope: what "production" means for Nixnetes v1.0.0, the host prerequisites it
requires, how to verify a deployment host, and the supported operational
workflows. Read [THREAT_MODEL.md](THREAT_MODEL.md) alongside this document.

## Scope and guarantees

Nixnetes is a **single-node, rootless, version-pinned local Kubernetes** for
trusted local development, learning, and controlled benchmark workloads.

It is designed to:

- run K3s without root, inside RootlessKit user/mount/network/PID/cgroup/UTS/IPC
  namespaces under a bounded `systemd --user` unit;
- expose the API server and demo **loopback-only** (`127.0.0.1:16443`,
  `127.0.0.1:18080` by default);
- bound cluster RAM, CPU, PID, and pod budgets through delegated cgroup v2
  controllers;
- pin the Kubernetes control plane to exact reviewed builds (`v1.35.10+k3s1`,
  `v1.36.6+k3s1`) with a matching pinned `kubectl`.

It is **not** designed to be:

- a multi-tenant or hostile-workload security boundary — rootless containers
  share the host kernel, and the threat model explicitly trusts the host user
  and workloads (see [THREAT_MODEL.md](THREAT_MODEL.md) "Out of scope");
- a production HA Kubernetes distribution — there is no control-plane
  replication, no node pooling, and no external load balancing;
- a general-purpose cluster distribution — `traefik`, `servicelb`,
  `metrics-server`, and `helm-controller` are disabled, and the
  NetworkPolicy API is removed so unsupported features fail closed instead of
  silently doing nothing (see
  [research/networkpolicy-api-refusal.md](../research/networkpolicy-api-refusal.md)).

Treat Nixnetes as a reproducible lab/runtime for trusted local workloads. For
multi-tenant production Kubernetes, use a distribution whose trust boundary
matches your threat model.

## Host prerequisites

- `x86_64` Linux with `systemd --user` and a running user manager (`linger`
  is recommended so the cluster survives logout):
  `loginctl enable-linger $USER`.
- Nix with flakes enabled.
- cgroup v2 unified hierarchy with **`cpu`, `memory`, `pids`, and `cpuset`
  delegated to the user slice** (see verification below and the drop-in fix in
  Troubleshooting).
- Unprivileged user namespaces enabled
  (`sysctl user.max_user_namespaces` > 0) and `newuidmap`/`newgidmap` present
  with a subordinate-ID range for your user in `/etc/subuid` and `/etc/subgid`
  (see Troubleshooting).
- `overlayfs` support for the native snapshotter (no FUSE required).

`nixnetes doctor` checks all of the above without changing system settings.
Run it first on any candidate host.

## Verifying host readiness

```bash
# 1. Doctor must pass before any cluster is started.
nix run .#v1-36 -- doctor

# 2. Confirm cgroup v2 delegation to your user manager. The authoritative
#    check is doctor's delegation probe (it also verifies the manager can
#    delegate controllers onward via subtree_control, which a read cannot);
#    this coarse pre-check reads what the parent delegated to the manager:
CG=$(systemctl show "user@$(id -u).service" -p ControlGroup --value)
cat "/sys/fs/cgroup$CG/cgroup.controllers"
# Must list: cpuset cpu memory pids. Do not check
# /sys/fs/cgroup/cgroup.controllers instead — that file lists the host's
# kernel-exposed controllers and says nothing about what your user manager
# actually receives.

# 3. Confirm subordinate IDs exist for your user:
grep "^$(id -un):" /etc/subuid /etc/subgid
```

After `up`, confirm the API and demo are loopback-only:

```bash
nix run .#v1-36 -- up
nix run .#v1-36 -- status
# Exits 0 only when both ports are loopback-only listeners: any wildcard
# bind (0.0.0.0/[::]) or missing port fails the readiness check.
ss -ltn | awk '$4 ~ /:(16443|18080)$/ { if ($4 !~ /^127\.0\.0\.1:/) bad=1; seen[$4]=1 } END { exit bad || !seen["127.0.0.1:16443"] || !seen["127.0.0.1:18080"] }' \
  && echo 'readiness listeners: OK' || echo 'readiness listeners: FAIL'
```

## Troubleshooting: message → cause → fix

`nixnetes doctor` (and the outer launch preflight) fail closed with a fixed
message and no remediation hint. The table maps the real messages observed on
a clean Ubuntu 26.04.1 host to their cause and exact fix. None of the fixes
touch global Kubernetes configuration; all are scoped to your user session.

| Observed message | Cause | Fix |
|---|---|---|
| `unsupported host: missing delegated controller: cpuset; no cluster created` | The systemd user manager delegates only `cpu memory pids io` by default; `cpuset` must be added for the rootless cgroup layout Nixnetes relies on. | Add a user-scoped drop-in, then restart the user manager and re-login (or `systemctl restart user@$(id -u).service`): |
| `unsupported host: ... newuidmap/newgidmap ...` or subordinate-ID range errors | No `/etc/subuid`/`/etc/subgid` range exists for the user, so `newuidmap`/`newgidmap` cannot map UIDs/GIDs for the RootlessKit user namespace. | An administrator allocates a free 65536-wide range for the user, e.g. append `$(id -un):<start>:65536` to `/etc/subuid` and `/etc/subgid` (ranges must not overlap; `grep :<start>: /etc/subuid /etc/subgid` to check), then re-run `doctor`. |
| `learner state must be outside private /run, /tmp and /var` | `--experimental-learner` refuses state directories under `/run`, `/tmp`, or `/var` (learner credentials must not live in world-writable or private-runtime paths). | Point `--state-dir` (or the default `~/.local/state/nixnetes`) outside those trees, e.g. an absolute path under `$HOME`. |

cpuset drop-in (fix for the first row), scoped to the current user's manager
only — a system-wide `/etc/systemd/system/user@.service.d/` drop-in would
change the delegation of every user manager on the host:

```bash
sudo mkdir -p "/etc/systemd/system/user@$(id -u).service.d"
printf '[Service]\nDelegate=cpuset cpu memory pids io\n' \
  | sudo tee "/etc/systemd/system/user@$(id -u).service.d/delegate-cpuset.conf"
sudo systemctl daemon-reload
sudo systemctl restart "user@$(id -u).service"
# log out and back in (or: loginctl kill-user $USER && loginctl enable-linger $USER)
```

subuid/subgid allocation (fix for the second row) is an administrator action
and is intentionally not automated: Nixnetes never modifies global identity
mappings.

## Operational workflows

- **Start/stop:** `nixnetes up` / `nixnetes down`. `down` retains state and
  persistent volumes; `down --purge` deletes all cluster-managed data.
- **Credentials:** `nixnetes kubeconfig` prints the path to the private
  certificate-only `kubeconfig.json` (JSON, not YAML; no exec plugins, no
  arbitrary endpoints). The file is owner-only; treat it like an SSH key.
  `--trusted-admin` is only valid with `--experimental-learner`.
- **Images:** `nixnetes import <archive>` loads a local OCI/Docker tarball
  into the running cluster's containerd; there is no registry pull path by
  default.
- **Resource budgets:** defaults are `2048 MiB` RAM, `2` cores, `TasksMax=2048`,
  `pod-max-pids=128`, `max-pods=10`. These flags configure the whole cluster
  run, not individual workloads: raise them per cluster (per `up` invocation)
  with `--memory`, `--cores`, `--tasks-max`, `--pod-max-pids`, `--max-pods`.
  The defaults are conservative admission arithmetic, not measured capacity.
  Per-workload sizing is separate: set Kubernetes resource requests/limits in
  the workload's own pod manifests.
- **State:** one state directory per cluster (`--state-dir`, default under
  `~/.local/state/nixnetes`). Keep state directories on local disk; they hold
  the control-plane database, containerd snapshotter, and PVs.

## Backup and recovery

- `down` → `up` reattaches to retained state and PVs on the same host and
  path; this is the tested restart path.
- **A copied state directory is not a restorable backup in v1.0.0.** The
  state records the data directory's device/inode identity and subordinate
  mapping digest, and `up` fail-closed refuses a moved or copied state
  directory (`managed data inode/device identity changed; retain state for
  inspection`). This anti-substitution guard has no automatic rebind, so a
  state-directory copy is an offline forensic artifact only, not a recovery
  procedure.
- The supported durability primitive is workload-level export: for
  PostgreSQL under `--experimental-persistent`, use the workload's own tools
  (`pg_dump`/`pg_restore`, WAL archiving) to a destination outside the state
  directory, and verify checksums after restore into a fresh cluster.
  Nixnetes contributes the `flock(2)` single-writer fence, not the backup.

There is no built-in cluster-level snapshot/restore command and no supported
state-directory relocation procedure in v1.0.0.

## Observability without metrics-server

`metrics-server` is disabled, so `kubectl top` is unavailable by design. For
resource observation use host-side tooling scoped to the cluster's cgroup:

```bash
# Aggregate RAM/CPU of the cluster's outer unit. The unit is named after a
# per-invocation token: nixnetes-<token>-server.service. Find the token:
#   jq -r .token <state-dir>/<name>/state.json
# Resolve the real path as variables first — the angle-bracket form above is a
# shape, not runnable shell (`<` is redirection). Defaults: state dir is
# $XDG_STATE_HOME/nixnetes (else ~/.local/state/nixnetes), cluster name is "default":
STATE_DIR="${XDG_STATE_HOME:-$HOME/.local/state}/nixnetes"  # or your --state-dir value
CLUSTER_NAME=default  # or your --name value
TOKEN=$(jq -r .token "$STATE_DIR/$CLUSTER_NAME/state.json")
systemctl --user list-units 'nixnetes*' --all
systemctl --user status "nixnetes-$TOKEN-server.service"   # MemoryCurrent / CPUUsageSecs
# Budget counters: resolve the unit's actual ControlGroup — it may sit under
# a slice (e.g. app.slice) rather than directly under the user manager, so
# assuming the parent path silently finds nothing:
CG=$(systemctl --user show "nixnetes-$TOKEN-server.service" -p ControlGroup --value)
cat "/sys/fs/cgroup$CG/pids.current" "/sys/fs/cgroup$CG/memory.current"
```

`nixnetes status --quick` checks unit identity only and is the cheapest
liveness probe for scripts.

## Disabled components: rationale

| Component | Status | Why |
|---|---|---|
| `NetworkPolicy` API + controller | **Removed (fail-closed)** | With no enforcement controller, a NetworkPolicy object silently does nothing, which falsely implies isolation. The API resource is unregistered (`runtime-config=networking.k8s.io/v1/networkpolicies=false`) so every verb returns NotFound. See [research/networkpolicy-api-refusal.md](../research/networkpolicy-api-refusal.md). |
| `traefik` (ingress controller) | Disabled | Ingress would require an external load-bearing listener; the loopback-only port model is the supported surface. |
| `servicelb` | Disabled | Service LoadBalancer would bind non-loopback host ports; the threat model requires loopback-only exposure. |
| `metrics-server` | Disabled | Adds an unbounded-metrics scrape path; host cgroup counters (above) cover the supported observability need. |
| `helm-controller` | Disabled | Not needed for the pinned, declarative, offline-first workflow. |

These are deliberate scope decisions for v1.0.0, not gaps to be filled by
enabling upstream defaults.

## Upgrade and rollback

- Profiles are version-pinned flakes outputs (`.#v1-35`, `.#v1-36`). An
  "upgrade" is moving to a newer pinned profile, not an in-place control-plane
  upgrade; K3s minor-version upgrades inside a retained state directory are
  **not** a supported path.
- Rollback is `down --purge` on the new profile and `up` on the previous
  pinned profile. Because state is per-profile and per-state-directory, keep
  state directories separate per profile to make rollback trivial.
- The release process (see [RELEASING.md](../RELEASING.md)) requires the
  smoke matrix and evidence gates to pass before a tag is cut.

## Support and security reporting

- Vulnerability reporting: see [SECURITY.md](../SECURITY.md).
- Known limitations and release notes: [CHANGELOG.md](../CHANGELOG.md).
- Full benchmark protocol and raw results: [BENCHMARKS.md](../BENCHMARKS.md).