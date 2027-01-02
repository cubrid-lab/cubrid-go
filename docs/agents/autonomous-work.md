# Autonomous work guide

> Moved from the root [AGENTS.md](../../AGENTS.md), kept here to keep that file short. Scope: agents that work without a person directing each step.
> The root file still applies. Where a rule below says "this file", it means AGENTS.md and its guides.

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
