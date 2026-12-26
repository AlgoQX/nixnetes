# Draft upstream investigation (not submitted)

Pinned K3s v1.35.10+k3s1 and v1.36.6+k3s1 call RootlessKit AddPort in
pkg/rootlessports/controller.go without ParentIP. Its builtin driver binds the
IP+port; blank IP is wildcard. Existing documented behavior, not yet proven an
upstream bug. Our patch explicitly binds 127.0.0.1; source dry-run passed both.

Propose an upstream configurable parent bind address preserving intentional
external service exposure. In an isolated controlled host, record versions and
userns/cgroup setup; start rootless K3s on unused high API port with private data
and ServiceLB off, inspect actual host sockets. Compare patched/unpatched
loopback and external connectivity using benign TCP tests, no credentials.
Test builtin and alternate drivers, IPv4/IPv6 and ServiceLB compatibility,
shutdown and residual ports. Do not run unpatched wildcard listener on shared
infrastructure. Full runtime reproduction has not yet been executed. Review
and obtain owner's approval before any upstream submission.
