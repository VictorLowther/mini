#!/usr/bin/env bash
# Per-builtin trigger-rate eval (§7.7 step 16, §12.6 item 1).
#
# §12.6's claim is that mini already has the plumbing for this - "-p headless runs, the
# session DB recording every call's command text ... so the whole harness is a shell loop"
# - and it is: no new subsystem here, just a fixed prompt set, a loop, and detect.sql.
# Two phases, deliberately separable:
#
#   run     mini -p -y -t <query>, once per query per run, into a private state dir
#   report  ask the database whether each trial's tool_calls named the skill's path
#
# They are separable because the expensive half needs a model and the honest half does
# not. --report-only re-scores an existing manifest, and --all-sessions scores every
# session already in a database, which is how the ten builtins get measured against two
# days of real use without spending a single inference.
#
# Cost of the run phase: 20 queries x 3 runs = 60 headless invocations, serial, each
# ending when the agent finishes the task.
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$here/.." && pwd)
queries=$here/testdata/queries.tsv
detect=$here/detect.sql
# Scratch for a sweep: the private state dir, the built binary and the manifest of trials.
# Kept under eval/ so eval/.gitignore is the one new file that keeps it out of git.
work=$here/.work
# state is the skill root the needles name, and where a live run puts its own database
# and extracted builtins. Overriding it is how --all-sessions scores someone's real ~/.mini.
state=$work/state
db=""
runs=3; only=""; skip_run=0; all_sessions=0; dry=0

usage() {
  cat <<'USAGE'
usage: run.sh [flags]
  --runs N          repetitions per query (default 3, per §12.6)
  --only SKILL      one builtin instead of the whole set
  --report-only     score the existing manifest; makes no model call
  --all-sessions    score every top-level session in the database, running nothing
  --db PATH         session database to score (default <state>/sessions.db)
  --state DIR       skill root to name in the needles (default .trigger-eval/state)
  --dry-run         print what the run phase would cost, and stop
USAGE
}
while [[ $# -gt 0 ]]; do
  case $1 in
    --runs) runs=$2; shift 2;;
    --only) only=$2; shift 2;;
    --report-only) skip_run=1; shift;;
    --all-sessions) all_sessions=1; skip_run=1; shift;;
    --db) db=$2; shift 2;;
    --state) state=$2; shift 2;;
    --dry-run) dry=1; shift;;
    -h|--help) usage; exit 0;;
    *) echo "run.sh: unknown argument: $1" >&2; usage >&2; exit 2;;
  esac
done

# The builtins are whatever ships, not a list copied here: a skill added to the embed dir
# is measured on the next run without this script being edited.
selected=()
while IFS= read -r d; do
  s=$(basename "$(dirname "$d")")
  [[ -z $only || $s == "$only" ]] && selected+=("$s")
done < <(find "$repo/skills/builtin" -mindepth 2 -maxdepth 2 -name SKILL.md | sort)
[[ ${#selected[@]} -gt 0 ]] || { echo "run.sh: no builtin named '$only'" >&2; exit 2; }

nq=$(awk -F'\t' '!/^#/ && NF {n++} END{print n+0}' "$queries")
if [[ $dry == 1 ]]; then
  echo "would run $nq queries x $runs runs = $((nq * runs)) headless mini invocations"
  echo "  state dir: $state   database: ${db:-$state/sessions.db}"
  exit 0
fi

manifest=$work/manifest.tsv
if [[ $skip_run == 0 ]]; then
  mkdir -p "$state"
  # A neutral working directory, emptied on every sweep.
  #
  # The trial's cwd decides which project the session resolves to, and the project
  # decides what goes into the prompt before the question is even asked: the git-root
  # walk for AGENTS.md/CLAUDE.md, the top-level documentation fallback when there are
  # none, and any .agents/skills the checkout ships. Running the sweep from the repo
  # root therefore measures a prompt with mini's own README.md pasted into it - 18 KB,
  # larger than the prompt under test, and full of prose about builtins, the catalog and
  # progressive disclosure. The trials would answer "does this description trigger when
  # the model has also been handed the manual for descriptions", which is not the
  # question §12.6 item 1 asks.
  trials=$work/trial
  rm -rf "$trials"
  mkdir -p "$trials"
  cd "$trials" || { echo "run.sh: cannot enter $trials" >&2; exit 1; }
  bin=$work/mini
  ( cd "$repo" && go build -o "$bin" ./cmd/mini )
  : > "$manifest"
  # MINI_STATE_DIR is the whole isolation story: the database, the extracted builtins and
  # the tool-call result files all move under $work, so a sweep cannot touch the real
  # ~/.mini. mini strips MINI_* from a tool's own environment, so the redirect does not
  # leak into the commands being measured.
  export MINI_STATE_DIR=$state
  while IFS=$'\t' read -r kind skill target query; do
    [[ -n $kind && $kind != \#* ]] || continue
    [[ -z $only || $skill == "$only" ]] || continue
    for ((i = 1; i <= runs; i++)); do
      err=$(mktemp)
      # -p headless, -y because nothing is there to answer a confirmation prompt.
      "$bin" -p -y -t "$query" >"$work/last.out" 2>"$err" || true
      # reportEnd() prints "Session <id> ..." to stderr (cmd/mini/main.go); that line is
      # the only handle from a finished run back to its rows.
      id=$(sed -n 's/^Session \([0-9a-f][0-9a-f-]*\).*/\1/p' "$err" | tail -1)
      [[ -n $id ]] || { echo "run.sh: no session id for $skill/$kind run $i:" >&2; cat "$err" >&2; rm -f "$err"; exit 1; }
      printf '%s\t%s\t%s\n' "$id" "$kind" "$skill" >> "$manifest"
      printf '%-22s %-8s run %d  %s\n' "$skill" "$kind" "$i" "$id"
      rm -f "$err"
    done
  done < "$queries"
fi
db=${db:-$state/sessions.db}
[[ -r $db ]] || { echo "run.sh: cannot read database $db" >&2; exit 1; }
[[ $all_sessions == 1 || -r $manifest ]] || { echo "run.sh: no manifest at $manifest; run it once without --report-only" >&2; exit 1; }

# --all-sessions scores history against a catalog that may not have existed yet, and that
# is not a hypothetical: the first reading of this harness produced a confident table whose
# entire signal came from one session - the conversation that commissioned the harness -
# out of a store whose newest session starts seven minutes after the builtins were
# committed. A rate measured over sessions that predate the thing being measured is not
# zero, it is missing. The numbers are still printed; they are now labelled.
#
# The guard is scoped to this mode because the other two do not need it: a live sweep and
# a --report-only of its manifest both score sessions that ran against the binary that
# just extracted the catalog, so every trial postdates it by construction.

# The bound is the first commit touching skills/builtin, not the extracted root's mtime,
# because mtime lies: on the machine this was written on,
# ~/.mini/skills/.mini-builtin.marker reads 09:23:36 and the catalog was committed at
# 09:36:31 - thirteen minutes before the thing it is supposed to timestamp existed, because
# it belongs to an earlier extract of a different tree.
if [[ $all_sessions == 1 ]]; then
  # First line, not `| head -1`: the script runs under pipefail, and a pipeline that ends
  # in head dies of SIGPIPE once head has what it wants, which would abort the report.
  all_ct=$(git -C "$repo" log --reverse --format='%ct %h' -- skills/builtin 2>/dev/null || true)
  catalog=${all_ct%%$'\n'*}
  if [[ -z $catalog ]]; then
    echo "guard: skills/builtin has no git history here, so these rates cannot be dated"
    echo "guard: against the catalog they score - treat every row as unscored."
  else
    read -r ct hash <<<"$catalog"
    IFS='|' read -r n eligible oldest newest born < <(sqlite3 "$db" "
      SELECT count(*),
             ifnull(sum(created_at >= $((ct * 1000))), 0),
             datetime(min(created_at)/1000,'unixepoch','localtime'),
             datetime(max(created_at)/1000,'unixepoch','localtime'),
             datetime($((ct * 1000))/1000,'unixepoch','localtime')
      FROM sessions WHERE kind = 'top';")
    echo "guard: catalog  $born ($hash) - skills/builtin first committed"
    echo "guard: sessions  $n top-level, $oldest .. $newest; $eligible of $n postdate the catalog"
    if [[ $((n - eligible)) -gt 0 ]]; then
      echo "guard: WARNING  $((n - eligible)) of these $n sessions started before any builtin shipped and"
      echo "guard:           cannot contribute a hit. A rate over them is absent evidence, not a low"
      echo "guard:           trigger rate. Read the eligible count above every verdict below."
    fi
  fi
fi

# One sqlite invocation: needles first (they define the skill set), then the trials, then
# the shipped query. Dot-commands build the inputs so detect.sql stays pure SQL and the Go
# test can exec the identical text through the driver mini itself uses.
{
  echo "CREATE TEMP TABLE runs(session_id TEXT, skill TEXT, kind TEXT);"
  echo "CREATE TEMP TABLE needles(skill TEXT, pattern TEXT);"
  for s in "${selected[@]}"; do
    # Two spellings of one file: where the catalog sends the model, and where the source
    # tree keeps it. A read of either is a read of the skill.
    printf "INSERT INTO needles VALUES('%s','%s/skills/%s/SKILL.md');\n" "$s" "$state" "$s"
    printf "INSERT INTO needles VALUES('%s','%s/skills/builtin/%s/SKILL.md');\n" "$s" "$repo" "$s"
  done
  if [[ $all_sessions == 1 ]]; then
    # No trials of our own: every historical run is scored as if it had asked for each
    # skill, so `runs` is the denominator of "how often does this get read at all".
    echo "INSERT INTO runs SELECT s.id, n.skill, 'trigger' FROM sessions s"
    echo "  JOIN (SELECT DISTINCT skill FROM needles) n WHERE s.kind = 'top';"
  else
    while IFS=$'\t' read -r id kind skill; do
      printf "INSERT INTO runs VALUES('%s','%s','%s');\n" "$id" "$skill" "$kind"
    done < "$manifest"
  fi
  echo ".read $detect"
} | sqlite3 -header -column "$db"
