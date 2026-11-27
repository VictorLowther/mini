---
name: writing-tests
description: >
  Use when writing or changing a test, when a change adds a branch, a loop, a parser, or a
  money or security path, or when a green suite is being offered as evidence. Not for
  working out why the failure a test just showed you happened (the debugging skill).
---

# Writing tests

A test earns its place by naming a production change that would make it fail. Everything
else in this file is a way of checking whether you can answer that question.

**The gate, before writing the body:** state the change to the code under test that would
turn this test red. If you cannot name one, the test asserts nothing that can break —
redesign it around an observable behaviour, or drop it. Run the gate per test, not per
file.

## Making it fail first

Write the test, run it, read the failure. The failure is the proof that the test is wired
to the thing you think it covers: a test that passes on first run is passing for a reason
you have not looked at yet — wrong target, unreachable assertion, or a fixture that made
the condition true. For a bug fix, the failing test comes before the fix and is the
artifact that shows the bug existed.

Derive the expected value by hand — from the spec, the arithmetic, the sample the human
gave you. Never run the code and paste what it printed: that is a mirror assertion, which
documents today's behaviour and can never be wrong.

## What to test, and at which seam

- Test the **contract your code makes at its boundaries**: what it accepts, what it
  returns, what it writes, what it refuses. Upstream mechanics are their maintainers' tests
  to write; asserting that a library's parser parses is coverage you do not own.
- Where a dependency reaches outside the process — disk, network, clock, randomness,
  environment — put a seam **you** own at that edge and fake your own seam. Do not try to
  fake a library's system calls; wrap the library behind an interface you control and keep
  one integration test running against a real temporary directory, because that is the
  test that catches your abstraction being wrong.
- The mock earns no assertions of its own. Asserting that the collaborator was called is
  testing your fake; assert the effect on your code's output or state.
- A unit that cannot be tested without constructing the world is a unit whose layout is
  wrong: that is a design signal, and the fix belongs in the structure, not in the test.
- Prefer a hand-written fake you can read over a generated mock, unless generating is
  already set up.

## Waiting, timing and concurrency

Wait on the condition, never on a duration. A fixed sleep makes the test slow, flaky and
wrong in the same way every time: it passes when the machine is idle and fails when it is
loaded. If a condition cannot be observed, that is a missing seam.

For concurrent code, use whatever race detector the toolchain has — it proves the race
rather than waiting for a flake to appear. A test that passes with the detector off has
tested less than it appears to.

When a test is flaky, find the state that leaked rather than retrying: bisect the setup by
disabling fixtures until one run's residue stops mattering, then fix the ordering or the
isolation. A retried flake is a bug deferred with extra steps.

## How many, and how much

- New non-trivial logic — a branch, a loop, a parser, a path that touches money or
  security — leaves one small runnable test behind. Trivial changes need none; a suite is
  not a tax on every line.
- One good test per contract, not a grid. Coverage of a line is not coverage of a case;
  the input classes and failure modes nobody exercises are the ones a review has to ask
  about, so list them when a suite is thin by design.
- Check the strong version occasionally: change the code under test on purpose and watch
  which test notices. If none does, the test you wrote is decoration.

## Reporting a result

"The suite passes" is a claim; the command and its output are the evidence. Run the
project's whole suite, not only the file you touched — a change that breaks a caller three
directories away still passes your package. Quote the runner's own summary line, and say
plainly what you did not run. A task's scope bounds the deliverable, not the verification:
a green run of the test you just wrote is not a green suite.

Noise in the output is a finding, not formatting — warnings on a passing run are how
deprecation and races get announced before they get reported.

## When NOT to Use This Skill

The test failed and you need to know why: the debugging skill. Deciding whether the design
is worth building at all: the design-review skill.
