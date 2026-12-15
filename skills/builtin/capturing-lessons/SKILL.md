---
name: capturing-lessons
description: >
  Use when a session has paid effort to discover something — a re-derived decision, a
  reverted edit, a correction from the human — that is about to be written off as a
  one-off. Not for writing the file (the authoring-skills skill) or judging whether it
  works (the auditing-skills skill).
---

# Capturing lessons

The difference between a session that gets better and one that starts over is whether the
cost of discovery was paid once or paid again. Most of it is paid again, because the
finding stayed in a transcript nobody re-reads.

A skill is the durable form. Write one when a future session would otherwise spend turns
arriving at the same answer, and only then.

The lighter form is a lesson in one of the two memory margins: a human correction, a decision you had
to re-derive, or a non-obvious fact about this repo that will matter next session. One
newest-first bullet in `learned.md` is enough, and the system prompt names the real
root. Do not turn a single fact into a skill, or a repeatable procedure into a bullet.
This skill's gate is for the heavier form; a lesson still needs a path or a transcript
quote as evidence.

## Pick the right surface

The map is small and durable; the territory is what actually happened, kept verbatim in
past sessions. An annotation goes on the map and carries a coordinate back to its trail
in the `_(context: ...)_` suffix: a session and seq, a file path, or a command you ran.
A claim you cannot point at is a guess. Before relying on an annotation, check it
against current files; when they disagree, edit the annotation.

| Finding | Surface |
|---|---|
| A repo fact, decision or correction | This project's `learned.md` |
| A preference, idiom or correction about how you work, true in any repo | `<state>/memory/learned.md`, the common margin |
| A repeatable procedure that worked more than once | A learned skill: a project route, or a general one after it survives another repo |

Scent from `history` is a cue for where to dig, never a verdict about what matters.
Read the verbatim window before turning a hit into an annotation.

## The gate, before anything else

Three questions, in order. A "no" to the first two kills it; a "no" to the third means
edit, not add.

1. **Would a session that had never seen this fail the same way?** If the answer was
   obvious once you had the file in front of you, it is obvious next time too, and the
   skill is padding.
2. **Is this a judgment call?** If a check, a lint rule, a type, a schema constraint or a
   CI step can enforce it, write that instead and keep documentation for the things that
   need a reader.
3. **Does a rule like this already have an owner?** Read the skill list you were given and
   grep the learned roots before creating anything. Prefer improving the existing skill;
   merge duplicates rather than adding a second statement of the same rule. Two owners of
   one rule drift apart, and nothing detects the drift.

If you cannot state a reliable procedure — too many unknowns, the outcome depended on one
context — do not write the skill. A vague procedure is a permanent cost.

## Signals worth noticing in your own work

These are countable in the transcript, which is what makes them usable mid-session:

| Signal | Threshold | What it means |
|---|---|---|
| Same file read again | 3rd time | Its contents were needed and not kept |
| Same search re-run | 3rd time | The answer was never written down |
| Same edit re-attempted | 2nd time | The first attempt did not hold |
| Same command, same failure | 2nd time | A dead trail being re-walked |
| A conclusion restated that was already stated | 2nd time | A decision re-derived; quote both places |
| A correction from the human | 1st time | Highest value: your reading differed from theirs |
| A reverted edit or a "actually, that was wrong" | 1st time | A wrong model of the code, worth fixing in words |
| Two delegations with the same brief | 2nd time | The brief itself is the reusable artifact |

Not signals: routine status checks, running the test suite, and re-reading after a
compaction — that cost belongs to compaction, not to a missing skill.

Anything you cannot point at is not a finding. Every captured claim needs a `path:line`, a
command you ran, or a transcript quote. Memory of what happened is not evidence.

## Where it goes

Skills an agent writes live in mini's state directory, never in the checkout, so a
captured lesson can never dirty someone's working tree by accident:

```
<state>/projects/<slug>/skills/<name>/SKILL.md   project-scoped: belongs to this repo
<state>/skills-learned/<name>/SKILL.md           general: true of any repo
```

`<state>` is `~/.mini`, or `$MINI_STATE_DIR`. `<slug>` is the project directory's basename
plus a hash of its full path; run `mini` in the checkout and read the skills root it lists
rather than guessing it.

There is no command for this. Write the file with the shell: create the directory, write
`SKILL.md`, and the next catalog scan picks it up — a skill that appears mid-session is
announced to the model as a notice rather than silently changing the prompt.

Precedence is fixed and you cannot override a human with it. A learned skill whose `name`
matches one in a `.agents/skills` directory loses: the human's copy is the one that loads,
and the scan warns that yours is shadowed. Label what you wrote so a person reading the
directory knows who authored it — `metadata:
  origin: mini-learned` in the frontmatter is
conventional and ignored by the loader.

**Project-scoped is the default home.** A procedure learned while working in one repo
usually turns out to depend on that repo, and moving it later is one `mv`. Promoting to the
general root is likewise a `mv` between those two paths; it is deliberately not a command,
because the test for "general" is whether it survived more than one project. Publishing to
a team is never yours to do: that means committing into `.agents/skills`, which a human
decides.

## What does not become a skill

- One-off trivia about a single file, ticket or machine.
- Generic advice a competent session would do anyway.
- Anything the system prompt already says — restate it and you have created a second copy
  to go stale.
- Time-sensitive facts, unless the skill marks them as such and names what replaces them.
- A narrative of the session. Extract the technique; delete the story of finding it.
- Your own mistake, alone. Capture the rule that would have prevented it, phrased as the
  rule, not as an apology.

## When NOT to Use This Skill

The file's shape, the description recipe and the size ceiling: the authoring-skills skill.
Whether a skill you already wrote is earning its place: the auditing-skills skill.
