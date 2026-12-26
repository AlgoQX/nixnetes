# Threat model (prototype)

Goal: avoid interference with existing host Kubernetes and accidental external
listener exposure; protect cluster credentials and state from accidental misuse.
Trust the host user, reviewed Nix inputs and workloads.

- No root/sudo, global config/service/sysctl/firewall changes or ID allocations.
- Existing user namespace helpers and rootlesskit separate namespace root from
  host root; delegated user cgroups bound server and forwarding resources.
- Random private service names plus description/invocation IDs; stop only those
  units, never host Kubernetes processes or global killall scripts.
- Reconstruct certificate-only kubeconfig: no exec plugins or arbitrary endpoints.
- Explicit loopback patch, ServiceLB disabled, localhost port-forward, kernel
  listener checks. If unexpectedly non-loopback, request scoped shutdown.
- Native snapshotter requires no FUSE. Purge after stop, retain state on failure.

Out of scope: malicious same-user process, kernel exploit, hostile manifest/image,
software supply-chain compromise, production multi-tenancy. Rootless shares
host kernel. SLiRP host-loopback restrictions do not establish complete
host/LAN isolation; DNS gateway and egress can still reach other resources.
Test controlled host gateway, DNS, LAN and nonlocal port access before release.
