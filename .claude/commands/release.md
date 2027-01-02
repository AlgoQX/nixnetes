---
description: Cut a release following RELEASING.md
---

Follow RELEASING.md step by step:

1. Confirm `development` is CI-green, then open a release PR from `development` into `main`. Never merge it yourself — wait for the user.
2. After the release PR merges, tag the release commit on `main` as `vX.Y.Z` (ask the user for the version if not given) and push the tag.
3. Build the release artifacts, generate checksums, and sign every artifact with Sigstore keyless cosign (`cosign sign-blob --yes`), publishing the `.sig`/`.pem` pair next to the checksums.
4. Create the GitHub release with the checksums and signatures attached.

Stop and ask the user before any step that pushes, tags, or publishes anything.