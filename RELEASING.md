# Releases

Use a release PR from development to main. Verify both pinned Kubernetes
profiles on an isolated rootless Nix/Linux runner, including actual create, node
ready, HTTP greeting, shutdown, restart/persistence, alternate port binding,
failure/cleanup, and an unchanged existing host kubeconfig. Record peak host
RSS, guest RAM and cold/warm execution times without inventing results.

Generate and inspect flake.lock, review dependency changes, run Go race and vet
checks, and have independent and human maintainer review. Tag reviewed main
using semantic versioning, document known limitations and provide checksums for
any release artifacts. Do not publish a binary before corresponding source and
verification are available. Use only isolated, trusted build hosts without
production credentials.
