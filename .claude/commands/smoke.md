---
description: Run the opt-in rootless Kubernetes smoke suite
---

Dispatch the "Rootless Kubernetes smoke (opt-in)" workflow (`.github/workflows/rootless-smoke.yml`, `workflow_dispatch` only) and report results:

1. `gh workflow run rootless-smoke.yml --ref <branch>` — the matrix runs profiles `v1-36` and `v1-35` with `max-parallel: 1` and a 90-minute timeout per job.
2. Find the run with `gh run list --workflow rootless-smoke.yml --limit 1`, then watch it with `gh run watch <id> --exit-status`.
3. Report per-profile pass/fail and the failing step log for anything red.

The workflow requires the dedicated self-hosted runner (labels `self-hosted, linux, nixnetes-rootless`); if no runner is online, report that instead of retrying. It builds with Nix, starts a real rootless cluster in a fresh state dir, curls the hello endpoint, and tears everything down.