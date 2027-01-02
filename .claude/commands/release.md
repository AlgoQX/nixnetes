---
description: Cut a release following RELEASING.md
---

Follow RELEASING.md step by step:

1. Confirm `development` is CI-green, then open a release PR from `development` into `main`. Never merge it yourself — wait for the user.
2. After the release PR merges, tag the release commit on `main` as `vX.Y.Z` (ask the user for the version if not given) and push the tag.
3. Build the artifact manifest: one `nixnetes-<version>-<profile>-linux-amd64` binary per pinned profile (`nix build .#v1-36` and `nix build .#v1-35`, copying `result/bin/nixnetes` to the manifest name), plus `SHA256SUMS` over them. Sign every artifact with Sigstore keyless cosign: `cosign sign-blob --yes --output-signature <artifact>.sig --output-certificate <artifact>.pem <artifact>`, and verify each `.sig`/`.pem` pair exists before attaching.
4. Create the GitHub release with the profile binaries, checksums, signatures and certificates attached.

Stop and ask the user before any step that pushes, tags, or publishes anything.
