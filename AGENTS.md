# AGENTS.md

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

**Verify the PR on GitHub.** Compare the base selector with the repository's
current default branch and inspect Files changed. With GitHub CLI, use
`gh repo view OWNER/REPO --json defaultBranchRef` and
`gh pr view NUMBER --repo OWNER/REPO --json baseRefName,headRefOid,isDraft`.
If the base differs, stop and confirm the documented exception. If the PR is
a draft or a prerequisite is open, wait. Repeat after retargeting or a new
commit and verify the diff, checks and review on the displayed commit.

## PR review outcomes (common decision rules)

Apply the same outcome rules to human-authored and AI-assisted PRs. Review the actual diff, linked issue, compatibility, tests, documentation, safety and risks on the **current head commit**.

- **`APPROVE`** when the reviewed code has no substantive blocking finding. An optional improvement may be suggested in the approval; do not leave a clean external PR at `COMMENT` solely because of non-blocking polish. Re-evaluate if the head changes.
- **`REQUEST_CHANGES`** for a concrete must-fix correctness, regression, test, compatibility, security, safety or policy finding. Point to the affected code and an observable failure/acceptance condition; re-review after a fix.
- **`COMMENT`** for a question, preliminary/undecided review, or a non-decisional note. For a PR authored by the same GitHub account, GitHub self-approval is unavailable: record review findings honestly instead of manufacturing an independent approval.
- **Approval is not CI or workflow authorization.** A code review may be approved before CI finishes, but `action_required`, pending, failed, stale, skipped required checks or a workflow awaiting an external-contributor run authorization are **not** passing CI. The workflow-run authorization is separate from a PR `APPROVE`.
- **Merge only after all applicable gates.** Check required statuses on the final head, unresolved threads, repository-specific integration/security/independent-review requirements, protected paths and the maintainer's explicit merge decision. AI/bot output is advisory, never human approval or executed-test evidence. An approval never waives a release/publishing gate, permits admin bypass of failing checks, or authorizes automatic merging of security/workflow changes.

This section standardizes review **outcomes**, not branch protection, required reviewer counts, contributor reservations, release cadence or project-specific safety gates.

## Organization PR review standard

This repository follows the CUBRID Lab [PR review standard](https://github.com/cubrid-lab/.github/blob/main/docs/PR_REVIEW_STANDARD.md): check the automated review results (CodeRabbit, Greptile and, where enabled, CodeQL) and reply to every review comment, including late ones, before merging; get an independent (agent or human) review for library code, public API, CI/publish workflows and release notes; the author does not approve their own PR. AI and bot findings stay advisory, but each one still gets a reply. The other review rules in this file apply in addition; where one of them asks for less, the standard applies.

## Issue and pull request guidance (cubrid-go)

See [the local contributor guide](CONTRIBUTING.md). Issues use a simple type-only title (`feat: ...`, `bug: ...`, `docs: ...`) without required module names. Describe the problem or goal, relevant evidence, and a verifiable outcome; keep implementation details provisional. Triage owns validity, duplicates, scope, priority and size. Pull requests and commits use the existing Conventional Commits/CI requirements and document actual changes and checks. The squash-merged PR title drives the Release Please version bump and `CHANGELOG.md`, so do not edit `CHANGELOG.md` in a PR; see [the release process](docs/RELEASE_PROCESS.md). Do not include internal agent instructions or personal comments in public issue prose.


## Purpose
`cubrid-go` provides a pure Go CUBRID driver and related ecosystem integrations.

## Read First
- `README.md`
- `PRD.md`
- `CONTRIBUTING.md`
- `docs/agent-playbook.md`

## Working Rules
- Preserve `database/sql` semantics and DSN behavior unless the change explicitly updates those contracts.
- Keep documentation examples synchronized with the real driver behavior.
- Prefer compatibility-safe changes to exported types and behavior.
- Add tests for protocol, scanning, or transaction changes.




## Development setup before design and TDD implementation

Use the repository-specific [development setup guide](docs/DEVELOPMENT_SETUP.md) and [setup ADR 0005](docs/adr/0005-development-setup.md) (**Proposed**) before changing this repository's public behavior or tooling. Verify the **actual** manifest, supported developer toolchain, dependency resolution, read-only offline checks, and availability/absence of real CUBRID integration separately. Do not invent a nonexistent integration harness, lint command, published package, or dependency path. A successful unit build is not a successful real-database test or a published package. Record observed setup blockers as issues; do not silently change the project's public compatibility contract, weaken CI, or modify release credentials to make onboarding appear green.

## Test-first implementation after architecture review

Before implementing a CUBRID behavior change, check the approved API/SQL/protocol contract and [TDD ADR 0004](docs/adr/0004-test-first-development.md) (**currently Proposed**). Follow **Red → Green → Refactor** in focused slices: execute a deterministic failure for the intended reason first, implement the smallest fix, rerun the case and relevant regressions, then refactor. Explain the initial failure and actual checks in the PR without inventing command output. A final PR must pass its required CI; never keep a deliberately failing regression as proof of Red. Confirm database-dependent behavior through real CUBRID tests and the release candidate matrix; mocks alone cannot certify it. Upstream feasibility prototypes and docs-only changes are exempt from ritual Red steps but must show their own accurate evidence. Release policy and architecture decisions must be approved before classifying design as completed.

## Architecture decisions and release order

Read the [repository ADR index](docs/adr/README.md) before proposing changes to public behavior, release contracts, this repository's architecture, transaction ownership or public API. ADR 0001 records release governance; ADR 0002 records this repository's correctness-evidence requirements; architecture ADR 0003 remains **Proposed** in its own design PR. Do not treat a Proposed ADR as approved. Adopt the release policy before accepting the architecture ADR; require actual tested evidence before claiming implementation or release readiness. Use the [ADR template](docs/adr/TEMPLATE.md) for material new decisions, not for every trivial change.

## CUBRID correctness lessons and native regression review

Before changing CAS protocol framing, database/sql connection/transaction lifetime, Go result conversion, errors, cancellations or release claims, review [the repository-specific engineering invariants](docs/ENGINEERING_INVARIANTS.md). These rules are grounded in the Go `database/sql` driver API and its own CAS responsibilities, and verifiable CUBRID behavior. Distinguish mock tests, live CUBRID execution and independent differential evidence; never claim a check ran without its actual CI result. For an unrelated docs-only change, the checklist is advisory and does not mandate unnecessary database jobs. Existing repository review and merge requirements remain authoritative.

## Development Workflow (cubrid-lab org standard)

Use **one review policy** for human-authored contributions and all coding
tools (OpenCode, Codex, Claude Code, ChatGPT, Copilot, and others).
No Oracle pre/post review or particular AI reviewer is required by tool.

1. **Implement:** scope a focused change, add relevant tests, and update
   affected documentation in the same PR (or explain why docs are unaffected).
2. **GitHub CI:** required GitHub Actions checks on the final PR head are
   authoritative. Run applicable language-specific lint, tests, documentation,
   integration and security checks. Local runs are encouraged, not a separate
   prerequisite for merging.
3. **Review:** check correctness, risk, tests, security and maintainability.
   Oracle, Copilot and `agent-review` are optional **advisory** evidence.
4. **Merge:** address or disposition findings, verify required checks, and
   have the responsible maintainer decide on merge. Security-sensitive
   CI permissions, authentication and publishing changes require an
   independent maintainer's assessment.

Preserve existing branch protections, CI gates, integration tests, releases
and protected security paths. No automatic approval follows from green CI or
AI summaries.

## Bounded autonomous contribution pilot

Human-only and human-directed AI-assisted contributions follow the normal
unclaimed-issue path without additional approval, required AI tooling or a
tool-specific review. Externally or maintainer-operated autonomous agents
may participate in an opt-in local pilot only when the maintainer explicitly
authorizes a specific non-reserved issue and scope, identifies the accountable
human operator, and records the actual implementer in GitHub Assignees.
Check comments, owners and open PRs before starting; do not take over claimed
work. `good first issue` is exclusively for human-led contributors, including
those directing AI assistance. Autonomous agents must never claim, comment on, edit, assign, relabel, close,
implement, submit PRs for, or otherwise take over or bypass these issues;
there are no exceptions, even with issue-specific maintainer authorization.

Choose non-reserved documentation or a focused offline regression task (including
protocol framing/fuzz work only if it is a focused offline regression), with
observable acceptance criteria and non-goals. Stop if scope,
ownership, evidence, permission or safety becomes uncertain. Preserve
database/sql compatibility and the connection, CAS, TLS, transaction and
retry invariants; no privileged workflow, merge or release is authorized
by this pilot. Use existing Go checks, focused tests and applicable real
CUBRID integration; mocks and offline tests do not prove server behavior.
Record the commands run, observed results, skipped or failed checks and
residual risks. Record and review an actual pilot outcome before widening
participation.

Describe material agent involvement and human verification truthfully, and
retain verified contributor credits. No new mandatory reviewer or tool is
introduced. Agents do not substitute for a required human approval or
existing CI, review, security and release rules.

## Validation
- `go test ./...`
- `(cd dialector && go vet ./... && go test ./...)` (the GORM dialector is a separate module that `./...` does not include)
- `make vet`
- `make test-cov`

## Human-readable communication (all agents)

Use this rule for text authored or edited by Codex, Claude Code, OpenCode,
ChatGPT, Copilot, or any other agent. It applies to issues, PRs, reviews,
comments, checklists, status updates, commit summaries, release notes,
documentation, presentations, and other maintainer-facing writing.

- Write for a reader unfamiliar with the underlying script, storyboard,
  automation run, or agent plan. Name the actual project, component,
  action, evidence, and location in ordinary, clear language.
- Never use unexplained internal identifiers as reader-facing labels or
  checklist instructions (for example, `H1, P1, C1, K1, F2` or `A1/B1/R1/R2`).
  Do not substitute `P1`/`P2` for repository priority labels.
- When an internal identifier is necessary for accurate cross-reference,
  **describe the subject first**, then add the identifier in context:
  `package introduction (0:20; storyboard shot 1)`. Use descriptive
  names and timestamps, section titles, or paths wherever practical.
- Use natural, actionable wording. Prefer `Listen to the full narration and
  verify the pronunciation of each project name` to `Maintainer full listen`.
  Avoid compressed task fragments, unexplained acronyms, and generated
  process/status jargon.
- Keep legitimate technical identifiers unchanged in code, tests, structured
  data, logs, specifications, and exact evidence references. Issue numbers,
  filenames, command names, APIs, error codes, and hashes are not prohibited.
  Do not break machine-readable references to improve prose.
- Before publishing, reread the text as a first-time maintainer. It should
  state what happened or needs to happen, why, and where without requiring a
  separate lookup table. Edit an existing editable comment to correct unclear
  wording rather than adding redundant follow-up comments.

These are local writing expectations, not a new CI check, reviewer approval,
or merge gate. Keep existing repository-specific technical and safety rules.

### Explanations in code, tests and reviews

Source comments, test names and test comments, examples, PR descriptions and
review replies follow
the local explanation rule below:
say what happens, why it matters and the constraint involved, in plain
English, before any issue number or scenario code. Identifiers are fine for
traceability once explained; keep machine-readable names (test names used for
discovery, fixtures, error codes, paths) unchanged, and revise only text a
reader would find unclear.

In this driver, a comment on CAS protocol framing, reconnects or session and
handle ownership should state the behavior and the invariant it protects (for
example, that a handle from an earlier session must never be sent) before
citing an issue.

The safety, build, test and release rules in this repository are authoritative.

## Repository ownership in issues, PRs, and design documents

This repository owns **the Go database/sql CAS driver**. Author issue and PR titles, summaries, ADR context, acceptance criteria, and release decisions from **cubrid-go**'s actual code, public contract and evidence. For changes affecting Go database/sql/driver interfaces, physical CAS sessions, Go module imports, context cancellation, and real CUBRID tests, cite local files/tests, expected behavior and actual verification. Do not use another repository's failures, ADRs, issue tracker or language-specific tooling as a governing authority or as the motivation in a title. Do not copy issue/PR templates from an unrelated package. GORM integrations are external consumers; coordinate through a documented Go module/API contract without adopting another repository's design or release plan.

Cross-repository links are appropriate only for a **verified dependency/API compatibility boundary**, independently executed semantic comparison (such as official JDBC), or an explicitly identified coordination requirement. Label such references as context, not as this repository's acceptance proof, and keep tracking and release decisions local. During PR review, check issue title/body, PR title/body, ADRs, AGENTS/CONTRIBUTING, and user-facing release notes for misplaced external project references before merge.

## Issue triage lifecycle

New issues in this repository begin with `status: needs triage`. Issue
templates attach the label and the `issues: opened` workflow covers external
submissions. GitHub Actions creating issues with `GITHUB_TOKEN` must attach
the label at creation because their own events may not retrigger the workflow.

1. Review the problem, evidence/unknowns, duplicate issues and open PRs,
   owning repository, type, scope/non-goals, acceptance and prerequisites.
2. Compare **every open issue in this repository**, including paginated
   results. Judge impact, urgency, known risks and blocked versus executable
   work; do not simply sort by issue age or PR creation time.
3. Set one `priority: critical/high/medium/low` and one existing
   `size: XS/S/M/L/XL`. Split overlarge independent work, preserving
   contributor ownership and existing issue acceptance criteria.
4. Re-fetch GitHub labels and verify type, priority, size, scope and duplicate
   disposition. Remove `status: needs triage` only after this manual review;
   retain it while evidence or decisions are pending. If a "Mark new issues
   for triage" run exists or is still pending for the issue (Actions tab),
   wait for it to finish first: that run adds the label when the issue opens,
   so a removal made before it ends would be undone and the reviewed issue
   would return to the triage queue. If no run will be scheduled, for example
   for an issue created with `GITHUB_TOKEN`, remove the label once the manual
   review is complete.

No bot chooses priority or auto-completes triage. Existing security, checks
and release safeguards remain authoritative; do not create new PR gates.
