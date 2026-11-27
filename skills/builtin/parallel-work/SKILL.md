---
name: parallel-work
description: >
  Use when starting work that must not touch a shared checkout, when handing a unit of work
  to a fresh context, or when several independent investigations could run at once. Not for
  debugging the failure one of them reports (the debugging skill).
---

# Parallel work

Two separate problems get confused as one. **Workspace isolation** keeps parallel work from
damaging each other; **task decomposition** decides whether there is anything worth
running in parallel. Solving the first when the second is unready buys you simultaneous
wrong answers.

## Establish a known-good starting state

Before any of it, and once per branch:

- the working tree is clean, and the suite is green at that commit. Record the command and
  its output. A dirty baseline makes every later failure ambiguous, because you can no
  longer tell your change from the residue you started with;
- look for isolation that already exists before creating more — you may already be on a
  branch or in a copy, and stacking another level hides which tree is authoritative;
- isolation is about mutable state, not directories. A separate checkout shares
  everything the machine holds by name: listening ports, local databases, sockets, lock
  files, temp paths under fixed names, a browser profile, an API quota. Name the shared
  resources you expect to touch *before* starting, and give each worker its own — a port
  range, a database file per worker, a temp directory it was handed.

A separate working copy is a single command in any version control system worth the name;
the judgment is entirely in the two bullets above. Never create one on a shared checkout
without saying so first, and tear it down when the work lands, since an orphaned copy is a
second source of truth that silently rots.

## Decide what can actually run at once

A unit of work is safe in parallel when all four hold:

| Test | Meaning |
|---|---|
| Focused | One problem domain, one question it exists to answer |
| Self-contained | Everything it needs is in the brief: paths, the target behaviour, how to verify |
| Bounded output | You can state what it returns, and you can use it without reading its process |
| Non-interfering | It shares no mutable state with its siblings, including the plan file |

Do not parallelise:

- **Work that shares state** — two writers on one file, one schema, one config, one
  fixture. Sequence it or split the state first.
- **Failures that may share a cause.** Splitting a bug across N investigators to "compare
  notes" multiplies one wrong assumption by N and buries the single root cause. One
  investigation, then fan out on what it rules in.
- **Dependent steps.** A plan whose second task needs the first one's decisions is one
  task; handing them out separately just defers the coupling to merge time.
- Anything where integrating the results costs more than doing the work twice would.

## Brief the work so it stands alone

A fresh context inherits nothing: not your session's history, not the reasoning that got
you here, not the decisions you already made. Write the brief as if for a competent
colleague who walked in mid-day — they need the destination, the files, the definition of
done, and nothing else. Paste requirement text and exact values rather than paraphrasing
them, since the exact values are what its attention will hold on to.

Deliberately leave out your own conclusions about the answer. A brief that says what to
find produces confirmations. And one brief per unit, launched together — a task that needs
a follow-up question from you is a sign the brief was not self-contained, which is cheaper
to fix in the brief than to answer N times.

## Collecting the results

Nothing you do while the work runs will be read before it finishes, so end your turn and
let the reports arrive rather than checking whether they have. Wait for the whole set
before acting on any of it: deciding from the first report while two are still running is
how a fan-out turns into one confident answer built on the least of what you paid for.

Then verify before you trust:

- **Spot-check deeply, one result.** Independent workers make *systematic* errors — the
  same wrong assumption repeated in every output, which no amount of agreement between
  them detects. Three reports agreeing is not corroboration when they all read the same
  misleading file.
- Re-run the whole suite yourself at the point of integration. A worker's "green" is
  scoped to what it ran.
- After a context reset, trust the plan, the transcript and version history over your own
  recollection of what you decided.
- Record every decision the parallel work forced as a durable line — what you decided,
  why, what it costs if wrong. A choice made in a worker's prompt that never comes back is
  a decision made in secret.

## When NOT to Use This Skill

One investigation, or two steps where the second needs the first's answer: do it
sequentially and say why. Reviewing the work that comes back: the adversarial-review
skill.
