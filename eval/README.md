# Per-builtin trigger-rate eval

§7.7 step 16, specified by §12.6 item 1. Asks one question of each shipped builtin:
**when a prompt that needs it is run past the catalog, does the model open the file?**

§12.6's claim is that this needs no subsystem, and it was right. Three pieces:

| file | what it is |
|---|---|
| `testdata/queries.tsv` | 20 prompts: 10 should-trigger (one per builtin), 10 near-miss negatives |
| `detect.sql` | the answer. Pure SQL over the session DB, no dot-commands, one statement |
| `run.sh` | the loop: `mini -p -y -t` per query per run, then `detect.sql` over the result |

## Running it

```sh
go test ./eval/            # the detection half and the fixture. No model, no GPU, ~0.3s
./eval/run.sh --dry-run    # what the sweep would cost, touching nothing
./eval/run.sh              # the sweep: 20 queries x 3 runs = 60 headless invocations
./eval/run.sh --report-only --only debugging
```

**Cost of `./eval/run.sh`:** sixty serial agent runs against whatever model your config
names, each running to completion. On a local GPU that is hours, not minutes, and it is
the only command here that spends inference. It writes nothing outside `eval/.work/`:
`MINI_STATE_DIR` is redirected there, so the sweep gets its own database, its own
extracted builtins and its own result files, and cannot touch a real `~/.mini`.
`--report-only` re-scores the trials already in `eval/.work/manifest.tsv` for free.

**Reading an existing database** is how the ten builtins were measured against real use,
with no inference at all:

```sh
./eval/run.sh --all-sessions --state ~/.mini --db ~/.mini/sessions.db
```

This scores every top-level session as a trial for every builtin, so the rate it prints is
"how often this skill gets read at all", not the §12.6 pass rate. `PASS` there means
>= 0.5 of *all* sessions, which no realistic skill reaches; the numbers, not the verdict,
are the output.

## Scoring

`detect.sql` reports one row per `(kind, skill)`. A `trigger` row passes at rate >= 0.5
(§12.6); an `avoid` row passes at rate < 0.5, because a near-miss that fires more often
than not means a description is claiming territory belonging to the sibling it shares
keywords with. Three real traps are in the query and each is covered by a test: a builtin
written by a heredoc scores zero, not one; another harness's skill of the same name is not
mini's; and a trial counts as its whole run tree, since a delegated read is still the
catalog doing its job.
