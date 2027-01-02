# Issue guide

> Moved from the root [AGENTS.md](../../AGENTS.md), kept here to keep that file short. Scope: writing, filing, triaging and labeling an issue.
> The root file still applies. Where a rule below says "this file", it means AGENTS.md and its guides.

## Issue and pull request guidance (cubrid-go)

See [the local contributor guide](../../CONTRIBUTING.md). Issues use a simple type-only title (`feat: ...`, `bug: ...`, `docs: ...`) without required module names. Describe the problem or goal, relevant evidence, and a verifiable outcome; keep implementation details provisional. Triage owns validity, duplicates, scope, priority and size. Pull requests and commits use the existing Conventional Commits/CI requirements and document actual changes and checks. The squash-merged PR title drives the Release Please version bump and `CHANGELOG.md`, so do not edit `CHANGELOG.md` in a PR; see [the release process](../RELEASE_PROCESS.md). Do not include internal agent instructions or personal comments in public issue prose.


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
