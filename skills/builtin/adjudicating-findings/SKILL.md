---
name: adjudicating-findings
description: >
  Use when a review, audit or subagent report has come back with findings that have to
  become decisions, when a finding looks wrong, or when a fix round has already failed
  twice. Not for running the review (the adversarial-review skill).
---

# Adjudicating findings

A reviewer's output is not a work queue. It is a set of claims from a context that saw the
diff and not the reasons, so the findings have to be ruled on before they are acted on —
and the ruling is the caller's, whoever wrote the code.

**Verify the report is accurate before implementing anything in it.** The reviewer never
ran your code and may have read the wrong line.

## The gate, in order

Read → understand → verify → evaluate → respond → implement. Skipping to implement is the
failure this whole file exists to prevent.

What not to do at the respond step: agree effusively, thank, or announce that you are
implementing it. "You're absolutely right" before verification commits you to a fix you
have not evaluated. State the fix, or state the objection; delete the pleasantries from
the reply and the change alike.

**Partial understanding blocks everything.** Findings often travel together — a missing
test and a missing validation are frequently one defect seen twice. If you can act on item
3 but not item 4, you have not understood item 3. Ask, or read until you can explain both,
before touching either.

## The five checks before accepting external feedback

1. Is it **technically correct for this codebase**, not merely correct in general?
2. Does implementing it **break something that works now**?
3. Is there a **reason the code is the way it is** that the reviewer could not see?
4. Does it hold on **every platform and version** you support, or only the one it was
   written against?
5. Does the reviewer **have context you have and it was not given**? If so, that context
   belongs in the next brief — the gap is yours, not theirs.

Be skeptical, and check carefully in both directions: a finding that reads as obvious is
the one nobody verifies. If a suggested addition is a feature nobody asked for, grep for
whether it is used before building it.

And be willing to be wrong out loud: if you pushed back and the evidence says otherwise,
correct your pushback with the fact that settled it rather than quietly complying.

## Sort first, then act

The reviewer's severity labels are advice; the gate is yours. Re-grade every finding by its
**effect on the person who inherits the code** — a reviewer who set something to Minor
because the specification did not mention it has graded the specification, not the effect.

Then handle the residue:

- **Every "cannot verify" line is yours to resolve.** The reviewer held the diff; you hold
  the plan and the cross-task context. None of those items block the rest, and all of them
  need an answer from you.
- **Every set-aside line becomes a decision you record**, because the reviewer deliberately
  did not rule on it.
- Polish items go on the ledger as notes; they do not need a ruling, and they do not get
  silently dropped either.

## One fixer, one list

When the findings do need code, dispatch **one** fix pass holding the complete list — not
one fixer per finding. Per-finding fixers each rebuild context, each re-run the suite, and
each can see only its own item; a real session's per-finding fix wave cost more than the
implementation it was fixing.

Loop with a bound: fix, scoped re-review, repeat. **Adjudicate only at the cap.** Parking
a disputed finding early, in order to end the loop, is pre-judging wearing a different
name. At the cap there are two honest outcomes, and both get written down:

- `Ruling: <why the code stands>` — the finding is wrong, or true but deferred, with the
  cost of being wrong named;
- real and load-bearing — fixed, with the verification that shows it.

A silent discard is forbidden. A ruling that dies with the session was a decision made in
secret, so report the rulings with the result, exhaustively, including the findings you
rejected.

## When a round fails twice

A second or third failed fix at the same site is information about the finding, not about
your persistence. Before round three: re-read the finding, then re-check that the finding
describes a real defect at all. If it does and the fix keeps not holding, the defect is
structural — the reviewer found a symptom of a design problem, and patching the symptom
again will produce a fourth failure. That is the moment to escalate rather than retry, and
escalating means changing something: the context you hand over, the size of the unit, or
the plan itself. Never ignore an escalation, and never make the same unmodified attempt
again on the strength that it might work this time.

## When NOT to Use This Skill

Producing the findings in the first place: the adversarial-review skill. When the finding
is a failing test rather than an opinion: the debugging skill.
