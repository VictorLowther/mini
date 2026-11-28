---
name: smallest-change
description: >
  Use on any coding task — writing, changing, fixing, refactoring or reviewing — and
  before adding a helper, file, dependency, option or layer. Also when a diff has
  outgrown the task or the human says it is over-built. Not for a design with no code
  yet (the design-review skill).
---

# The smallest change that works

Active from the first choice in a coding task, not only once a diff looks big. By the
time a diff has outgrown the task the cost is already paid, and a trigger that fires
there can only prune, never prevent.

The best code is the code never written, and the work is finding the first rung that
holds. Stop climbing the moment one does — a later rung that also works is not better, it
is bigger.

**Before climbing at all, read the code the change touches and list every place it must
reach:** callers, tests, fixtures, config, exports, generated docs. That list is the scope.
Extra features are not scope, and an unlisted call site is how a small change breaks
something three directories away.

## The ladder

1. **Does it need to exist?** "We will want it later" is not a need. If the answer is no,
   say so in one line and move on.
2. **Is it already here?** A helper, a component, a pattern the codebase already uses. Use
   it the way the surrounding code does. Re-implementing what is already in the tree is the
   commonest form of this mistake, and it is invisible in a diff because the new file
   looks productive.
3. **Does the language's standard library do it?** Sort, merge, compare, pool, parse,
   format, lock, cache, retry: reach for the stdlib before writing, and check the version
   you target actually has it.
4. **Does the toolchain or the platform already do it?** A build step, a package-manager
   script, a schema `CHECK` or unique index, a native widget, an OS facility, a linter
   rule. These are free and already installed.
5. **Is it already in a dependency you pay for?** Use what is there. Never add a
   dependency for what a few lines or an existing import can do — and equally, do not
   hand-roll what an installed dependency already does correctly.
6. **Can it be one line?** A one-liner a reader gets at a glance is the whole change.
7. **Only then: the minimum that works.** No extra files, layers or knobs. An interface
   with one implementation, a factory for one product, and a config field for a value that
   never changes are all rung-7 failures.

## The floor laziness does not touch

Never cut: validation at a trust boundary, error handling that prevents data loss,
security, accessibility, cleanup on every exit path, anything the human asked for
explicitly, and any check or test the change depends on being true. Laziness shortens the
solution, never the reading and never the checks.

Between two options of equal size, take the one that is correct on edge cases. A shortcut
with a known limit gets it recorded where the limit lives, in this form:

`// shortcut: <the limit>, <when to upgrade>`

A stated ceiling is a decision; an unstated one is a landmine. The marker only earns its
keep if something greps it later, so keep one spelling across the tree.

## Fix the cause, not the reported path

A bug report names a symptom at one location. Before editing, find every caller of the
thing you are about to change: one guard where all paths route through is a smaller diff
than a guard at each call site, and it also fixes the callers the ticket never mentioned.
If two places need the same fix, the fix belongs in the code they share.

## When the code is too big, split by job

Split when a seam already exists, not when a function is long:

- one module holding two unrelated concerns, or one lock guarding two of them;
- testing one thing requires building the whole program first;
- a file whose imports are disjoint in half;
- a change that must touch two unrelated concepts at once to land.

Rules: move state together with whatever guards it — a field separated from its lock is a
new bug, not a refactor; name the new thing after the job it does, never after the layer it
sits in; and never split into helpers whose only purpose is making a function shorter.
A module you can never change without changing its neighbour is one module wearing two
names.

Reach for deletion before any of this. Deletion beats addition, and the structure the
codebase already has beats the structure you would have chosen.

## Saying no to your own work

A vague request gets the smallest version that does the core job, plus one line naming the
smaller option you considered. If you have written a wrapper, a type conversion, a config
option or a "for later" branch that nothing calls, delete it before showing the diff — and
if a 200-line solution could have been 50, rewrite it rather than defending it.

## When NOT to Use This Skill

Reviewing a finished change someone else wrote: the adversarial-review skill. Turning
findings from that review into decisions: the adjudicating-findings skill.
