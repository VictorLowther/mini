---
name: auditing-skills
description: >
  Use when about to claim a skill works, or when a skill did not load on a prompt that
  plainly matched its description, or before changing wording that shapes behaviour. Not
  for writing the text (the authoring-skills skill).
---

# Auditing skills

A skill is an intervention in behaviour, so it is done when the behaviour changed — not
when the prose reads well. Every claim that a skill works is a claim about a run you have
watched, and the usual finding is that the failure being fixed never appeared without it.

**Run it without the guidance first.** Establish the baseline on the same task, in a fresh
context, before writing or keeping any instruction. If the unwanted behaviour does not
show up in the control, there is nothing to fix: stop, and delete the guidance you were
about to add. Most methodology text fails this test, which is why methodology prose is the
first thing harnesses delete once they start measuring.

## Measuring a change

| Step | How |
|---|---|
| Context | One fresh context per run. A second run in the same window knows the answer. |
| Realism | The full task as it would really arrive, not the failure isolated. Guidance that works on a toy prompt is not proven on a real one. |
| Reps | 5 or more per arm. One run is an anecdote; the interesting signal is spread, not the mean. |
| Reading hits | Open and read each flagged instance. A count from grep overstates compliance and misses the ones that complied into the wrong shape. |
| Comparison | Control arm and guidance arm, same task, same model, same tools. |

Variance is itself a result. A wording that produces consistent behaviour across five runs
beat one that produced the right answer twice and noise three times, even where the noisy
one read better. When two wordings tie, keep the shorter: the text is paid for on every
session, and a long instruction re-read hundreds of times in a long run is a real cost.

## When a skill does not fire

Suspect the description before you suspect the model. For each request in the transcript,
compare what was asked against the descriptions that were offered, and report three things
separately:

1. **Matched, never loaded** — the description did not reach the prompt. Fix by naming the
   user's own words and the observable transition, not by raising the volume. Coercive
   phrasing ("always", "even if they don't ask") is the sign this has already been tried
   and lost.
2. **Loaded late** — read a turn or more after it applied, so part of the work was done
   blind. The trigger is describing the wrong moment; move it to the decision point that
   precedes the work.
3. **Loaded, then ignored** — the body was read and did not change anything. This is a
   body failure: too long to hold, buried verdict, or a procedure competing with an
   incentive you did not name.

The same three failures in a skill that is not yours to edit are worth reporting to the
human with the turn number and the prompt text attached.

## Auditing the files, not just the runs

After a few real sessions, look at which parts were actually opened:

- A `references/` file never opened across several runs: either the body stopped naming the
  reason to open it, or the file is dead. Delete it rather than leaving it as scenery.
- A reference opened on nearly every run: it is part of the procedure, so move it into the
  body and stop paying a second load for it.
- A body nobody opens because the description summarised it: the description is now an
  unmaintained second copy of the body. Strip the summary back to the trigger.
- Terminology that has drifted from what the people using it say: rewrite toward their
  words, not the other way round.

## Judging a change to guidance

Do not judge the edit you just made. Hand the before and after to a fresh context that
never wrote either, with the failure class described, and let it keep or reject. Record the
verdict as `KEEP` or `CONVERGED` with what moved — a score without a delta says nothing
about which edit did it — and carry the follow-ups it raises into the next sweep instead of
dropping them.

Write the kill criteria *before* the change, in the skill's own directory or its commit
message: what observation would make this text unnecessary. Guidance whose reversal
condition has never been stated will be kept forever, and every pack accretes exactly that
way. One concrete tell is enough to act on: when a skill contains more cross-references
than rules, it has stopped being a procedure and become a table of contents — collapse it.

## What never counts as evidence

- The text reads clearly to you. You wrote it and you already know the answer.
- A model recited the rule back. Compliance under inspection is not compliance under
  incentive.
- A green test suite over the skill's *format*. Shape is necessary and says nothing about
  effect.
- "It fired." Loading the file is the cheapest step in the whole mechanism; the run that
  needed it and ignored it also fired.

## When NOT to Use This Skill

Writing or reshaping the description and body: the authoring-skills skill. Deciding whether
a lesson deserves a skill in the first place: the capturing-lessons skill.
