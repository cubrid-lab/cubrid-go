# Correcting historical cubrid-go GitHub Release descriptions

This is a **review-gated manual body-only procedure** for an already published
stable GitHub Release. It neither creates a tag or release nor publishes a Go
module version. It is not the normal Release Please publisher and does not edit
a tag, title, publication date, draft/prerelease status, Latest designation or
attached asset. No GitHub Actions workflow runs it; CI only runs its offline
tests with read-only permissions.

**Temporary tooling record:** the repository maintainers own this repair helper, with #119 and
#124 providing the local review history. Review it after the affected historical Release bodies
have been reconciled, or when a further repair is requested, and record the retain-or-remove
decision in #66. Keep the reviewed `docs/releases/` notes, their attribution evidence and the
offline guard tests that protect current release-note quality. Before removing the apply mode,
check its callers, the read-only CI test, published Releases and the Go module contract; removing
the helper must not rewrite tags, assets or public Release history.

The canonical body is the reviewed `docs/releases/vX.Y.Z.md` file, byte for
byte. The tool refuses a file that fails `scripts/release_notes_quality.py`.

## Read-only inspection

1. Verify the requested tag's **actual tagged code** and the relevant commits
   and pull requests. Validate every feature, compatibility, attribution and
   first-contribution claim in the note. Keep automated authors (for example
   `claude` or `sisyphus-dev-ai`) marked as automated, never as human credit.
2. Merge the version-scoped `docs/releases/vX.Y.Z.md` PR with green final-head
   CI and a **genuinely independent review**; record its approved main SHA.
3. Use a clean checkout at that exact `main` SHA and authenticate the GitHub
   CLI with an account that can read the existing Release.
4. From the repository root, run:

   ```sh
   python3 scripts/reconcile_historical_release_bodies.py --tag v0.2.1
   ```

   This prints the release ID, the current public and canonical SHA-256
   digests and a unified diff. Review the Release identity, original body,
   assets and digests. Equal bodies need no write.

## Separately approved body-only write

An authorized maintainer must establish a **documented exclusive editing
window** (no other GitHub UI, API or Actions editor of that Release) and an
independently approved body-only publication before running the following.
GitHub's Release PATCH does *not* offer an atomic compare-and-swap: the
`--exclusive-edit-window` flag is an operational attestation, not a lock.

```sh
git fetch origin
python3 scripts/reconcile_historical_release_bodies.py \
  --tag v0.2.1 --apply --approved-body-only --exclusive-edit-window \
  --source-sha <approved-40-character-main-SHA> \
  --expected-release-id <confirmed-existing-release-id> \
  --expected-remote-sha256 <dry-run-public-body-sha256> \
  --expected-canonical-sha256 <reviewed-canonical-sha256> \
  --backup-dir <durable-backup-directory-outside-the-checkout>
```

The tool refuses an unexpected or unmerged source HEAD, a dirty checkout, an
absent Release, a wrong tag, title or release ID, a draft or prerelease,
missing approval, digests or backup, unexpected canonical content, or a
drifting public body, metadata or assets. Before any PATCH it writes and
fsyncs the original Release JSON without overwriting an existing file,
verifies that the backup round-trips, records the tag ref and the Latest
release, and reads the Release again. The PATCH sends **only the body**; the
existing `cubrid-go vX.Y.Z` title is never sent. GitHub documents
`make_latest` as defaulting to true on update, so when the target is not the
current Latest release the PATCH also sends `make_latest: "false"`. Afterwards
a fresh read verifies the new body and all unchanged identity and asset
fields, and separate reads verify that the Latest release and the tag ref are
unchanged.

Stop and investigate upon any failure. Do not retry blindly after a partial
write or a failed post-write check, and do not roll back automatically, which
could overwrite another editor's change. This script does not prove content
truth or contributor identity.

**Merging a note is not a public Release update.** Close version-specific
tracking only after guarded publication and a remote readback.
