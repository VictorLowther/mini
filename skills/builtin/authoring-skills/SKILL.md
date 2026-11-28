---
name: authoring-skills
description: >
  Use when creating or editing a SKILL.md, or when a skill's name, description or body
  size needs changing. Not for deciding whether a lesson is worth keeping
  (the capturing-lessons skill) and not for judging whether a skill works
  (the auditing-skills skill).
---

# Authoring skills

A skill is a reference card for a technique that has already worked. It is not a
narrative of how one problem was solved, and it is not documentation: it is text that
changes what a session does, loaded only when its description matches the request in
front of it.

**The description is the whole of that loading mechanism.** A body is read only if the
description matches, so a skill whose description is wrong is a file on disk. Everything
below follows from that.

## The description

One sentence, or two, opening `Use when`, naming a condition the reader can observe in
their own current request.

- **Say when, never what.** A description that summarises the procedure gets obeyed
  instead of read, and the body becomes documentation the agent skips. This was measured:
  a description saying "code review between tasks" made an agent perform ONE review when
  the body's flowchart plainly showed two stages. Rewritten as a trigger with no workflow
  in it, the two stages happened. So the description names the doorway, not the room.
- **Key on a transition, not a topic.** "About to claim work is complete" fires at a
  moment. "Code quality" describes a subject and will lose to any skill that names the
  moment better.
- **State the breadth the skill actually has, and never command its own use.** If the
  domain really is all coding work, say "on any coding task" and name the activities: a
  trigger that hides its own scope is a file on disk while the behaviour is being missed.
  What a description may not do is order itself to be used ("always use this", "even if
  they don't ask", "never skip") or assert authority instead of a condition ("the
  definitive", "expert skill") - those are not triggers, and a model obeys them on prompts
  that have nothing to do with the skill.
- **A skill that applies to everything is worth one question, not a vocabulary test.**
  Whether it belongs in the system prompt instead is answered by whether it fires and
  changes behaviour, not by whether it contains the word "any".
- **No coercion, credentials or marketing.** "Always use this", "even if they don't ask",
  "expert skill for", "the definitive" — an invocation instruction is not a trigger, and a
  model obeys one on prompts that have nothing to do with the skill.
- **Name the sibling it defers to, at the end.** `Not for X (the y skill).` Overlapping
  triggers resolve this way, without a priority table anywhere. Point only inside the set
  that ships together; a pointer at a skill that may not be installed is a dead end.
- Include the literal strings a person would type — a file name, an extension, a phrase —
  because those are what the matcher has to bite on.

Under ~250 characters if you can. The description is re-sent to every session, including
delegated ones, forever.

## The body

The spec's own figure for a SKILL.md body is **"< 5000 tokens recommended"**
(`specification.mdx`, tier 2 of progressive disclosure), and mini suggests ~150 lines
beside it. Both are recommendations and `skills/builtin_test.go` enforces neither: it
prints every shipped body's size so a reviewer sees the cost next to the diff. A
recommendation turned into a build failure stops being a judgment and becomes a shape to
write to - the first body that genuinely needs the room gets truncated to clear the gate,
which is worse than the bloat the gate was meant to catch. Line count is also the wrong
unit: cost tracks tokens, and tokens drift from lines with line length.

Judge length by whether the body can be followed in one read. If it cannot, split it and
make the split point a `When NOT to use` line in each half.

Shape that works, in order:

1. One-paragraph overview stating the core principle in its first sentence.
2. The procedure, as steps that produce an artifact — what you write down, run, or check
   at each point.
3. A quick-reference table for the decisions that are made by lookup rather than by
   reasoning.
4. One worked example, short.
5. `## When NOT to Use This Skill`, naming the siblings.

Detail that is only sometimes needed goes in `references/*.md` inside the skill directory,
**one level deep**, named by the body so the reader knows why to open it. Any reference
file over 100 lines gets a table of contents at the top.

## Match the form of the instruction to the class of failure

This is where authoring effort is usually wasted.

| What goes wrong | Write | Do not write |
|---|---|---|
| Ignores a rule that applies at a moment | Conditional on an observable predicate: "if the brief exists, reference it" | An unconditional rule plus exemptions |
| Complies, but output has the wrong shape | Positive recipe or contract: what the output IS, its parts, in order | "Don't restate", "never narrate" |
| Omits a required element from something it already writes | A required slot in the template it fills | Prose reminders near the template |
| Negotiates with a limit | State the limit as a rule with a named exception conditional | "Don't X unless it matters" |

Under a competing incentive, agents negotiate with prohibitions: in head-to-head wording
tests the prohibition arm produced more of the unwanted content than the recipe arm, and
trended worse than no guidance at all. Two corollaries that are easy to get wrong:

- **No nuance clauses.** "Don't X unless it matters" reopens the negotiation the
  prohibition already lost. Express the real exception as its own conditional.
- **Exemption clauses do not scope.** "This limit does not apply to code blocks" still
  suppresses code blocks. If part of the output must be exempt, restructure so the rule
  cannot reach it.

Rules that tie with an equally strong incentive get rationalised rather than followed, so
a rule you expect to be resisted needs its exception stated rather than its force raised.

## Before writing a skill at all

- If the behaviour can be enforced by a check, a lint rule, a type, or a schema
  constraint, build the check and keep the documentation for judgment calls.
- If the rule belongs in one place that already exists, edit that place. One owner per
  rule; siblings cross-reference and never restate it.
- Create one when a procedure has worked more than once and clearly saves time or
  prevents an error. If it repeats, it is a skill; if it is one-off trivia or generic
  advice, it is a cost with no payoff, and it does not get written.
- Prefer improving a skill that already exists to adding a second that overlaps it.
  Two skills whose descriptions both fire is a routing bug you have just authored, and
  the fix is a merge, not a `Not for` line.
- A skill in one of mini's own roots with no `origin: mini-learned` marker makes
  no claim about who wrote it. Rewrite it only if the human asks; otherwise add the
  marker line to your own new skill beside it, and say which is which.
- Write the marker as a two-line block, `metadata:` then `  origin: mini-learned`. The
  flow form `metadata: {origin: mini-learned}` parses under lenient readers and is rejected
  by the Agent Skills reference validator, so a skill written that way is malformed to
  every other tool that might load it.
- If you cannot write a reliable procedure because there are too many unknowns, do not
  write the skill. A vague procedure is a cost with no payoff.

## When NOT to Use This Skill

Deciding whether something is worth capturing, or where to put it: the capturing-lessons
skill. Whether an existing skill actually changes behaviour: the auditing-skills skill.
