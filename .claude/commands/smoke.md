---
description: Run the opt-in rootless Kubernetes smoke suite
---

Dispatch the "Rootless Kubernetes smoke (opt-in)" workflow (`.github/workflows/rootless-smoke.yml`, `workflow_dispatch` only) and report results:

1. Preflight the runner: `gh api "repos/$(gh repo view --json nameWithOwner --jq .nameWithOwner)/actions/runners" --jq '[.runners[] | select(.status == "online" and ([.labels[].name] | index("nixnetes-rootless")))] | length'` must print at least 1; otherwise stop and report that no runner is online instead of dispatching.
2. Note the current UTC time, then `gh workflow run rootless-smoke.yml --ref <branch>`. The dispatch is asynchronous: poll `gh run list --workflow rootless-smoke.yml --branch <branch> --limit 5` until a run appears with `createdAt` after the dispatch time, and watch that ID with `gh run watch <id> --exit-status` — never assume the newest run is yours.
3. Report per-profile pass/fail (profiles `v1-36` and `v1-35`, `max-parallel: 1`, 90-minute timeout per job); for anything red retrieve the failing logs with `gh run view <id> --log-failed` and map the failed jobs to their profiles.

The workflow requires the dedicated self-hosted runner (labels `self-hosted, linux, nixnetes-rootless`). It builds with Nix, starts a real rootless cluster in a fresh state dir, curls the hello endpoint, and tears everything down.
