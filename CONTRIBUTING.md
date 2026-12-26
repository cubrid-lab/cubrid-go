# Contributing to cubrid-go

**Issue titles:** use a type-only prefix such as `feat:` or `bug:`, without a module scope. **PR and commit titles:** use the Conventional Commits format `type: description` or `type(scope): description` (checked by `pr-title.yml`); the squash-merged PR title becomes the `CHANGELOG.md` entry, so do not edit `CHANGELOG.md` in a PR. A PR created with GitHub's **Revert** button must be retitled from `Revert "..."` to `revert: ...`. See [the release process](docs/RELEASE_PROCESS.md). See [AGENTS.md](AGENTS.md) for evidence, acceptance criteria and triage responsibilities.

Thank you for your interest in contributing! This document provides guidelines
and instructions for contributing to the project.


## Suggest improvements and credit problem discovery

You do not need to author code to make a valuable contribution. Found
confusing documentation, a missing test, surprising behavior, an awkward
developer experience or a possible improvement? Choose **Improvement Idea**
from [New issue](https://github.com/cubrid-lab/cubrid-go/issues/new/choose).
Describe what you noticed; a solution, exact cause, reproducible test and
acceptance criteria are **not prerequisites for reporting**. Maintainers
triage duplicates, risk, priority, scope and checkable implementation criteria.

Use the owning repository and avoid sensitive data, private logs, and
unreported security vulnerabilities in public issues. A new suggestion
does not waive compatibility, security, CI or release constraints. Small
self-contained PRs need no *extra* issue solely for process when this
repository's existing implementation policy allows direct PRs; coordinate
with current owners and overlapping PRs.

When a community report leads to a PR, reviewers should link the source
issue and recognize a **verified reporter as the reporter**, not the code
author. Retain separately verified PR author/co-author credits according
to the project's curated release-note rules. If appropriate, name the
reporter separately (`reported by @handle`), without inventing authorship,
mistaking bots for people, or adding mandatory attribution boilerplate.

## Table of Contents

- [Development Setup](#development-setup)
- [Running Tests](#running-tests)
- [Code Style](#code-style)
- [Pull Request Guidelines](#pull-request-guidelines)
- [Reporting Issues](#reporting-issues)

---

## Development Setup

### Prerequisites

- Go 1.21 or later
- Git
- Docker (for integration tests)

### Installation

```bash
# Clone the repository
git clone https://github.com/cubrid-lab/cubrid-go.git
cd cubrid-go

# Download dependencies
go mod download

# Verify
go vet ./...
```

---



## Reproducible development setup

Before changing code, follow [the repository-specific development setup](docs/DEVELOPMENT_SETUP.md) and [ADR 0005](docs/adr/0005-development-setup.md). Start from the committed language-native manifest and a **clean checkout**, run non-mutating local checks, and record the actual toolchain and results. Do not interpret a mock suite or missing/fully skipped integration tests as real CUBRID verification, and do not alter Go module import path or minimum supported Go version or release tooling to work around an unverified local setup issue. The setup ADR is Proposed and awaits review.

## Test-driven implementation

For bug fixes or behavioral features, start from a reviewed interface/SQL/transaction design. Use the [TDD decision](docs/adr/0004-test-first-development.md): **Red** (run a new focused test and capture the genuine target failure), **Green** (smallest production change passing that test), **Refactor** (rerun related tests and final PR CI). In the PR description record the failing assertion/error **actually observed**, the passing assertion, which regressions ran, and whether real CUBRID validation ran or remains unverified. A mock-only pass cannot establish server compatibility; the exact release candidate still requires full live DB validation. No deliberate failing tests or skipped release checks may be left to satisfy the TDD process. For documentation and upstream feasibility work, describe the design/probe evidence rather than forcing an irrelevant Red test. The ADR and design contracts are proposals until reviewed and accepted.

## CUBRID correctness and regression evidence

For changes to Go `database/sql` connection/session semantics, result types and transaction behavior, read [this repository's engineering invariants](docs/ENGINEERING_INVARIANTS.md) **before** implementation and review. The requirements follow the Go `database/sql` driver API and its own CAS responsibilities, not another package's failure reports or test results. In the pull request, describe the behavioral invariant affected, the normal and failure cases tested, and which checks were offline, real CUBRID or independently compared with JDBC. State the exact CUBRID/runtime/driver versions and test outcomes when claiming database compatibility. **Do not mark tests as passed when they were skipped, missing or never executed.**

For documentation-only or nonbehavioral changes, explain why a database run is unnecessary rather than manufacturing an integration result. The final **release candidate** still follows the repository's full live-CUBRID release gate, separate from ordinary PR path optimization. These expectations supplement, and do not weaken, the established review/CI rules.

## Running Tests

### Unit Tests

```bash
# Run tests (excluding integration)
go test -v -short ./...

# Run tests with coverage
go test -v -short -coverprofile=coverage.out ./...
go tool cover -func=coverage.out
```

### Integration Tests (Requires CUBRID)

```bash
# Start a CUBRID container
docker compose up -d

# Set the connection URL
export CUBRID_GO_TEST_DSN='cubrid://dba:@localhost:33000/testdb?autocommit=true'

# Run integration tests
go test -v -run Integration ./...

# Stop the container when done
docker compose down
```

The live tests connect to `cubrid://dba:@localhost:33000/testdb?autocommit=true` unless the
test-only `CUBRID_GO_TEST_DSN` variable names another Go `cubrid://` URL. CI uses the default
DSN. The JDBC-style `CUBRID_TEST_DSN` is not read by the Go integration helper. Each test creates its own
tables named `go_test_<purpose>_<random hex>` with a plain `CREATE TABLE` and drops only those in
`t.Cleanup`; it never drops or reuses a pre-existing table (such as a fixed `go_test_basic`), and a
failing cleanup `DROP` fails the test.

### Fuzz Tests

`FuzzParseReplies` in `malformed_reply_test.go` feeds arbitrary bytes to each
CAS reply parser that returns an error (the 4-byte broker handshake reply read
by `ParseClientInfoExchange` is not covered). No parser may panic, and every error must be either a
malformed-reply error or an error that the server reported. Its seed inputs run
as ordinary test cases with `go test -short ./...`, so CI checks them on every
pull request without running the fuzzer itself.

`FuzzRecvFrame` in `framing_fuzz_test.go` does the same for the step before the
parsers: reading `DATA_LENGTH`, the CAS info and the body from the socket.

To search for new failing inputs, run the fuzzer locally for a bounded time.
Pull request CI does not run this step; the `Fuzz` workflow can be started by hand
from the Actions tab.

```bash
go test -run '^$' -fuzz '^FuzzParseReplies$' -fuzztime 60s .
go test -run '^$' -fuzz '^FuzzRecvFrame$' -fuzztime 60s .
```

When the fuzzer finds a failing input, Go writes it to
`testdata/fuzz/<target>/` and prints the command that reruns it, of the
form `go test -run '<target>/<file name>' .`. Commit that file together
with the fix: from then on, `go test` runs it as a regression case on every pull
request.

---

## Code Style

This project follows standard Go conventions.

### Tools

- **Formatter**: `go fmt` / `gofmt`
- **Linter**: `go vet`
- **Static analysis**: [golangci-lint](https://golangci-lint.run/) (recommended)

### Running Checks

```bash
# Format
gofmt -w .

# Vet
go vet ./...

# Vet the GORM dialector, a separate module that ./... does not include
(cd dialector && go vet ./...)

# Lint (if golangci-lint is installed)
golangci-lint run
```

### Conventions

- Follow [Effective Go](https://go.dev/doc/effective_go)
- Use meaningful variable and function names
- Write godoc comments for exported types and functions
- Keep functions small and focused

---

## PR review outcomes

Use the same decision labels for every PR, whether human-authored or AI-assisted:

- **`APPROVE`** a reviewed, non-blocking change; optional suggestions can accompany approval instead of delaying it.
- **`REQUEST_CHANGES`** for an actionable must-fix defect, with the affected code and required correction clearly identified.
- **`COMMENT`** when asking a question or when a review is not yet decisive. The author cannot approve their own PR; never imply an AI review is an independent human approval.
- Code approval and GitHub Actions **run approval** are separate. `action_required`, pending, failed or stale required CI checks do not permit merge, even if a code review is approved. Confirm final-head CI, resolved blocking findings, applicable independent/security/integration requirements and the maintainer's merge decision before merging.

See [AGENTS.md — PR review outcomes](AGENTS.md#pr-review-outcomes-common-decision-rules). Existing repository-specific branch, release, security and required-review safeguards continue to apply.

This repository also follows the CUBRID Lab [PR review standard](https://github.com/cubrid-lab/.github/blob/main/docs/PR_REVIEW_STANDARD.md): check automated review results and reply to every review comment before merging, get an independent review for library code, public API, CI/publish workflows and release notes, and never approve your own PR. Where another rule in this guide asks for less, the standard applies.

## Pull Request Review and Merge Policy

All contributors follow the same process regardless of whether they use
OpenCode, Codex, Claude Code, ChatGPT, Copilot or no AI tool. Keep a PR
focused, provide relevant tests and affected docs, and describe validations
not performed locally. **Required GitHub Actions CI** is the authoritative
test record for the final head; local runs are recommended but not an extra
merge gate. Oracle, Copilot and `agent-review` may help reviewers but their
results are advisory, not required tool-specific approvals. The responsible
maintainer checks correctness, tests, security, maintainability, CI and
outstanding review findings before merging. Changes affecting credentials,
workflow write permissions or release/publishing operations receive explicit
independent maintainer scrutiny. Existing branch protection and repository
test commands remain unchanged.

## Pull Request Guidelines

### Before Submitting

1. **Create a feature branch** from `main`:
   ```bash
   git checkout -b feature/my-feature main
   ```

2. **Write tests** for any new functionality.

3. **Run the full test suite** and ensure all tests pass:
   ```bash
   make test
   ```

4. **Run lint checks**:
   ```bash
   make lint
   ```

### PR Content

- Keep PRs focused — one feature or fix per PR.
- Write a clear title and description explaining _what_ and _why_.
- Reference any related issues (e.g., `Fixes #42`).
- Update documentation if your change affects the public API.
- Do not edit `CHANGELOG.md`. Release Please generates it from the PR title
  when a release is prepared ([release process](docs/RELEASE_PROCESS.md));
  put user-visible behavior and migration notes in the PR description.

### Review Process

- All PRs require at least one review before merge.
- CI must pass (vet, tests).
- Maintain backward compatibility unless explicitly approved.

---

## Repository-local issue and agent handoff

Before a change, review the current Go driver behavior, this repository's
open issues and overlapping PRs. A new issue enters `status: needs triage`;
maintainers validate evidence, duplicates, scope, type and relative priority
against the entire local backlog. Confirm one
`priority: critical/high/medium/low` and one `size: XS/S/M/L/XL`, then
read the saved labels before clearing the triage status. Priority does not
override blocked prerequisites or required final-head CI.

A human contributor may propose or implement unclaimed work without a
mandatory AI reviewer or pre-approval. Maintainer-operated autonomous agents
need specific authorization and an actual issue assignee for reserved work.
Check PR ownership and coordinate before changing the same behavior.

For request cancellation, prepared handles, reconnection or transaction
changes, preserve `database/sql` semantics and include focused regression
tests. `make test` is an offline/short check; only the CUBRID-backed
`make integration` or the corresponding actual CI lane proves a real broker
round trip. `make lint` skips optional golangci-lint when absent: report
`go vet` success separately instead of claiming every optional linter ran.

## Reporting Issues

When reporting a bug, please include:

- Go version (`go version`)
- CUBRID server version
- cubrid-go version
- Minimal reproduction code
- Full error output

For feature requests, describe the use case and expected behavior.

---

## Questions?

Open a [GitHub Discussion](https://github.com/cubrid-lab/cubrid-go/discussions)
or file an [issue](https://github.com/cubrid-lab/cubrid-go/issues).


## Issue handoff and development progress

Use the issue and PR's actual state as evidence. Classification, authorization,
implementation, review and completion are **different decisions**:

1. **Intake / triage:** A newly filed issue starts with `status: needs triage`.
   Check evidence or reproduction, duplicate open/closed issues and overlapping
   PRs, repository scope, type, priority, size, dependencies, and verifiable
   acceptance criteria. A maintainer removes the intake label only after
   confirming the saved GitHub metadata. Do not infer priority, size, or triage
   completion automatically from the title or an AI suggestion.
2. **Ready:** Triage completion alone does not authorize development. Record
   the Ready decision in the issue only when the intended outcome and non-goals are bounded, blockers
   have been resolved, and any repository-specific product, architecture,
   safety or compatibility decisions have been accepted. Unresolved research
   remains investigation; blocked work records its dependency and next action.
3. **In Progress:** Before maintainer-directed or autonomous implementation,
   identify the actual implementer in the GitHub Assignee field, check whether
   another open PR already owns the change, and link the implementation PR to
   its issue. Human-led outside contributors may propose a change on an
   unclaimed issue without prior assignment or an AI-tool-specific approval;
   coordinate with existing assignees and follow the local contribution rules.
4. **In Review:** A PR is in review only when its scoped change and verification
   evidence are available. Check the required CI on the final PR head, test
   coverage appropriate to the risk, unresolved review findings and any
   repository-specific independent review or live-system validation. A bot
   review or passing CI cannot replace an outstanding product/safety decision.
5. **Done:** Record the actual disposition: a merged and validated change,
   a completed investigation with evidence, or an explained duplicate/not-
   planned closure. Use an issue-closing PR keyword only if merging actually
   satisfies its acceptance criteria. A merged PR is not proof that any
   deferred integration, fault, security or release verification has passed.

**Tracking without boards:** GitHub Issues and pull requests are the only
workflow tracker. The sole lifecycle label is `status: needs triage` for
unreviewed intake. Once triage is completed, remove that label after checking
the actual saved issue metadata; do not create `status: ready`, `status: in
progress`, or other duplicate workflow labels. Record the **Ready** decision,
remaining dependencies, and next action in the issue. For **In Progress**,
identify the actual implementer using Assignees and add a concise start/handoff
comment; link the working PR when it exists. **In Review** is visible from the
linked open, non-draft PR and its actual review/check status. A **Blocked**
issue records the blocker, responsible party, and unblock condition in a
comment. **Done** is the issue's Closed state with the recorded validated
outcome or explained disposition, not merely the existence of a merged PR.
Do not configure or depend on GitHub Projects/boards. Priority measures impact,
and size estimates effort; neither represents work-in-progress.
This guidance introduces no new automated merge gate and does not supersede
this repository's design, testing, security, or release requirements.

## Temporary scripts and one-off tooling

Prefer commands run from a clean checkout or an external temporary directory for a one-off
migration, repair, investigation or debug task. Add a script, workflow or debug helper to the
repository only when the operation must be repeated, reviewed, audited or tested. Stable release
tooling, compatibility paths, reproducible tests and supported diagnostic utilities are not
temporary merely because they are used infrequently.

Every temporary addition must state these facts in its adjacent documentation or in the PR that
introduces it:

- its purpose and the local issue that motivates it;
- its owner;
- the event that triggers completion or review, such as a migration deadline or the end of a
  release-repair window;
- the condition for removing it and the permanent evidence to retain, such as a migration record,
  test result or corrected release notes.

Before merging a temporary addition, reviewers should check that its scope and expiry event are
explicit and that it does not add scheduled work or a required CI job unless the risk justifies
it. At the review event, the owner records a bounded retain-or-remove decision in the local
cleanup issue (#66). Before removal, check callers, tests, build and CI references, published
artifacts and Go `database/sql`/module compatibility. Do not remove evidence needed to audit a
published release or a data migration.

The guarded historical Release body repair tool is a current example:
[its procedure](docs/HISTORICAL_RELEASE_BODY_REPAIRS.md) records the owner, reason, review event,
evidence and cleanup decision. Its offline tests and the reviewed `docs/releases/` notes remain
useful after the one-time repairs finish, even if the apply script itself is later removed.
