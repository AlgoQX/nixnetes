# Contributing

Thank you for improving Nixnetes. Open an issue for a proposal, reproducible
bug, compatibility report or feature. Discuss risky architectural changes
before implementation.

1. Branch from `development` using a descriptive `feat/...` or `fix/...`.
2. Keep commits focused, meaningful, and tested. Do not create artificial
   activity, backdate work or misrepresent authorship.
3. Run `go test -race ./...`, `go vet ./...` and Nix flake checks. Report
   exactly which platforms and real rootless smoke tests were completed; identify
   fixture-only results and skipped checks.
4. Open a PR to `development`. Include rationale, tests, limitations, and any
   AI assistance. Never commit kubeconfig, credentials, host logs or cluster state images.
5. Maintainers review before merge. Releases are promoted from development to
   main by reviewed PR, not direct pushes.

Review should include Duet when available, and human maintainer approval for
security-sensitive changes. Automated checks do not replace human review.
DCO sign-off may be proposed in governance discussion; it is not required yet.
