# Contributing to cubrid-go

## Pull request preparation and writing

- Before starting, verify the repository's current default branch (`main`), the owning issue/assignee, and existing open or recently merged PRs. Keep one coherent, independently reviewable change; coordinate overlap instead of duplicating work or rewriting a contributor's branch.
- Open ready PRs against the current default branch. A maintainer-approved release/backport or other integration branch is an explicit, documented exception. If work depends on an unmerged PR, keep it local or draft, name the prerequisite, and rebuild/rebase on the updated target after it merges (including squash merges); check the actual diff and rerun applicable final-head checks before requesting review.
- Follow this repository's existing PR title convention. Describe the concrete behavior or outcome in plain English, not a vague update, internal task ID, unexplained acronym, or agent narration.
- Write a concise, self-contained body: problem and before/after behavior, why the approach is needed, focused changes and non-goals, related issue/acceptance criteria and dependencies, and user-facing compatibility/risk when relevant. Use a closing keyword only when the change actually completes its linked issue.
- Report commands actually run, observed results (including failures/skips), applicable versions and final-head CI links; identify unrun checks and remaining limitations. Distinguish offline/mock checks from real system evidence. Never invent test, review, or approval results, or mark pending work complete. Disclose material agent involvement and actual human verification without generated boilerplate.
- For feature proposals, claimed gaps or significant design changes, separate observed behavior from inference. Test the strongest plausible existing alternative or counterexample, using the actual supported environment for environment-dependent claims where feasible. Prefer the least new contract; stop implementation and correct the issue if its premise is disproved.
- For maintainer-directed changes that add a stable public contract, runtime dependency, or material compatibility/support commitment, record the user need, alternatives, continuing maintenance cost and an explicit local product decision before implementation. Triage or green CI is not product approval; research is not implementation authorization. This does not restrict human-led outside contributors from proposing changes under local contribution rules or add a blanket approval gate for ordinary fixes.
- For a bug fix, include the minimal reproduction and a durable regression check when feasible, or explain why not. Report the environment and classify product, upstream/server or environment limitations; do not hide failures through broad skips or suppressions. For claims about another project, link its evidence as context; keep acceptance, validation and ownership local.
- If adding temporary tooling, identify its purpose, owner, local issue, evidence location and removal/review trigger. Prefer one-off manual execution over permanent CI for one-off work; justify new ongoing CI/test cost. Preserve stable supported tools and existing required checks.
- Before readiness and merge, recheck the base, head, focused diff, dependencies, actual CI/review results and unresolved findings. A skipped/stale/rate-limited bot review is not evidence of review. Preserve the repository's existing CI, security, contributor, independent review and release requirements; this guidance adds no new required check or merge authority.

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

## Run CUBRID locally

You need Docker with Compose v2 and `make`.

```bash
make try                             # start CUBRID, wait for it and run a first query
make csql                            # open CUBRID's SQL shell; ;exit leaves it
make csql SQL="SELECT VERSION()"     # run one statement
make docker-down                     # stop it and keep the data
```

If port 33000 is taken, add `CUBRID_TEST_PORT=33522`, or any free port, to each command.
Tests and examples that connect to this server need the same port in their own setting.
The database is `testdb`, the user is `dba` and the password is empty.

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

CI skips the Go checks and the live tests when a pull request changes only the documentation files listed in [`scripts/ci_scope.py`](scripts/ci_scope.py). Any other path runs all of them, and so does every push to `main`. The **CI gate** job always reports the result.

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
make try

# Set the connection URL
export CUBRID_GO_TEST_DSN='cubrid://dba:@localhost:33000/testdb?autocommit=true'

# Run integration tests
go test -v -run Integration ./...

# Stop the container when done
make docker-down
```

The live tests connect to `cubrid://dba:@localhost:33000/testdb?autocommit=true` unless the
test-only `CUBRID_GO_TEST_DSN` variable names another Go `cubrid://` URL. CI uses the default
DSN. The user of the URL needs DBA privileges, because some tests create users. The JDBC-style `CUBRID_TEST_DSN` is not read by the Go integration helper. One test makes the
server link to itself at `localhost:33000`; set `CUBRID_GO_TEST_LINK_ADDR` to another `host:port` if
the server reaches its own broker elsewhere. Each test creates its own
tables named `go_test_<purpose>_<random hex>` with a plain `CREATE TABLE` and drops only those in
`t.Cleanup`; it never drops or reuses a pre-existing table (such as a fixed `go_test_basic`), and a
failing cleanup `DROP` fails the test.

### TLS Tests

`tls_test.go` tests TLS offline with certificates that it makes. CI has no CUBRID broker with
`SSL=ON`, so `TestLiveTLS` is skipped unless you name one, with a certificate that the DSN trusts:

```bash
export CUBRID_GO_TEST_TLS_DSN='cubrid://dba:@localhost:33330/testdb?tls=true&tlsCA=/path/ca.pem'
go test -v -count=1 -run TestLiveTLS .
```

To run all live tests over TLS, set `CUBRID_GO_TEST_DSN` to the same URL. See
[TLS](docs/TLS_TRANSPORT.md) for the server's settings.

### Broker Failure Tests

Two live tests end processes of the server: `TestLiveCASKilledInTransaction` kills the broker's
worker processes inside a transaction, and `TestLiveBrokerRestart` restarts the broker while
goroutines write. Only run them against a disposable server. Set the DSN and container name
for the same server for this command only. Short mode always skips both tests. CI does not
run these two tests.

```bash
CUBRID_GO_TEST_DSN='cubrid://dba:@localhost:33000/testdb?autocommit=true' \
CUBRID_GO_TEST_CONTAINER='your-disposable-container' \
go test -v -count=1 -run 'TestLiveCASKilledInTransaction|TestLiveBrokerRestart' .
```

### Replayed Sessions

`replay_test.go` replays a session that was recorded from a real CUBRID 11.4 server
(`testdata/sessions/basic.session`). It needs no database. The driver must send exactly the
recorded requests, including the frame header, and return the recorded results, also when replies
arrive in pieces or the connection is lost before or after a request was sent.

The replay does not replace the live tests: it only shows what that one server answered. A change
that alters what the driver sends makes it fail. If the change is intended, check it with the live
tests first, then record the session again on a disposable server and review the difference:

```bash
go test -run '^TestReplayRecordedSession$' . -update-session
```

The recorder uses `CUBRID_GO_TEST_DSN` and creates and drops its own table. It leaves out the
handshake and the login request, so the password is not written to the file. The user name is: the
server names the owner of the table, which is the login user, in its replies. Record as `dba` on a
disposable server (the recorder refuses another user), and only synthetic data.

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

See [Pull request guide — PR review outcomes](docs/agents/pull-requests.md#pr-review-outcomes-common-decision-rules). Existing repository-specific branch, release, security and required-review safeguards continue to apply.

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

## Temporary scripts and one-off tooling

Run a one-off repair, investigation or migration from a scratch directory
instead of committing it. Commit it only when it has to be repeated, reviewed
or tested. Tests, diagnostic tools, compatibility code and release tooling in
active use are not temporary, however rarely they run.

A temporary file states these facts at its top or in the document that explains
it:

- **Purpose and scope:** what it does, and the Go and CUBRID versions and the
  callers it affects. If it touches the module path or exported behavior, say
  how programs that import the driver or use it through `database/sql` stay
  unaffected.
- **Owner and issue:** who decides about it, and the issue in this repository.
- **Removal event:** the release, date or condition after which it is reviewed.
- **What stays:** the evidence to keep when it goes, such as a regression test,
  a recorded session or a corrected release note.

When the event happens, the owner records *remove* or *keep until …* in that
issue. If it is closed, open a new one. Before removing the file, check its
callers, tests, CI, documentation and the published releases that refer to it.
Do not add a scheduled job or a required check for a one-time task.

**Example:** `scripts/reconcile_historical_release_bodies.py` was written to
repair old GitHub Release descriptions, and is kept while the release process
uses it. Its record is at the top of
[HISTORICAL_RELEASE_BODY_REPAIRS.md](docs/HISTORICAL_RELEASE_BODY_REPAIRS.md).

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
mandatory AI reviewer or pre-approval. Autonomous agents require specific authorization and an actual issue assignee
for non-reserved work. `good first issue` is exclusively for human-led contributors
(including human-directed AI assistance). Autonomous agents must never claim, comment on, edit, assign, relabel, close,
implement, submit PRs for, or otherwise take over or bypass these issues, even with specific maintainer authorization. No exceptions.
Check PR ownership and coordinate before changing the same behavior.

For request cancellation, prepared handles, reconnection or transaction
changes, preserve `database/sql` semantics and include focused regression
tests. `make test` is an offline/short check; only the CUBRID-backed
`make integration` or the corresponding actual CI lane proves a real broker
round trip. `make lint` skips optional golangci-lint when absent: report
`go vet` success separately instead of claiming every optional linter ran.

### Bounded autonomous participation

Externally or maintainer-operated autonomous agents may participate in a
limited opt-in pilot only with issue-specific maintainer authorization, an
accountable human operator, a recorded GitHub assignment, scope and stop
conditions. The usual unclaimed-issue path remains open to human-led
contributors without prior permission or mandatory AI tooling. Coordinate
with owners and open PRs; keep newcomer issues outside the pilot.

Choose a non-reserved documentation or focused offline regression task.
Report actual checks, results, skips and residual risk; follow existing Go
format/vet/test, fuzz and live CUBRID validation as applicable. An offline
test does not establish live behavior. Protect database/sql, CAS, TLS,
transactions and retry semantics. No API, workflow privilege, merge or
release authority follows from pilot participation. Review actual outcomes
before expanding the pilot. Disclose material agent involvement and scope
of human verification in the PR; no specific AI tool or reviewer is required.
See [AGENTS.md](docs/agents/autonomous-work.md#bounded-autonomous-contribution-pilot).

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


## Issue difficulty (separate from size)

Alongside the existing priority and size review, maintainers and authorized
triagers apply **one difficulty label only when the evidence supports it**:

- `difficulty: beginner`: basic repository skills and clear, bounded checks.
- `difficulty: intermediate`: project-specific implementation or focused
  integration and failure-case validation.
- `difficulty: advanced`: specialist protocol, concurrency, data integrity,
  security, compatibility or architecture knowledge and correctness risk.

Consult the affected current default-branch source, issue evidence, acceptance
criteria, dependencies and overlapping PRs; do not infer difficulty from size,
priority, the title or keywords. If evidence is insufficient, leave difficulty
unset and record why. Re-fetch the saved labels and verify the difficulty or
the recorded reason it remains unset; remove the intake label only after
overall triage is complete. Do not change unrelated labels, priority, size,
ownership or triage status solely to classify difficulty.

Autonomous agents must never relabel existing newcomer-reserved issues; only
human maintainers may classify them without changing the reservation. Difficulty
does not authorize implementation, workflow execution, merging or release.
See the [shared difficulty rubric](https://github.com/cubrid-lab/.github/blob/main/docs/ISSUE_DIFFICULTY.md)
for examples. Existing repository-specific review and validation rules remain
unchanged.

## Issue handoff and development progress

Use the issue and PR's actual state as evidence. Classification, authorization,
implementation, review and completion are **different decisions**:

1. **Intake / triage:** A newly filed issue starts with `status: needs triage`.
   Check evidence or reproduction, duplicate open/closed issues and overlapping
   PRs, repository scope, type, priority, size, dependencies, and verifiable
   acceptance criteria. A maintainer removes the intake label only after
   confirming the saved GitHub metadata. Do not infer priority, size, difficulty, or triage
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
size estimates effort, and difficulty describes required expertise and correctness risk; none represents work-in-progress.
This guidance introduces no new automated merge gate and does not supersede
this repository's design, testing, security, or release requirements.
