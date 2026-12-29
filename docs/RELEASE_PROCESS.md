# Release process

This Go module uses [Release Please](https://github.com/googleapis/release-please)
with the **go** release type to *propose* releases. Release Please never tags
or publishes: a Go module version exists once its `vX.Y.Z` tag is pushed and
the Go module proxy fetches it, so tagging stays a maintainer step. The
versioning rules and the release gate are defined in
[RELEASE_POLICY.md](RELEASE_POLICY.md); this page describes the mechanics.

## Overview

1. Contributors merge PRs whose titles follow Conventional Commits.
2. On every push to `main`, [`release-please.yml`](../.github/workflows/release-please.yml)
   creates or updates one **Release PR** (`chore(main): release X.Y.Z`) that
   changes only `CHANGELOG.md` and `.release-please-manifest.json`.
3. A maintainer merges the curated release note, finishes and reviews the
   Release PR, runs the release preflight and merges the Release PR.
4. The maintainer tags `vX.Y.Z` on that merge commit and creates the GitHub
   Release. The Go proxy picks up the tag.

## Commit titles drive the version and the changelog

With the [required repository settings](#repository-settings) (squash merge
only, squash commit title = PR title, blank squash body), the PR title becomes
the whole commit message on `main`. If those settings are changed, a merge
commit, a rebase merge or a single-commit squash merge puts the branch's own
commit messages on `main`, and those bypass the title check. Release Please
skips subjects it cannot parse, so such changes would be missing from the
CHANGELOG.

[`pr-title.yml`](../.github/workflows/pr-title.yml) requires
`type: description` or `type(scope): description`, with `type` one of
`feat fix docs style refactor perf test build ci chore revert`.

| Title | Version bump while 0.x | From 1.0 onward | CHANGELOG section |
| --- | --- | --- | --- |
| `fix:` | patch | patch | Bug Fixes |
| `feat:` | minor | minor | Features |
| `type!:` or a `BREAKING CHANGE:` footer | **minor** | major | BREAKING CHANGES |
| `perf:`, `revert:` | patch | patch | Performance Improvements, Reverts |
| `docs:`, `refactor:`, `test:`, `build:`, `ci:`, `style:`, `chore:` | none | none | hidden |

`bump-minor-pre-major` is enabled in
[`release-please-config.json`](../release-please-config.json): before 1.0 a
breaking change bumps the minor version, as RELEASE_POLICY.md requires
("MINOR with explicit migration notes"). Without it Release Please would
propose 1.0.0, which needs the separate 1.0 release gate. A 1.0 release is
proposed only on purpose, with a `Release-As: 1.0.0` commit footer.

Hidden types do not trigger a Release PR on their own, matching the policy
that internal-only changes need no release. A hidden type marked breaking
(`chore!:`) is listed twice: under BREAKING CHANGES and under its own hidden
section (for example Miscellaneous Chores).

**Do not edit `CHANGELOG.md` in feature or fix PRs.** Release Please writes it
from the merged titles. Describe user-visible behavior, migration steps and
evidence in the PR description; the maintainer carries them into the release
notes.

## Baseline

`.release-please-manifest.json` records the latest released version (`0.3.0`).
Release Please was adopted with the manifest at `0.2.1`; each merged Release PR
updates it. Release Please finds the GitHub Release whose tag is
`v<manifest version>` (`include-component-in-tag: false`, default `v` prefix)
and collects commits after it, so no `bootstrap-sha` or `last-release-sha` is
configured.

## One release at a time

Two mechanisms keep Release Please from proposing the next version before the
current one is tagged:

1. **Tag guard (primary).** The workflow reads the version from
   `.release-please-manifest.json` and runs Release Please only if the tag
   `v<version>` exists. After a Release PR is merged and before it is tagged,
   every run ends with a notice and proposes nothing.
2. **Release Please label (secondary).** Release Please does not open a new
   Release PR while a merged one still carries `autorelease: pending`. It
   recognizes that PR only while its body still parses as a Release Please
   body, so an edited body silently disables this block. **Do not edit the
   Release PR's title or description; change only its files.** The workflow
   also relabels the PR by its exact title once the tag exists (step 6).

## Releasing a version

### 1. Add the curated release note first

While the Release PR is open, add `docs/releases/vX.Y.Z.md` in a normal
`docs:` PR and merge it before the Release PR, so the tagged commit contains
the note. See [RELEASE_NOTES_QUALITY.md](RELEASE_NOTES_QUALITY.md).

- The note is not a copy of the CHANGELOG section.
  `scripts/release_notes_quality.py` (run on the PR) rejects generated `* `
  bullets and section names such as `BREAKING CHANGES` (use `Upgrade notes`),
  and each entry needs a `by @username` credit.
- The same check rejects any `github.com/cubrid-labs/` link, a credit that does
  not end its entry, and an entry wrapped over two lines. In the note, name the
  old module path without the `github.com/` prefix, or link to the upgrade
  notes of the release note that introduced the move
  (`docs/releases/v0.3.0.md#upgrade-notes`).
- Date the note's heading (`## vX.Y.Z (YYYY-MM-DD)`) with the planned tag
  date. If the tag slips to another day, correct the date in a follow-up
  `docs:` PR. No workflow copies a note to GitHub: if the Release already exists,
  update its description with the procedure in
  [HISTORICAL_RELEASE_BODY_REPAIRS.md](HISTORICAL_RELEASE_BODY_REPAIRS.md).
- Merging the note before the tag exists is safe: step 4 is what publishes it.
- The README's "Import path change" link points to
  `docs/releases/v0.3.0.md#upgrade-notes`, the note of the first release under
  the new module path. Keep it there: a `CHANGELOG.md#upgrade-notes` anchor
  moves once a later version adds its own `### Upgrade notes`.

The merge pushes to `main` and regenerates the Release PR, so do the next step
after it.

### 2. Finish the Release PR

Every push to `main` rebuilds the Release PR branch and discards edits made
on it. Edit the files last, after the final change for this release is merged,
and check them again before merging.

- Check the proposed version against RELEASE_POLICY.md and the merged changes.
- Reword generated entries that are not good user-facing descriptions, and
  remove entries that are not user-visible (for example `fix(ci):`).
- Remove the duplicate entry of a breaking hidden-type commit (`chore!:`): keep
  it under BREAKING CHANGES, delete it from Miscellaneous Chores.
- With the default `GITHUB_TOKEN`, PRs created by Actions do not trigger
  `pull_request` workflows. Close and reopen the Release PR to start CI, or
  configure a `RELEASE_PLEASE_TOKEN` secret (see
  [Repository settings](#repository-settings)).

#### First Release PR: fold the curated `[Unreleased]` section

This was done in the v0.3.0 Release PR, and `CHANGELOG.md` no longer has an
`[Unreleased]` section. The steps are kept for reference.

Before Release Please was adopted, `CHANGELOG.md` was edited by hand, and its
`## [Unreleased]` section held curated entries, including the upgrade notes
for the module path move to `github.com/cubrid-lab/cubrid-go`. Release Please
inserts its new version section above the first version heading, which is
`## [Unreleased]`, and leaves the rest of the file unchanged.

In the first Release PR the maintainer must:

1. Move the `[Unreleased]` content into the new version section: keep
   `### Upgrade notes` first, then merge `### Fixed` and `### Added` with the
   generated `### Bug Fixes` and `### Features`, so each change appears once.
2. Remove the duplicate `chore!:` module-move entry (see above).
3. Delete the `## [Unreleased]` heading. From then on the file has no
   Unreleased section; Release Please inserts each new version above the
   previous one.
4. Decide whether to add the missing `## [0.2.0]` and `## [0.2.1]` sections:
   those releases are documented only in `docs/releases/v0.2.0.md` and
   `docs/releases/v0.2.1.md`, so the CHANGELOG jumps from 0.1.0 to the new
   version. (For v0.3.0 they were added.)

Do not merge a Release PR that shows the same change twice or leaves the old
`[Unreleased]` section below a released version.

### 3. Preflight and merge

Run **Actions → Release preflight** with the full SHA of the Release PR head.
It has read access only and never tags or publishes. For that exact commit it runs:

- `go vet` and the offline tests with the race detector, for the driver and the dialector
- the live tests with the race detector on CUBRID 10.2, 11.0, 11.2 and 11.4. A run fails when no
  live test passed, when one was skipped, or when the server is not the expected version. The live
  tests of the dialector are part of this, without the race detector
- a query from an empty Go module that requires the commit without a `replace` line

Only the `gate` job counts: a failed, skipped or cancelled job is not a pass. Each live job keeps
the commit, Go version, server version, image digest and the names of the tests that passed. Copy
the verified server versions into the release note and name what was not checked. The same live
tests run locally with `scripts/live_tests.sh <version> <evidence file>`.

The rest of the preflight in [RELEASE_POLICY.md](RELEASE_POLICY.md) stays a manual review. Then
squash-merge the Release PR. Before
tagging, confirm that the merge commit has the reviewed content:
`git diff <release-pr-head> <merge-commit>` must be empty.

### 4. Tag and create the GitHub Release

```sh
git fetch origin && git checkout <merge-commit>
git tag -a vX.Y.Z -m "cubrid-go vX.Y.Z"
git push origin vX.Y.Z
gh release create vX.Y.Z --verify-tag --title "cubrid-go vX.Y.Z" \
  --notes-file docs/releases/vX.Y.Z.md
```

Never move or delete a pushed tag: the Go checksum database records it.

### 5. Verify the published module

`GOPROXY=https://proxy.golang.org go list -m github.com/cubrid-lab/cubrid-go@vX.Y.Z`
must resolve. A fresh external module that imports only the driver must
`go get` the tag and build, and its `go list -m all` must list only the
consumer module and `github.com/cubrid-lab/cubrid-go vX.Y.Z`. (For v0.3.0, the first tag under
`github.com/cubrid-lab/cubrid-go`, the full preflight is recorded in
[#83](https://github.com/cubrid-lab/cubrid-go/issues/83).) Then release the
dialector module if needed, as described in
[The GORM dialector module](#the-gorm-dialector-module).

### 6. Mark the Release PR as tagged

The next run of `release-please.yml` (the next push to `main`, or
**Actions → Prepare reviewed Release PR → Run workflow**) does this
automatically: once the tag guard passes, it finds merged PRs labelled
`autorelease: pending` whose title is exactly `chore(main): release X.Y.Z` for
the tagged version, removes `autorelease: pending` and adds
`autorelease: tagged`. It then proposes the next Release PR when there are
releasable changes. Run the workflow by hand after tagging to clear the label
right away.

If the step fails or warns, relabel manually:

```sh
gh pr edit <release-pr> --remove-label "autorelease: pending" --add-label "autorelease: tagged"
```

Both labels are defined in [`.github/labels.yml`](../.github/labels.yml).

## The GORM dialector module

`dialector/` is the separate Go module
`github.com/cubrid-lab/cubrid-go/dialector`
([#112](https://github.com/cubrid-lab/cubrid-go/issues/112)). Its versions are
tags of the form `dialector/vX.Y.Z` on this repository. Release Please does not
propose or track them: `release-please-config.json` has only the root package,
commits under `dialector/` appear in the root CHANGELOG, and the tag guard in
`release-please.yml` checks only `vX.Y.Z`. Tag the dialector by hand, after the
driver:

1. Tag and verify the driver release `vX.Y.Z` (steps 4 and 5 above).
2. In a PR, set `dialector/go.mod`'s `require github.com/cubrid-lab/cubrid-go`
   to that tag and run `cd dialector && go mod tidy`. The dialector must never
   be tagged while it requires v0.3.0 or earlier: those driver releases still
   contain the `dialector` package, and a consumer would get
   `ambiguous import: found package github.com/cubrid-lab/cubrid-go/dialector in multiple modules`.
   Keep the `replace github.com/cubrid-lab/cubrid-go => ../` line; consumers
   ignore it. CI fails if the requirement is v0.3.0 or earlier, but it cannot
   tell a pseudo-version from a release: check that it names the tag.
3. After that PR is merged, tag its merge commit:

   ```sh
   git fetch origin
   git show <dialector-pr-merge-commit>:dialector/go.mod   # must require vX.Y.Z
   git tag -a dialector/vA.B.C <dialector-pr-merge-commit> -m "cubrid-go dialector vA.B.C"
   git push origin dialector/vA.B.C
   ```

   The dialector's version follows SemVer for its own API and is independent
   of the driver's. Never move or delete a pushed tag.
4. Verify:
   `GOPROXY=https://proxy.golang.org go list -m github.com/cubrid-lab/cubrid-go/dialector@vA.B.C`
   must resolve. In a fresh module, `go get github.com/cubrid-lab/cubrid-go/dialector@vA.B.C`
   must select a driver release without the package, and a program that
   imports the dialector must build.

## Repository settings

**Required merge settings** (Settings → General → Pull Requests). These are
the current values; keep them, because every commit on `main` must be a
checked PR title:

| Setting | Value | Why |
| --- | --- | --- |
| `allow_squash_merge` | `true` | One commit per PR |
| `allow_merge_commit` | `false` | Merge commits bring the branch's unchecked commits to `main` |
| `allow_rebase_merge` | `false` | Same for rebase merges |
| `squash_merge_commit_title` | `PR_TITLE` | `COMMIT_OR_PR_TITLE` would use the commit subject of a single-commit PR and skip the title check |
| `squash_merge_commit_message` | `BLANK` | Release Please also parses Conventional Commit lines in a squash body, so a list of branch commits could add unintended CHANGELOG entries and version bumps |

**Optional:** make **Check PR title / title** a required status check on
`main`.

**Actions:**

- Settings → Actions → General → Workflow permissions: **Allow GitHub Actions
  to create and approve pull requests** must stay enabled.
- Optional `RELEASE_PLEASE_TOKEN` secret: a fine-grained PAT limited to this
  repository with Contents and Pull requests read/write. With it, the Release
  PR triggers CI automatically. Without it the workflow uses `GITHUB_TOKEN`
  and CI must be started by closing and reopening the Release PR.
