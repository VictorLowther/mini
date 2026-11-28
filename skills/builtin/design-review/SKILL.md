---
name: design-review
description: >
  Use when a spec, RFC or plan exists ahead of its code and needs vetting, or when a
  proposed design already reads as over-built. Not for reviewing work that has already been
  written (the adversarial-review skill).
---

# Design review

A design is reviewed against the codebase it is going to land in, and it is reviewed
**inline**: the reviewer needs the tree open while reasoning about the document, so there
is nothing worth handing to a fresh context. This is the exception to delegating review.

The reason to spend effort here is that a design is where an over-build is cheapest to
reject. Every wrong abstraction that survives this stage becomes a dependency of real code
by next week.

## Start with the code, not the document

Read the modules the plan says it will touch, first and properly. Two of the findings that
matter most are only visible from the code:

- **The thing it proposes to build already exists here**, under another name, and the plan
  would have written a second one.
- **The interfaces it names do not fit the ones in place** — argument shapes, error
  conventions, who owns lifetime. A signature mismatch discovered at implementation time
  costs the plan's whole dependency chain, so check every named contract against the real
  one, and against the conventions the surrounding code follows.

Also establish the standard for the area: if a skill ships that covers this kind of design,
its rules are the criteria; if none does, the codebase's existing conventions are.

## Then read for these, and only these

| Category | The question |
|---|---|
| Conflict | Does the approach contradict how this system already works — its error handling, its ownership of state, its boundaries? |
| Scope | Would this plan still pass with the feature removed? Padding is an Issue. |
| Failure modes | What happens on the inputs it does not name: empty, huge, concurrent, missing permission, partial write, remote unreachable? |
| Rollback | How does it get taken out, and is the data it writes recoverable? |
| Migration | Does existing data or existing callers survive it, and in what order do the changes land? |
| Observability | When it misbehaves in production, what will the logs say? |
| Load | What are the expected volumes, and does the design survive them? |
| Trust | Which inputs are untrusted, and where are they validated? |
| Testability | Can the seams it defines be tested without constructing the world? |

Apply the size ladder before accepting any new component, dependency, option or layer the
plan introduces, and call out the places where a platform or stdlib facility makes a
proposed one unnecessary.

## Calibration, which is what makes this worth reading

- **Silence on a category this design does not touch is not a finding** — it is the correct
  answer. Do not pad a review to show it considered every row.
- **Ambiguity is a Question, not an Issue.** Something the plan leaves open is a decision
  for its author; something that will break is a defect. Reporting every blank line as a
  defect trains the reader to skip the review.
- Every Issue names the concrete failure it prevents, in the form *this will break when X*.
  "Consider adding a retry" is not a finding; "the call fails under a 5s server stall and
  the user sees a blank list" is.
- Prefer deletion to addition in your recommendations, and say what could be cut rather
  than built.

## Output

Three groups, in this order, each empty group omitted rather than declared empty:

1. **Issues** — blocking, each with the failure mode and where in the document it comes
   from.
2. **Questions** — needs the author's answer before implementation; state what each answer
   would change.
3. **Recommendations** — take it or leave it, one line each, no argument attached.

Finish with what you did not read, since a plan can only be checked against the code you
actually opened.

## Do not stall on gaps

Where the plan is silent and the answer is yours to give, decide and record it — *what you
decided, why, and what it costs if wrong* — and keep going. A reviewer that stops at every
blank has produced a questionnaire instead of a review. Four gaps do go to the human,
because they are theirs to own: irreversible or destructive effects on data, anything
security-sensitive, side effects outside the workspace, and a plan so internally
contradictory that every reading is a guess.

## When NOT to Use This Skill

The code already exists: the adversarial-review skill, which is a delegated job. Judging
whether a decision in the plan is over-built once you are the one writing it: the
coding-principles skill.
