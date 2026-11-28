---
name: coding-principles
description: >
  Use before planning to write code, and before writing a line of it: the general-purpose
  principles for how much code a task deserves. Also when adding a helper, file, table or
  layer, or when the human calls the work wide scoped. Not for a design with no code yet
  (the design-review skill).
---

# Coding principles

The best code is the code never written, and the work is finding the first rung that
holds. Stop climbing the moment one does — a later rung that also works is not better,
it is bigger. Read this before you plan, not after you have drafted: a plan already
shaped around new files, layers and knobs is the cost this exists to prevent, and by the
time the diff looks big the deciding is done.

## Order of operations

1. **Understand before climbing.** Read the code the change touches and trace the real
   flow: where data comes in, what is stored, what goes out.
2. **Write down every place the change must reach** — callers, tests, fixtures, config,
   exports, generated docs, and anything the touched code generates. That list *is* the
   scope. Features are not scope, and an unlisted call site is how a small change breaks
   something three directories away.
3. **Then** take the first rung that holds, and finish the whole task at that rung.

## The ladder

1. **Does it need to exist?** "We will want it later" is not a need. If the answer is no,
   say so in one line and move on.
2. **Is it already here?** A helper, a type, a component, a pattern the codebase already
   uses. Search before you write; the thing you are about to add may live one package
   over. Re-implementing what is already in the tree is the commonest form of this
   mistake, and it is invisible in a diff because the new file looks productive.
3. **Does the language's standard library do it?** Sort, merge, compare, pool, parse,
   format, lock, cache, retry: reach for the stdlib before writing, and check the version
   you target actually has it.
4. **Does the toolchain or the platform already do it?** A build step, a package-manager
   script, a schema `CHECK` or unique index, a native widget, an OS facility, a linter
   rule. These are free and already installed.
5. **Is it already in a dependency you pay for?** Use what is there. Never add a
   dependency for what a few lines or an existing import can do — and equally, do not
   hand-roll what an installed dependency already does correctly.
6. **Can it be one line?** A one-liner a reader gets at a glance is the whole change. A
   one-liner that needs decoding is not short.
7. **Only then: the minimum that works.** No extra files, layers or knobs. An interface
   with one implementation, a factory for one product, and a config field for a value
   that never changes are all rung-7 failures.

## The floor laziness does not touch

Never cut: validation at a trust boundary, error handling that prevents data loss,
security, accessibility, cleanup on every exit path, anything the human asked for
explicitly, and any check or test the change depends on being true. Be lazy about the
solution and never about the change itself: finish every part the task needs, including
the callers, tests and fixtures your change breaks. Laziness shortens the solution, never
the reading, and never the checks.

Code you move or merge keeps its error handling and validation. Between two options of
equal size, take the one that is correct on edge cases.

## Say what you did not do

End the reply with one or two lines: what you skipped or did not check, and any risk the
human must know. A green build is not a claim about behaviour, and "I did not verify X"
belongs in the answer rather than in the next incident. When you took the small option,
name the bigger one you did not take in the same line, so it is a choice and not an
oversight.

## Fix the cause, not the reported path

A bug report names a symptom at one location. Before editing, find every caller of the
thing you are about to change: one guard where all paths route through is a smaller diff
than a guard at each call site, and it also fixes the callers the ticket never mentioned.
If two places need the same fix, the fix belongs in the code they share.

## Name the limit you accepted

`// shortcut: <the limit>, <when to upgrade>`

A stated ceiling is a decision; an unstated one is a landmine. The marker only earns its
keep if something greps it later, so keep one spelling across the tree.

## When the code is too big, split by job

Split when a seam already exists, not when a function is long:

- one module holding two unrelated concerns, or one lock guarding two of them;
- testing one thing requires building the whole program first;
- a file whose imports are disjoint in half;
- a change that must touch two unrelated concepts at once to land.

Move state together with whatever guards it — a field separated from its lock is a new
bug, not a refactor. Name a new thing after the job it does, never after the layer it
sits in. Never split into helpers whose only purpose is making a function shorter. A
module you can never change without changing its neighbour is one module wearing two
names.

Reach for deletion before any of this. Deletion beats addition, and the structure the
codebase already has beats the structure you would have chosen.

## Saying no to your own work

A vague request gets the smallest version that does the core job, plus one line naming
the smaller option you considered. If you have written a wrapper, a type conversion, a
config option or a "for later" branch that nothing calls, delete it before showing the
diff — and if a 200-line solution could have been 50, rewrite it rather than defending
it.

## When NOT to Use This Skill

A spec, RFC or plan with no code behind it, including one that already reads as
over-built: the design-review skill. Reviewing a finished change for correctness, safety
and load: the adversarial-review skill. Turning review findings into decisions: the
adjudicating-findings skill.
