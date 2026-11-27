---
name: debugging
description: >
  Use when a test fails, a build breaks, or observed behavior differs from what the code
  was meant to do, before proposing a fix; also when a second or third patch at the same
  site has not worked.
---

# Debugging

**No fix before a root cause.** Not a discipline for its own sake: a patch applied where
the symptom appeared is a guess that costs the time it takes to write, review, and then
revert when the bug reappears somewhere else. The gate is one question, and you have to be
able to answer it before editing — *where did the wrong value come from?*

## Phase 1 — find out where it breaks

- **Read the whole error**, and the stack, before theorising. The message that names the
  failure is usually the last thing people read; it also carries the file, the line and
  sometimes the offending value.
- **Reproduce it**, and write down the exact steps and how often it happens. An
  unreproducible bug is not a bug you can fix; it is a missing measurement. Collect the
  data that would make it reproducible rather than guessing at code.
- **Check what changed recently** — commit history in the affected files, a dependency
  bump, an environment or config difference, or nothing changed at all, which is itself a
  clue pointing away from your last edit.
- **For anything with more than one component, instrument the boundaries before proposing
  anything.** For each hop — caller to callee, process to process, code to storage — log
  what enters and what exits, then run it once. The run tells you *which layer* is broken.
  Reading the code and forming a theory first is how hours go into the wrong component.
- **Trace the bad value backwards to where it was born**, not to where it was noticed. The
  fix at the point of the exception is nearly always a patch over someone else's bug.

## Phase 2 — compare against something that works

Find the nearest case that behaves correctly and diff it against the broken one — a passing
test, a prior commit, a working config, a sibling code path. Then enumerate **every**
difference, including the ones that look irrelevant. "That can't matter" is the most
expensive sentence in debugging: the difference you dismissed is where the bug usually
lives.

## Phase 3 — one hypothesis, one variable

Write the hypothesis as a sentence: *I think X, and if so, changing Y will make the failure
stop.* Then test the smallest thing that distinguishes it from its alternatives. Change one
variable at a time; three simultaneous edits that make the failure disappear tell you
nothing about which one mattered, and leave two unexplained changes in the code.

"I don't understand this" is a valid finding and should be written down as one. Half-root-
caused is not a stage on the way to root-caused.

## Phase 4 — the fix

The fix arrives as a failing test first, run, read, and then made to pass. That test is the
proof the bug existed and the proof it cannot come back quietly. Make one fix, for one
cause, and keep unrelated cleanups out of the diff: a bug fix that also renames three
things cannot be reviewed, and cannot be reverted cleanly.

After it holds, make the class impossible rather than the instance absent. One validation
says "we fixed the bug"; validation at the boundary and at the point of use says "the bug
cannot happen again". Add the second layer when the input is untrusted.

## When it will not yield

Three or more failed fixes at one site is not a failed hypothesis — **it is the wrong
architecture for the problem you are trying to solve at that location.** Stop, and say so:
list what has been ruled out and what that leaves. Continuing past that point is how a
session spends its whole budget on the tenth patch to a symptom.

Two calibration points worth remembering. Around ninety-five percent of "no root cause
found" is an incomplete Phase 1 — the boundaries were never instrumented — rather than a
genuinely mysterious defect. And a failure you cannot explain is not a failure you may
paper over: if the fix works and you cannot say why, the bug is still there with a bandage
on it.

## The tool is almost never lying to you

Build caches, package managers, test runners and language servers are the least likely part
of the system to be wrong, and blaming them costs a morning. Before clearing a cache or
reinstalling a dependency, exhaust these, in order:

1. the edit did not actually fix the logic;
2. the edit did not reach the binary — wrong file, wrong target, or a build that included
   something other than what you have open (ask the toolchain which files it used);
3. a second call site carrying the same bug, which is why the fix "worked" and did not;
4. a different code path running at runtime than the one you reasoned about — confirm with
   a log line at the top of the suspected function;
5. only then, the environment.

Grep every caller of the function you are about to change. A bug report names a symptom at
one location; the shared code is where the fix belongs, and it also fixes the callers that
were never reported.

## Flaky, and what to keep

A flaky test is a real defect with a timing symptom: wait on the condition rather than on a
duration, and find the state that leaks by bisecting setup until the residue stops
mattering. Never re-run it until it passes.

Record what you **ruled out**, durably, in the session map or a file — a dead trail that
survives a context reset is worth more than a working fix, because the next session walks
into the same trap with a clean memory and no way to know it has been tried.

## When NOT to Use This Skill

The finding came from a reviewer rather than from a failing run, and you are deciding
whether it is real: the adjudicating-findings skill.
