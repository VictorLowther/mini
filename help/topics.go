package help

// overview answers `mini help`. It says what the program is before it says what to
// type, because the first question after an install is whether this is the tool that
// was wanted at all.
const overview = `mini - a local bash agent

mini runs a conversation with a model served on your own machine and does what it
asks: it issues shell commands against this environment, reads the results, edits
files, and submits an answer when it is done. Nothing is sent anywhere except the
model server you point it at, and every command it runs is a command you can see.

The model is served by a local OpenAI-compatible server (sushi by default). The
conversation, its cost, and every command's complete output are kept in a session
database under ~/.mini, so a run can be resumed, exported, or simply looked at later.

There are two front ends. The desktop window is the default and holds one tab per
session; -p runs headless on stdout with prompts on stdin, which is what scripts and
a piped stdout get.`

// written is the guide, in reading order: start here, then the machinery in the order
// a run meets it, then what outlives the run.
var written = []Topic{
	{
		Name:    "running",
		Summary: "starting a session, choosing a model, resuming one",
		Body: `Running mini

  mini                          open the window with no conversation in it
  mini -t "..."                 open the window already working on that task
  mini -r                       resume this repository's most recent session
  mini -r 3f9a                  resume the session whose id starts 3f9a
  mini -p -t "..."              headless: transcript on stdout, prompts on stdin
  mini --version                print the version and exit

The window opens on a start form rather than a conversation: it does not create a
session, claim one, or ask the server anything until you say what you want. Tabs you
quit with come back next time. The first time, when no model server is configured,
it asks for the endpoint, lists the models it can reach, and tries one short prompt
before saving any of it — ` + "`mini config setup`" + ` runs the same wizard in a terminal.

Flags are the fast overrides:

  -m, --model NAME              which model to ask for
  --url URL                     the server to ask (default http://127.0.0.1:1234)
  -t, --task TEXT               the first thing to work on
  -c, --config KEY=VALUE        override one setting, repeatable; a file path layers
  -o, --output FILE             write a trajectory JSON after every step
  -y, --yolo                    run commands without asking (see: modes)
  -p, --print                   headless; also implied when stdout is not a terminal
  --exit-immediately            end the run at the submission instead of asking
  --thinking LEVEL              reasoning effort: off|low|medium|high|xhigh|max
  --max-tokens N                cap one response's output tokens
  --log-file PATH               also write DEBUG logs here
  --cpuprofile, --memprofile    profile the whole run

Nothing needs to be installed to talk to a model, and nothing is remembered that you
did not set: a credential comes from model.api_key, MINI_API_KEY, or the setup wizard,
is sent only as an Authorization header, and is stripped from the environment of every
command the model runs.`,
	},
	{
		Name:    "modes",
		Summary: "confirm, yolo and human; the action whitelist",
		Body: `Confirmation modes

mini asks before it runs something, and how loudly depends on the mode:

  confirm  the default. Every batch of commands is shown and needs your enter.
           Typing text instead of pressing enter rejects the batch, and what you
           type is sent to the model as the reason.
  yolo     nothing is asked. Commands run as soon as they are issued.
  human    the model is not asked for anything. What you type is the command,
           and it runs.

Set it per run with -y, per machine with the setting agent.mode, or per session in the
window with Run ▸ Mode (⌥1 ask, ⌥2 run without asking, ⌥3 type it yourself). The window's
title and the menu's checkmark both say which mode the selected session is in, because
the mode decides whether a keystroke runs something and guessing is not good enough.

The prompt says why it is asking. That is deliberate: "not whitelisted" and "you asked
to be asked" look identical from the outside, and a human who is nagged without being
told what would stop it turns the gate off instead of fixing the pattern.

The whitelist (agent.whitelist_actions) is a list of regular expressions, and its
rules are stricter than they look, on purpose:

  - an entry must match the WHOLE command, not a substring of it;
  - the command is parsed as bash first, so a ;, &&, ||, pipe or newline splits it
    into separate commands and every one of them must be authorized on its own —
    ` + "`git status`" + ` does not authorize ` + "`git status; rm -rf /`" + `;
  - anything that cannot be reduced to plain simple commands asks regardless: a
    subshell, a loop, a redirection, a heredoc, an assignment, and any word
    containing $( ), backticks, ${ }, <( ) or $(( );
  - quoting is honoured, so ` + "`echo 'a; b'`" + ` is one command;
  - no matcher can cover two things: an entry authorizes the program, not the files a
    glob or brace expansion later fans out to; and a whitelisted program that execs
    its own arguments (find -exec, xargs, awk system(), python -c) is authorized to
    do exactly that.

An empty whitelist and no whitelist are the same answer to the code — ask about
everything — but only one of them is legible to a reader, which is why the shipped
config writes ` + "`[]`" + ` out. A mode value that is not one of the three above is rejected
at startup rather than silently disabling the prompts.

Reading files (agent.read_allow, agent.read_deny, agent.read_outside_workspace)

The ` + "`read`" + ` tool is governed by paths rather than command text, so it has its own
lists. ` + "`~`" + ` is expanded, a relative entry is relative to the working directory, and
an entry naming a directory covers everything under it. Matching happens after
symlinks are resolved, so an entry names the file that will be opened rather than
the spelling used to reach it.

  - a read_deny entry refuses, and the only thing that re-opens it is a read_allow
    entry nested inside it: deny ~/.aws plus allow ~/.aws/config reads that one
    file and nothing else in the directory;
  - read_allow can also add a root outside the working directory — it is a
    whitelist, not only a carve-out;
  - read_outside_workspace says what to do with a file in none of the above:
    ask (the default) prompts in confirm mode, deny refuses it, allow is silent.

The working directory, this program's own state directory (where command output
files live, which the jobs listing tells the model to read) and every skill
directory are readable without being listed.

When a read is what a prompt is about, two extra keys answer it: /a allows that
directory and /f that one file, for the rest of this session only. They are not
offered on a command confirmation, because there is nothing to grant, and they do not
write any file — a grant that survived the window closing without saying so would be
a setting the human believes they removed by quitting. To make one stand, put the
path in agent.read_allow.

WHAT THIS DOES NOT COVER: the shell. ` + "`read`" + ` obeys these lists and ` + "`cat`" + ` does not,
because mini has no OS sandbox to put the same lists into yet — the way zero and
codex make a deny mean cannot rather than should-not. Until that exists, treat
read_deny as a policy the agent is held to and a record of what you wanted, not
as a protection against a model that goes looking elsewhere. The refusal the model
gets says so, and tells it not to try the other door.`,
	},
	{
		Name:    "jobs",
		Summary: "background commands, their output files, and how results arrive",
		Body: `Background jobs

A command that will outlive the wait is started with background: true, and the tool
returns immediately with a job id, where its output is being written, and how much of
it there is so far. The command keeps running while the agent does something else.

Results are delivered, not fetched. At the next step boundary the harness appends one
message covering everything that ended since the last one — id, exit status, how long
it ran, the path, the counts — and the model reads the file itself when it wants the
bytes. That means:

  - do not poll a log or sleep to wait for a job. You will be told when it ends,
    without anyone typing, and a turn spent checking is a turn paid for to learn
    something you were going to be told anyway.
  - a job outlives a turn, never a session. Closing the session stops it; ending the
    turn does not.
  - jobs lists what this session started and where its output is accumulating;
    job_kill ends one, or all of them. Neither asks for confirmation, because reading
    the registry claims nothing and a kill only ends work that already passed the
    gate when it started. Asking before letting a runaway be stopped would make the
    mitigation slower than the problem.
  - a job that was started and then found gone is reported as an ending, not a
    silence, and a run that ends with jobs still owed is not finished.

The window shows running work in its own card region, so a session that looks idle may
be waiting on something with a name and an elapsed time.`,
	},
	{
		Name:    "subagents",
		Summary: "delegating a task to another session of the same model",
		Body: `Subagents

The agent tool hands one task to another session — the same model, its own transcript —
and reports back in text. It works in this session's directory unless you pass a workdir;
a child reading another checkout or working in a git worktree should name that
directory, and it must already exist. It is a job by construction: the
registry already owned the row, the output file, the terminal state and the delivery at
a step boundary, so spawning cost one new kind rather than a new mechanism, and jobs
and job_kill work on a subagent with no changes.

What that implies:

  - the report is the child's final turn, but not its last word: a parent that
    needs more sends a follow-up with job_send, which resumes the child's session
    with its full history rather than starting it over. Write the report as if it
    were all that gets read, because it is what gets read first.
  - waiting is the correct move after delegating. A parent that keeps working beside
    its children has not delegated anything; it has run the task twice, on the same
    model, in the same tree, and paid for both.
  - a child cannot spawn children. That is enforced by omission rather than refusal:
    the tool is absent from its advertised set, so the model is never told about a
    capability it would then be denied. The store refuses a grandchild outright as
    well, which is why a subagent has no subagents even in a future where the tool
    reappears.
  - in the desktop window a child starts behind the Agents panel rather than in a
    tab of its own. Clicking it there shows its transcript; clicking again hides it.
    A prompt from a hidden child brings its tab back, because a question nobody can
    see is not a question anybody answered.
  - a child's confirmations say whose command it is. A window with a queue of
    subagent asks is otherwise the place where a human approves rm -rf build/
    believing it was their own conversation.
  - a child inherits its parent's project, configuration and skills even when
    a workdir points it at another directory, and its transcript lives in the store like anyone else's —
    exportable by id, collected with its parent by gc, and never judged on its own.`,
	},
	{
		Name:    "compaction",
		Summary: "summarizing the earlier context when the window fills",
		Body: `Compaction

The live context is append-only. Nothing rewrites history to make it smaller, because
every edit to the leading bytes throws away the server's cached prefix and makes the
next turn pay to re-read the whole conversation.

The one exception is deliberate and rare: as the conversation approaches the context
window, mini summarizes the middle into a single card and continues. It runs at
90% of the window by default (agent.compact_threshold_ratio), keeps the most recent
agent.compact_keep_tokens verbatim, and never touches the first two rows — the system
prompt and the task — so the instructions and the request themselves are not paraphrased.
A summary supersedes the one before it rather than stacking beneath it.

To do it on purpose: Run ▸ Compact now in the window, /compact in print mode. It arms
the event; it runs on the agent goroutine at the next step boundary, before the model
is asked, never from the UI thread, because it is itself a model call. If the agent is
not running there is nothing to compact, and it says so.

Turn it off with agent.compact_enabled: false, which stops the loop summarizing by
itself while the manual request still works — the choice a long-lived conversation
makes when its verbatim history is worth more than the latency of the turn that loses
it. Nothing in compaction is a memory of its own: there is no vector store and no
retrieval step. The summary is the record of what was dropped, and the transcript in
the database still holds every word.`,
	},
	{
		Name:    "tools",
		Summary: "the tools the model is offered, and the bar a new one must clear",
		Body: `Tools

mini gives the model these, and no file-editing verbs:

  bash        run a command; long work moves to the background rather than being killed
  read        read a file by line or byte range; 100 lines by default, 5000
              inside a skill location, so a skill is read whole rather than paged
  jobs        list this session's jobs and where their output is accumulating
  job_kill    end a job, or all of them
  agent       delegate one task to a subagent, then wait for its report
  job_send    deliver a message to a running or finished job, to steer it
  ledger      keep the session's map: the route, what was ruled out, whose move it is
  history     search past sessions, or read a verbatim window of turns from one

The count is not written down on purpose: this list is checked word by word against
the advertised set by a test, and a number that was true when it was typed is the
kind of detail that quietly becomes wrong.

Editing is done with bash — cat, sed, patch, a heredoc — because a text file is
reachable from a shell and every extra tool is prompt text the model reads on every
turn of every session. That is the bar a new tool has to clear: not "would be
convenient" but "cannot be done with what is already here".

ledger is the first tool to clear that bar in writing, and it does so on two
things bash cannot do. A plan kept in a workspace file is project state, not session
state — it is not re-read after a restart, it is not what a compaction re-injects,
and it is not something the window can render, because a shell command is a string
to the harness. The map is stored on the session, survives every compaction whole
and verbatim rather than paraphrased, and is visible to the human watching. It is
a map rather than a to-do list because the route changes and whose move it is
matters as much as what has been done.

The list is one value with three renderings: the tools array in the request, the set
of names the parser will accept, and the "Your tools" section of the system prompt.
The third is generated from the first, which is what keeps them honest — an
advertised tool the parser rejects is a model told about a thing it cannot do, and a
tool removed from the array but left in the prose is a request that gets refused for
no visible reason.

Capabilities are hidden, not refused. agent is the only tool a subagent is not
offered, so a child never sees a spawn it would be denied; everything else a
top-level session has, its children have too.

Every map starts empty, in both kinds of session. Nothing seeds a destination from
the opening message any more, because that message is a starting point and not a
goal: a top-level session may need a round or two of conversation before there is
something actionable to write down, and a seed made whatever the human typed first
into a destination they never agreed to, under their own name. The objective is
writable once, by whoever gets there first, and immutable after that -- the human
through --goal or Session > Set goal, or the model in the call that creates the
route. A child's prompt tells it to name its own, since its opening prompt is its
task.

A call with an empty object ({}) resets the map completely - destination, route,
condition, floor and the look-back record. That is how a session starts over when
the finished task's objective would mislead the next one: the one-shot rule stops
the model amending a destination, not discarding a map that is no longer true.
An empty items array clears only the route, and a call that forgets items is
refused.

Setting a goal from the window is also what tells the model one exists. The live context
carries no map block - re-showing it every turn would break the prompt cache the
append-only history is built to preserve - so a destination written while a session runs
would otherwise sit in the store unread. The goal pane arms one notice, delivered at the
next step boundary, telling the model to call ledger and read the map. It quotes the
event and not the objective, and it fires once per change.`,
	},
	{
		Name:    "instructions",
		Summary: "AGENTS.md and CLAUDE.md files mini points the model at",
		Body: `Instruction files

mini looks for AGENTS.md and CLAUDE.md beside the code - from the git root down to the
directory the session started in, general first - and for the operator's own
~/.mini/AGENTS.md. If the repository has no agent-specific instruction file anywhere, the
search also names its top-level documentation (README, CONTRIBUTING, BUILDING and a few
peers, at the root only, never a recursive crawl of the documentation directory).

The prompt lists those paths. It does not paste their contents.

That is the design, not a cost measure. Injecting bodies puts prose the model never asked
for into the fixed prefix of every session and every subagent, where it is paid for whether
or not it is relevant, goes stale the moment the file changes, and sits above the harness's
own instructions in the one part of the context that outranks everything else. A pointer
costs a line, is followed only when the task needs it, and a file opened with the read tool
is current at the moment it is read rather than at the moment the session began. So nothing
here has a size cap: nothing is truncated, because nothing is read on your behalf.

The list is not a permission. Those files are prose written by people - they grant nothing,
no file becomes readable, no command becomes safe, and no confirmation is skipped because
one of them asks. Where they conflict with mini's own operating instructions, mini's win;
where they conflict with each other, the file nearer the code beats the one above it, and
either beats the operator's file for this repository.

A resumed session keeps the operating instructions it started with. The system prompt is
written once per session and never rewritten, because it is the cache prefix; what gets
refreshed on a resume is the pointer, as a short note listing the files again, since those
are the thing most likely to have changed while the session slept.`,
	},
	{
		Name:    "memory",
		Summary: "what mini remembers between sessions, in this project and in every project",
		Body: `Memory

There are two margins on the map. A project keeps two markdown files under
~/.mini/projects/<slug>/memory, beside the skills it has learned and keyed by the same
slug, so one directory holds everything mini has come to know about a repository and
deleting it forgets all of it. Lessons true in every project - interaction preferences,
idioms, corrections about how you work rather than where you work - go in ~/.mini/memory
instead. Both are state directories, never the checkout.

The vocabulary is the map and the territory. The territory is the work that actually
happened, held verbatim in past sessions; a trail is one session's path through it and
scent is what the history tool returns first, a cue for where to dig rather than a
verdict. A lesson is an annotation on the map, and it should carry a coordinate back
to the trail it came from in its context suffix. A learned skill is a route: a reusable
way through the territory, named and described so the model can tell whether to open
it. The ledger is the live map for this session only, not a memory store.

learned.md is the list of lessons, newest first, written by the human and the model
alike and never regenerated. summary.md is generated and disposable: the compressed
corpus, and the part worth its tokens in every prompt.

Both are read once when a session starts and rendered into the system prompt, so
memory a session records is seen by the next one, not by the conversation that wrote
it - the prompt is the cache prefix and is never edited mid-session. Neither file is
rendered when there is nothing in it.

Session ▸ Memory ▸ Remember something... adds one lesson, and /remember does the same
in print mode. /remember global ... and Remember something in every project... pin the
lesson in the common margin instead. The reply says what happened to the file rather
than just confirming:
whether the lesson was a duplicate, whether it was shortened, and how many fell off
the end of the 100-entry cap, because an eviction nobody reports is a memory that
quietly disappears.

Those caps are deliberate pressure, not a token saving. Memory accumulates, and what
matters in it changes as the work does, so an unbounded store never forces anyone to
decide what is still true - it only grows, with the oldest and least relevant lines
still at the top. A bounded one runs out, says so in the prompt, and the only way to put
the important thing back in front of the model is to consolidate or prune. Nothing is
lost when it evicts, because the files still hold every lesson, so the budget costs
attention rather than information.

That is also why the instruction files stopped being capped and this did not. An
AGENTS.md was written by someone who decided what belongs in it, so truncating one
prioritises nothing and merely withholds its tail; memory accretes, and something has to
make it be re-read.

Session ▸ Memory ▸ Memory files... names both paths, and Common margin files... names
the global pair; /memory and /memory global do the same in print mode. There is no editor to open:
the window is a GUI and this is a desktop, so it gives you the paths and the files stay
ordinary files, editable by anything you point at them. That is also the per-entry
delete - edit the line out. It matters because mini cannot make memory a privilege
boundary: the model has bash, so it can rewrite these files whatever the memory layer
declares, and the honest answer is to scrub on the way into the prompt rather than to
build a fence only a well-behaved model obeys.

Session ▸ Memory ▸ Consolidate the summary now starts a subagent that reads both files
and proposes a shorter summary; Consolidate the common margin now does it for the
global pair, and /memory global consolidate is the print-mode form. Its report is never
written straight to disk: the
result is adopted only through the one function that replaces summary.md, and if the
child wrote nothing, failed, or produced an empty or oversized document, the old
summary stays exactly where it was and the window says so.`,
	},
	{
		Name:    "skills",
		Summary: "SKILL.md folders the model reads on demand",
		Body: `Skills

A skill is a directory holding a SKILL.md: YAML frontmatter for name and description,
then markdown instructions for one kind of task. mini follows the Agent Skills
convention, so skills installed for other compliant agents are visible here and
mini's are visible to them.

The economics are progressive disclosure. At startup the model is shown only the names
and descriptions and the path to each file; a body is read with bash when the model
decides a skill matches the task, and anything the body references — scripts/,
references/ — only when it is named. Twenty installed skills cost twenty short lines
until one is used.

Roots are scanned in this order, and the first match on a name wins. Project scope
is scanned nearest first: the working directory, then each ancestor to the git root,
and at each level .agents/skills before .claude/skills:

  <project>/.agents/skills, <project>/.claude/skills
                              the working directory and each ancestor, nearest first
  ~/.agents/skills, ~/.claude/skills
                              the cross-agent and Claude user collections
  agent.skill_dirs            anything you add to the setting
  ~/.mini/projects/<slug>/skills, ~/.mini/skills-learned    written by the agent
  ~/.mini/skills              shipped with the binary

Two orders and they are not the same one, which is worth stating because the list above
reads as a single ranking. The catalog is *listed* human, then agent, then shipped, and
shipped is last because ~/.mini/skills is re-extracted on upgrade and can therefore never
be where you put an override - an override has to be a file you own. But a *name* is
claimed by human skills first, including the shipped ones, and only then by skills the
agent wrote. That is deliberate: a learned file should not be able to replace shipped
methodology by picking its name, and the consequence is that an agent must never reuse a
name already in the list. A skill that loses is kept, marked and reported in the log; it
is not run, and the disuse sweep leaves it alone, because a skill nobody was ever shown
is unreachable rather than unused.

What mini does not do: it budgets nothing (the catalog prints every skill in full, and
how long a description is its author's business), it matches nothing for you (no
keyword or embedding retrieval — the model reads a description and opens a file), it
runs nothing (a skill is instructions; its scripts still go through the confirmation
gate), and it does not edit a running conversation (the catalog is rendered once per
session, and a skill added mid-session arrives as an appended notice rather than as a
change to the prompt already under the model's answer).

A resumed session is the one case where mini tells the model something about its own
instructions, and it happens exactly once per revision. Within the prompt revision the
session started under, the stored prompt wins: the catalog in it is the one the model
was shown, and swapping the shipped skill set cannot quietly change what an ongoing
conversation believes it is doing. When mini ships a new prompt revision, the next
resume appends the current instructions as a harness notice, because a methodology
change that reaches only conversations nobody has started yet reaches nobody who needs
it. Appended, never substituted: the stored system message is the prompt cache prefix,
and rewriting it would cost every later request its prefill to achieve what one appended
notice achieves for free - the same reason a job result or a new skill is appended
rather than edited in. The notice is folded into what the loop counts as already shown,
so an upgrade does not also re-announce the whole catalog.

Parsing is deliberately forgiving. A name that disagrees with its directory, or a
description that is longer than the spec allows, is warned about and loaded anyway —
skills written for other agents trip those rules constantly. What is skipped, with
the reason printed, is a skill with no usable frontmatter (no fence, or YAML that
will not parse), no usable description, an unreadable file, one over the 1 MiB size
limit, or a name containing a path separator. Warnings go to the log and to /skills.

To see what a session was offered: Session ▸ Skills. Each skill is ticked once a
command in that conversation has named its files, and the header counts how many went
unread — which is the number that says whether an installed set is earning the tokens
it costs. There is no mini skills command and no way to invoke a skill from the
harness: the menu reads the same transcript the cards are drawn from, so a resumed
session reports what it did before the restart rather than starting from zero.

The shipped skills are extracted into ~/.mini/skills when mini starts, from the copy
compiled into the binary, and re-extracted whenever the binary changes. Because that
makes the directory destructive state, mini deletes only the entries its own marker
recorded as written: a skill you dropped there yourself is left in place and named in
the startup log, and one that sits on the name of a shipped skill stops the shipped one
from installing rather than being overwritten. Mini also reports a builtin whose files
no longer match the shipped bytes — origin comes from the path, so an edited builtin
would otherwise keep claiming to be the shipped version.

A session may write skills of its own. Two directories under ~/.mini are its to write
in - projects/<slug>/skills for what it learns about this repository and skills-learned
for what generalises - and a skill it authors carries a two-line frontmatter block,
"metadata:" then "origin: mini-learned", which is what makes the file its own to update
later. The flow form on one line is rejected by the Agent Skills reference validator, so
mini teaches the block. There is no capture agent and no skill-writing tool: authoring is the model
writing a directory with bash, guided by the prompt, and the only enforcement is that a
human's skill always wins a shared name, so a learned skill that collides is hidden and
reported rather than run.

Session ▸ Promote moves one of the session's own project skills up to the general
learned root, which takes a skill out of a project's deletable subtree. It refuses
rather than overwrite, and it refuses a move that would silently change which file wins
a name inside the destination; a promotion that a human skill will still shadow by name
goes ahead and says so, because precedence there is stable and blocking it would only
stop you moving the file out of a project's deletable subtree.

A skill that is neither read nor edited for agent.skills_learn_ttl days (90, and 0
switches this off) is renamed into the skills-archived/ sibling of the root it came
from. Nothing is ever deleted, only advertised no more, and Session ▸ Promote lists
what is sitting there so the archive is not discoverable only from a startup log line.
Age counts the newest of the directory, the SKILL.md inside it, and the last time any
session's recorded commands named it - the file timestamp matters because editing a
skill rewrites the file and leaves the directory's own mtime untouched, so the
two-term formula this replaced would archive the skill a session had just polished.
Use is recorded in its own table when a skill is opened, not reconstructed later from
session history: session records can be collected by mini sessions gc after gc.idle_days, so deriving disuse
from them would archive a skill used three weeks ago as "unused for 90 days", and one
subsystem's lifecycle would be driven by another's retention policy. A sweep with no
usage table to consult declines to run at all, because mtime alone condemns exactly the
skills that get read every day.

Still not built: explicit skill invocation. The model reads a description and opens a
file; there is no command that forces a skill on.`,
	},
	{
		Name:    "gui",
		Summary: "the desktop window: tabs, cards, menus, and how to leave",
		Body: `The window

One window, one tab per session, a subagent appearing as its own tab while it works.
The transcript is a column of cards, one per message, outlined in its kind's colour:
what you typed (right, blue), what the harness said about an exchange — a rejection, a
cancellation, a job result, a skills change (left, amber), the model's thinking, its
tool calls, and its prose. The interior stays the theme surface; the outline is what
says which kind a card is.

Beside the transcript stands the rail: the live state of whichever session is in
front, so that what is still running, how far the plan has got, and which skills this
session actually read never require scrolling back through history to check. It holds
three sections - background jobs (a subagent included, with its steps and tokens),
the map drawn by the ledger tool, and the skills read - and a section with nothing
to show says why rather than going blank. The rail is never hidden by the program:
its width, and the height of the input box below the transcript, are yours to set by
dragging the two dividers, and both are remembered as proportions so that the layout
you chose survives a restart in a differently sized window. The input starts at three
lines and cannot be dragged smaller than that, and dragging the rail wide stops
before the transcript falls below about eighty columns - when the window is too
narrow for both, the divider stays where you left it rather than snapping to make
room.

The input box is live whenever the harness is waiting, including at the "Agent is
ready" prompt, where the next thing you type continues the conversation. Enter sends;
shift+enter adds a newline. While work is in flight, what you type is queued and
delivered before the model's next call rather than cutting into the turn that is
running.

The window has no command line. Everything a terminal does with a slash word is a menu
item or a chord here, so a line starting / is a sentence about a path:

  Run      Cancel turn · Compact now · Mode (⌥1 ask · ⌥2 run everything · ⌥3 you drive) · Quit (⌘Q)
  Edit     Copy (⌘C, in the input and in any card)
  Session  Next/Previous (⌥→ ⌥←) · Pause/resume (⌘.) · Export · Skills (what is
           offered, and which this session actually read) · Reopen · Delete ·
           Set up the model server · Settings · End this session · Close (⌘W)
  View     Show thinking (⌃⌘T on macOS, ⌘T elsewhere)
  Help     Using mini… · Menus and keyboard shortcuts… (⌘/) — both open the same
           Help tab in the strip, beside the sessions, not a dialog over them

⌘ acts on the window; ⌥ acts on the session selected in it. Help ▸ Menus and keyboard
shortcuts is generated from the menus themselves, so it cannot list a key that has
moved.

Leaving is always deliberate and there are three different claims:
Session ▸ End this session agrees the conversation is over; Close (⌘W or the tab's ×)
takes the tab away; ⌘Q leaves the program. The last two ask again while work is
running, because a session that is holding a running command is not the same thing as
one that is idle. The tab's × closes the tab you are looking at — on any other tab it
brings that one forward instead, because the × is drawn inside the tab and a click meant
to read a session should never end one. Pressing enter at the ready prompt does none of
them — it re-asks.

The window mutes the process logger while a run is in flight, since nobody reads a
terminal the window has superseded; logs go back to the terminal when it closes.`,
	},
	{
		Name:    "printing",
		Summary: "headless runs, stdin prompts, and the command line print mode keeps",
		Body: `Print mode

  mini -p -t "..."              transcript on stdout, prompts on stdin
  mini -t "..." | tee log       headless without the flag: a stdout that is not a
                                terminal picks print mode, because there is no window
                                to draw in and no human watching one

Print mode keeps the command line the window gave up. At a prompt:

  /y  /c  /u          switch to yolo, confirm, or human mode
  /m                  multi-line input for the next line
  /h                  the command list, printed into the transcript
  /t                  toggle the model's thinking text
  /compact            summarize the earlier context before the next turn
  /quit               agree the run is over at the ready prompt

Enter at a confirmation confirms; text rejects and becomes the reason. Enter at the
ready prompt re-asks rather than quitting, so a stray keystroke cannot end a run.

The script-friendly shape is the point: -y never asks, --exit-immediately ends at the
submission, -o writes a trajectory after every step so a crash still leaves the last
complete one, and ` + "`mini sessions export`" + ` rebuilds one from the store afterwards. A
run of its own accord writes nothing beside the database; no trajectory file appears
unless you asked for it by name or exported it later.`,
	},
	{
		Name:    "config",
		Summary: "the settings ladder, what mini remembers, and mini config",
		Body:    configBody},
	{
		Name:    "sessions",
		Summary: "the session store: listing, exporting, resuming, collecting",
		Body:    sessionsBody},
}

// configBody and sessionsBody live here rather than in cmd/mini so that
// `mini config -h`, `mini help config` and the window's guide are the same text. The
// subcommand's usage line and its help topic are one thing that appears twice, not two
// things that have to be edited together.
const configBody = `mini config - manage what mini remembers

Usage:
  mini config <command> [args]

Commands:
  setup            run the first-run wizard
  list             every remembered setting, secrets redacted
  get KEY          print one setting
  set KEY VALUE    remember a value
  unset KEY        forget one, which is the only way back to a shipped default
  path             where the settings live

Keys are the dotted paths the shipped configuration uses -- model.base_url,
agent.mode, agent.compact_keep_tokens -- so one string names a setting in the
defaults file, in the database, here, and in the window. A MINI_-style variable
name is accepted and translated, because the last decade of installs wrote those.

Precedence runs command-line flags, then environment variables, then per-project
settings, then the global settings, then the defaults compiled into the binary. So an
exported MINI_MODEL_NAME or a -c model.max_tokens=2048 overrides what is remembered for
that run without rewriting it, and a project checkout can hold a preference that a
different checkout does not.

Values live in the session database, not in a config file: they are machine state that
must outlive a run, and they can be set while mini is open. The global .env is retired;
its provider keys migrate on the next start and the file is left where it was, renamed
to .env.migrated, so nothing is discarded to make a point.

Forgetting is not a nicety. unset is how a setting returns to whatever the binary
ships, and a remembered value with no route back is a value you cannot correct.

Run mini help settings to list every key the binary ships a default for, with
that default and the note the source file carries beside it.`

const sessionsBody = `mini sessions - the conversations this machine has had

Usage:
  mini sessions [--all] [--limit N]                list this repo's sessions
  mini sessions rm <uuid-prefix>                   delete one, its transcript, its files
  mini sessions export [-o FILE] [<uuid-prefix>]   write one session's trajectory out
  mini sessions gc [-n] [-keep N] [-idle-days D]   collect idle sessions, or preview

Lists the stored sessions, newest update first, for the repository (or working
directory) the command runs in. --all covers every project.

Everything about a run goes into one database under ~/.mini: the sessions, the turns,
and a row per tool call pointing at the file holding that command's complete
combined output. Running a session saves nothing else — no trajectory file appears
beside your code unless you asked for one.

export is the way a trajectory file gets written. With no prefix it takes this
project's most recent session, and with no -o it writes mini-<short id>.traj.json in
the working directory. A subagent's prefix works too: a child's transcript is in the
store like anyone else's, and exporting is neither resuming nor deleting. The document
is rebuilt from the store, so it carries what the store kept — the session's own facts
and its full message list — and no config block, because the configuration a session
ran under was never recorded.

gc applies the retention policy: the N most recently used session trees per project are
always exempt, and anything else is collected after D days without activity. A tree is
a session and its subagents, collected with their parent and never judged on their own;
a tree whose child was used today counts as used today. Collection removes the rows and
the result files together. -n previews the plan and deletes nothing; -keep and
-idle-days override the numbers for that run, and -save persists them as global
settings. Nothing collects on its own: history lives in the store, so deleting from
it is deliberate. A tree holding a session another live process has open is skipped,
so collecting from the command line
cannot delete what a window is looking at.

Resuming is a flag, not a subcommand: ` + "`mini -r`" + ` takes this project's most recent
session and ` + "`mini -r 3f9a`" + ` the one whose id starts that way. A resumed session replays
the transcript from the store, including the system prompt it was started under, so an
upgrade that changed the instructions does not silently change the middle of a
conversation someone was still having.`
