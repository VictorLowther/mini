---
name: adversarial-review
description: >
  Use when a change is finished and about to be merged, shipped or called done, or when
  work should be judged by a context that did not write it. Not for acting on findings that
  already came back (the adjudicating-findings skill).
---

# Adversarial review

A review is adversarial when it is trying to find the thing you missed, and the author is
the worst-placed person to do that: same assumptions, same blind spots, and a mild
investment in the current answer. So the reviewer is a fresh context that was handed the
change and none of the history that produced it.

Reviewing inline also spends the working context you still need to act on the result.
Dispatch, and only the findings come back.

## Hand over four things, and no history

1. **The requirement**, quoted from its source rather than paraphrased — what the change
   was for, in the words it was asked for in.
2. **The global constraints, verbatim**: exact values, exact formats, the stated
   relationships between parts. This block is the reviewer's attention lens; a paraphrase
   loses the constraint that was going to be violated.
3. **The change as one artifact**: commit list, diff stat, and the full diff with generous
   context, produced by one command, passed as a *path* to read. Never paste it into your
   own context on the way out.
4. **What no test covers**: the input classes and failure modes the requirement implies but
   nothing exercises, listed deliberately, so the reviewer probes them rather than trusting
   coverage. Point at any recorded decisions it should know the reasoning behind.

Withhold: your session's history, prior-task narrative, and above all your own verdict. A
reviewer told what you concluded reproduces it. If the prompt you are writing contains "do
not flag", "don't treat X as a defect", "at most Minor", or "the design chose this" —
stop. That is pre-judging, and it is usually done to spare yourself a review loop.

## The brief, as a recipe

Write it into the delegation as its own block, and include these terms:

- **Do not trust the report.** Treat the implementer's account as unverified claims about
  the code: possibly incomplete, inaccurate or optimistic. Design rationales are claims
  too — "left it simple per YAGNI" is the author grading their own work. Judge the code on
  its merits; a stated rationale never downgrades a finding's severity.
- **A requirement's silence is not permission.** The spec says what the software must do;
  it does not enumerate every input. A reasonable person's expectation is a requirement.
  Grade such findings by their effect on that person, not by whether the document mentions
  the trigger.
- **Read-only.** Do not edit the checkout, and do not crawl the wider codebase: look
  outside the diff only to evaluate a concrete risk you can name in one line.
- **Do not re-run the suite** the author ran. But warnings and noise in the output the
  author reported *are* findings.
- **No sub-delegation.** A reviewer that spawns a reviewer duplicates one seat at full
  cost, and its verdict counts for nothing.
- **Evidence you cannot see is not evidence that doesn't exist.** If a check is
  unobservable from the diff, say `Cannot verify from diff` and name what would settle it;
  illegibility of the evidence is not invalidation of it.

## What a finding has to contain

Number them, so the human can reply "fix 2 and 5". Each one carries four parts:

**What** — one sentence, in plain English, naming the thing that breaks.
**Where** — `file:line`. Cite lines for every check too: a bare "yes, tested" is an
  unevidenced claim, which is what you are dispatching to avoid.
**The case** — this input or situation leads to this wrong result. No case, no finding.
**If we skip it** — what the human is accepting.

Severity is about trust, not volume: **Critical** = ship-stopper; **Important** = this
change cannot be trusted until it is fixed; **Minor** = polish, coverage could be broader.
Not everything is Critical, and inflating the scale is how a review gets ignored. Two
corrections to the usual bias in both directions:

- A defect the plan itself ordered **is still a finding**, labelled as plan-mandated. The
  plan's author does not grade its own work; the human decides.
- A limitation marked in the code with its ceiling and upgrade condition named is a
  decision, not a finding — unless the expected load has already crossed it.

Style taste, "consider rewriting", and vague worries are not findings. Neither is anything
you did not actually read.

## The report

Begin with the verdict; no preamble and no narration of process. Give the two verdicts
separately — does it do what was asked, and is it built well — because a change can pass
one and fail the other. Then the numbered findings, then **every behavior you considered
and set aside** as out of scope, one line each with the reason: nothing is dropped
silently, and the caller rules on each line. Close with **what was not checked**.

## After the findings come back

Re-review is scoped, not a fresh full pass: per finding, `ADDRESSED` or `NOT ADDRESSED`
with the line that settles it, and new breakage looked for *only* in the fix diff.
"Attempted" is not addressed.

Scale the effort to the risk: a large or irreversible change justifies the full package
above; a two-line fix justifies a shorter brief, not a skipped review. If no subagent
facility exists, review as a separate pass with the file open cold, label it as a
self-review, and say plainly that it is weaker than a fresh reviewer — the human decides
whether that is enough.

## When NOT to Use This Skill

Deciding what to do with findings once they arrive: the adjudicating-findings skill.
Reviewing a design before it is built: the design-review skill.
