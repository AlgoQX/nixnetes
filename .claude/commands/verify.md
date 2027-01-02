---
description: Run the full Linux verification suite (gofmt, build, vet, lint)
---

Run each check in order and report pass/fail for each:

1. `gofmt -l .` — must output nothing
2. `GOOS=linux GOARCH=amd64 go build ./...`
3. `GOOS=linux go vet ./...`
4. `GOOS=linux golangci-lint run --max-same-issues=0 --max-issues-per-linter=0 ./...`
5. `go test -race ./...` on a Linux host — the race detector needs a Linux
   runtime, so from Windows/macOS report it as skipped with that reason; the
   CI `go` check runs it on every PR.

This repo is Linux-only: most packages carry `//go:build linux`, so cross-compile with `GOOS=linux` when checking from a non-Linux host. Use the uncapped lint flags — golangci-lint's default deduplication hides findings. Fix any failures, then re-run until every check is clean.
