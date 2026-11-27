-- Per-builtin trigger detection (§7.7 step 16, specified in §12.6 item 1).
--
-- "Was this skill triggered?" is not a model question, it is a database question: the
-- catalog hands the model a path, and the only honest evidence that a description did its
-- job is a tool call naming that path. §12.6 says so plainly - "Detection is a SQL query"
-- - which is why this file, and not a Go package, is the measurement.
--
-- Three things the naive version of this query gets wrong. Each was learned by running it
-- against the real sessions.db, not invented:
--
--   1. The path appears in *writes*. `cat > skills/builtin/debugging/SKILL.md` is the
--      commit that authored the builtin and it lives in the same table as the reads; on
--      the real database it moves adversarial-review from 2 hits to 1. A redirect into the
--      needle therefore disqualifies the call.
--   2. The path appears in prose *about* skills: the survey sessions grep every peer
--      harness's SKILL.md, and an unanchored match for `SKILL.md` hits 59 of 68 sessions
--      for every single builtin. So `needles` carries a fully-qualified path and the
--      caller decides what counts as naming the file - spelling ($HOME, ~, relative) is
--      data, the judgement about what counts as reading it lives here.
--   3. A trial is a *run*, not a row. A `mini -p` invocation that delegated chose from the
--      same catalog either way, so the whole subtree counts, which is what root_id is for
--      (§7.7's schema note: "one indexed predicate with no OR clause to forget").
--
-- Input is two TEMP tables the caller creates:
--   runs(session_id TEXT, skill TEXT, kind TEXT)  one row per trial; 'trigger' or 'avoid'
--   needles(skill TEXT, pattern TEXT)             substrings that name one builtin's body
--
-- Written set-first rather than as a correlated EXISTS per trial. The latter costs one
-- scan per (trial, skill) pair - 6 800 passes over a 17 000-row tool_calls on a database
-- two days old, which measured 47s against the real store. This shape is a single
-- indexed pass over the same rows: 3s of wall clock, most of it opening a 191 MB file.
WITH
-- Every session whose tool calls belong to a trial: the run itself and its subagents.
tree AS (
  SELECT ru.session_id AS run, s.id AS member
  FROM runs ru
  JOIN sessions s ON s.id = ru.session_id OR s.root_id = ru.session_id
),
-- Which (trial, skill) pairs actually named the file, writes excluded.
hit AS (
  SELECT DISTINCT t.run AS run, n.skill AS skill
  FROM tree t
  JOIN tool_calls tc ON tc.session_id = t.member
  JOIN needles n ON instr(tc.command, n.pattern) > 0
  WHERE instr(tc.command, '> ' || n.pattern) = 0   -- `cat > path`
    AND instr(tc.command, '>'  || n.pattern) = 0   -- `cat >path`, `>>path`
)
SELECT
  ru.kind                                AS kind,
  ru.skill                               AS skill,
  COUNT(*)                               AS runs,
  COUNT(h.skill)                         AS hits,
  ROUND(1.0 * COUNT(h.skill) / COUNT(*), 3) AS rate,
  -- §12.6's gate is >= 0.5 for a skill that should fire. The negative rows are scored by
  -- the same threshold inverted: a near-miss that fires more often than not means the
  -- description is claiming territory that belongs to the skill it shares keywords with.
  CASE
    WHEN ru.kind = 'avoid'   AND 1.0 * COUNT(h.skill) / COUNT(*) <  0.5 THEN 'PASS'
    WHEN ru.kind = 'trigger' AND 1.0 * COUNT(h.skill) / COUNT(*) >= 0.5 THEN 'PASS'
    ELSE 'FAIL'
  END                                    AS verdict
FROM runs ru
LEFT JOIN hit h ON h.run = ru.session_id AND h.skill = ru.skill
GROUP BY ru.kind, ru.skill
ORDER BY ru.skill, ru.kind;
