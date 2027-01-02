---
description: Run a security and architecture audit pass over the repo
---

Audit the repo for security and architectural issues. Focus areas:

- Privilege boundaries: rootless operation, setuid/setgid helpers, file ownership and modes
- Process lifecycle: cancellation, teardown, orphan/zombie processes, writer-lock handling
- State durability: fsync ordering, partial writes, crash recovery
- Filesystem safety: mount/unmount races, volume guards, path traversal in tar/archive handling
- Supply chain: pinned action SHAs, go.mod freshness, CI coverage

Report findings ordered by severity with `file:line` references. Do not fix anything unless asked.
