// Package host assembles and owns the sessions of one mini process.
//
// It exists because `mini` used to have exactly one of everything per process -
// one session, one interpreter, one job registry, one loop - and that was never
// a rule anywhere. It was a property of buildRun in cmd/mini, which assembled
// all six objects in one function and returned one value, and of run, which
// drove exactly one front end from it. The design and the survey behind it are
// docs/parallel-sessions.md; the short version is that the loop, the
// interpreter, the registry and the store were already safe to use concurrently,
// so this package is not a thread-safety layer. It is the removal of six
// one-per-process assumptions, plus the place where a session can be built
// without flags, a terminal, or a human.
//
// Two things deliberately are NOT here. It does not parse flags or resolve
// config specs: `Spec.Config` is a merged map, because a subagent has no argv
// and it does need "the parent's config except the model name and the step
// limit" - that is zero's discipline of resolving before the seam
// (swarm/member.go:23), and it is what keeps this package from importing
// cmd/mini, which would be the dependency pointing the wrong way. And it does
// not own a front end: `Session.Run` is synchronous because both existing front
// ends call `Loop.Run` inline and stream into it through `agent.Hooks`, and
// `Go`/`Wait` exist for callers that need a job-shaped lifecycle instead.
//
// Panics are not caught anywhere in this package. That is a ruling, not an
// omission (docs/parallel-sessions.md §9.9): while mini is in private active
// development a panic is a bug caught red-handed, and a recover that turns one
// into a tidy `failed` row would make the registry - which is this design's
// source of truth - tell the parent "the subagent did not work out" when the
// truth is that mini broke.
package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"uuid"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/instructions"
	"github.com/VictorLowther/mini/job"
	"github.com/VictorLowther/mini/memory"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
	"github.com/VictorLowther/mini/skills"
)

// Process owns the genuinely process-wide half of a mini run: the shared store,
// the live sessions, the context that bounds every job in the process, and the
// global environment - which is exactly the kind of thing that looks
// per-session-shaped right up until a second session exists to disagree with it.
//
// A Process is safe for concurrent use. Open may be called from any goroutine,
// any number of times.
type Process struct {
	// Store is the transcript source of truth shared by every session in this
	// process. The Process does not own it: the caller opened it, and the caller
	// closes it, after Close has reaped the sessions - the order matters because
	// a reap records terminal states that have to land in the database.
	Store *session.Store

	// ChildModel, when set, supplies the chat client for a spawned session
	// instead of the one its config describes. Tests use it to run a real
	// parent/child pair with no server; an embedding host could use it to give
	// subagents a cheaper model than the conversation that spawned them, which
	// is the legitimate production case and the reason it is a field on the
	// process rather than an argument to Spawn.
	ChildModel func(kind string) model.Model

	// Logger receives the process-level records. Each session gets a copy with
	// its own id attached, so a crash or a stalled run names the session it
	// belongs to rather than joining an undifferentiated stream
	// (docs/parallel-sessions.md §7 step 2).
	Logger *slog.Logger
	// GC is the result of the collection pass New ran on the way up. Zero means
	// the pass failed or found nothing to say.
	GC GCReport

	// OnChild is a spawned session's chance to get a front end *before it runs*,
	// and the seam step 7.4 of docs/parallel-sessions.md exists for: the GUI opens
	// a tab for the child and installs the hooks that gate it. It fires on the
	// spawning goroutine with the child created and nothing of its own started yet,
	// so what it binds cannot be raced by the child's loop.
	//
	// An error fails the spawn: the child is closed and the model is given the
	// reason, because a child that cannot be answered must not run - decision 13's
	// "no asker means refuse", applied to a front end that could not be built
	// rather than absent by configuration. Where OnChild is nil the child keeps its
	// parent's route (bubblingHooks), which is the whole of print mode's behaviour
	// and was, until tabs, the whole of the GUI's.
	OnChild func(*Session) error

	// ProcessCtx is the ancestor of every job every session starts. nil means
	// context.Background(). Cancelling it is how the whole process winds down;
	// per-session cancellation is Session.Quit.
	ProcessCtx context.Context

	mu       sync.Mutex
	sessions map[uuid.UUID]*Session
	// spawnMu covers the whole name reservation: the check in nameAvailable
	// and the job registration that makes the name visible must be one step.
	// A turn fans its agent calls out to workers, so two of them can arrive
	// together with the same name.
	spawnMu sync.Mutex
	order   []uuid.UUID
	closed  bool

	// agentJobs maps "parent session id / job id" to the child it runs. The
	// store cannot answer it - a job row knows its own session, and the child's
	// rows live under the CHILD's session id - so the edge is held in memory,
	// which is also why it cannot survive a restart, and why the sweep orphans
	// rather than signals (§5.11).
	agentJobs map[string]*Session
}

// New returns a Process over an already-opened store, and collects what no
// session can reach any more.
//
// The sweeps run here rather than being left to the caller because the failure
// they repair is silent and cumulative: a child session whose parent was deleted
// by an older build, or a result directory whose row was deleted a moment before
// its files, is invisible until the disk is full. Making it a method a caller can
// forget is how that becomes a support question, and it is the same reasoning
// that put the request gate in the model client rather than in each session
// (§5.7) - the unskippable place is the one that works.
//
// A failed sweep is logged and does not stop the process: refusing to run because
// garbage could not be collected would trade a leak for an outage.
func New(store *session.Store, ctx context.Context) *Process {
	if ctx == nil {
		ctx = context.Background()
	}
	p := &Process{
		Store: store, ProcessCtx: ctx,
		sessions:  map[uuid.UUID]*Session{},
		agentJobs: map[string]*Session{},
	}
	for _, w := range warnIf(store.SweepLineage()) {
		p.logger().Warn("session sweep", "warning", w)
	}
	if n, err := store.SweepStrayResults(); err != nil {
		p.logger().Warn("result-directory sweep failed", "err", err)
	} else if n > 0 {
		p.logger().Info("removed result directories no session names", "count", n)
	}
	// Shipped skills are extracted into the state directory before any session can
	// build a catalog, because discovery reads the files. Once per process, not per
	// session: the GUI creates sessions repeatedly and would otherwise pay for a
	// directory walk on every new conversation, and could race itself.
	//
	// Failures are warnings for the same reason the sweeps above are: a preference
	// layer must never be able to refuse a start.
	if warns, err := skills.InstallBuiltins(skills.BuiltinRoot(config.StateDir())); err != nil {
		p.logger().Warn("builtin skill install failed", "err", err)
	} else {
		for _, w := range warns {
			p.logger().Warn("builtin skills: " + w)
		}
	}
	// Session collection runs at the same moment as the other two sweeps, and for
	// the same reason: process start is when the previous run's state is known to
	// be stale, and a tool you invoke by opening it has no daemon to hold a
	// timer. The policy - keep the N most recent trees per project, sweep the
	// rest past D days idle, subagents going with their parent - and its two
	// knobs live in the store's settings table, so they can be changed without a
	// rebuild and are read fresh here.
	//
	// ProcessAlive is handed in rather than consulted inside the store: a tree
	// with a row opened by a live pid is protected, which is what keeps
	// collection from deleting the session another window is still looking at.
	// This process's own pid passes that check too, so the session that is
	// starting up right now is never a candidate.
	if report, err := p.CollectGarbage(); err != nil {
		p.logger().Warn("session collection failed", "err", err)
	} else {
		p.GC = report
		if report.Swept > 0 {
			p.logger().Info("collected idle session trees",
				"trees", report.Swept, "sessions", report.Sessions,
				"bytes", report.Bytes, "idle_days", report.Config.IdleDays,
				"keep_per_project", report.Config.Keep)
		}
	}
	return p
}

// GCReport is what one collection pass did, kept on the Process so a front end
// can tell the human that history was reclaimed rather than doing it silently.
type GCReport struct {
	Config   session.GCConfig
	Swept    int
	Sessions int
	Bytes    int64
	// Kept and Busy are the exempt counts, reported so the numbers can be
	// checked against expectation instead of inferred from what vanished.
	Kept  int
	Busy  int
	Fresh int
}

// CollectGarbage runs one pass of the session policy against this process's
// store and returns what it removed. It is exported for `mini sessions gc` and
// for a front end that wants to offer collection without restarting; New calls
// it on the way up.
func (p *Process) CollectGarbage() (GCReport, error) {
	cfg, err := p.Store.GCConfigFor()
	if err != nil {
		return GCReport{Config: cfg}, err
	}
	plan, err := p.Store.RunGC(cfg, ProcessAlive)
	if err != nil {
		return GCReport{Config: cfg}, err
	}
	return GCReport{
		Config:   cfg,
		Swept:    len(plan.Sweep),
		Sessions: plan.Sessions(),
		Bytes:    plan.Bytes(),
		Kept:     len(plan.Kept),
		Busy:     len(plan.Busy),
		Fresh:    plan.Fresh,
	}, nil
}

// warnIf folds a (warnings, error) sweep into the one shape both callers want.
func warnIf(warnings []string, err error) []string {
	if err != nil {
		return append(warnings, err.Error())
	}
	return warnings
}

func (p *Process) logger() *slog.Logger {
	if p.Logger != nil {
		return p.Logger
	}
	return slog.Default()
}

// Spec is one session's fully-resolved instructions. Like zero's MemberSpec,
// everything in it is decided before it crosses the seam, so no part of the
// assembly can guess differently about what an absent value meant.
type Spec struct {
	// Config is the merged configuration - the same map a front end resolved
	// from files, embedded names and key=value overrides. Required. Its `agent`,
	// `model` and `environment` sections are read from here.
	Config map[string]any

	// Workdir is the session's working directory. Empty means whatever the
	// `environment.cwd` config says, and then the process's own directory.
	Workdir string
	// Project is the identity `mini sessions` and `mini -r` group by. It is
	// computed by the caller (cmd/mini resolves the git toplevel) rather than
	// here, because it is a product rule about checkouts and symlinks, not a
	// property of running a conversation. A subagent inherits its parent's.
	Project string

	// Goal is the destination the human stated for this session's map, from
	// --goal. It rides the Spec rather than being assigned to a finished Loop
	// because a process opens several loops - the named session, each tab the
	// window adds, each restored transcript - and only the Spec reaches all of
	// them. Empty means nobody has named a destination yet - the map stays open
	// for the model to name one on the call that creates its route, which is the
	// whole point of not seeding it (docs/polya-rewrite.md §2.5).
	Goal string

	// Kind is session.KindTop (the default) or session.KindSubagent.
	Kind string
	// ParentID is the session that opened this one. Required for a subagent:
	// session.Create refuses a child whose parent is unknown, and refuses a
	// grandchild outright, which is the store's own backstop for the two-level
	// tree (docs/parallel-sessions.md §5.6).
	ParentID string
	// Name is the short human-facing label a parent gives a subagent. It lands
	// in the session's title, which is already written first-write-wins, so the
	// backfill from the task text cannot overwrite a name that was chosen on
	// purpose (§5.5).
	Name string

	// Resume continues an existing session instead of creating one. The caller
	// resolved it - including the rule that a human may only resume a top-level
	// session, which store.Find enforces (§5.4).
	Resume *session.Session

	// Hooks is the user-in-the-loop seam. nil means no prompts, which is what a
	// batch run wants and what a subagent gets until its confirmations are
	// bubbled to its parent's front end (§5.5).
	Hooks agent.Hooks

	// OutputPath is the trajectory file. Empty means a per-session path under
	// the state directory, which is the default for exactly one reason: one
	// fixed name for the whole process lets a second session overwrite the
	// first one's record and then the filename misdescribes what it holds.
	// A child that wants the parent's path has to ask for it deliberately.
	OutputPath string

	// Logger overrides the session's logger wholesale. Normally unset; the
	// process logger plus a session= attribute is the right answer.
	Logger *slog.Logger

	// Model supplies the chat client, bypassing the `model:` section and the
	// startup window lookup entirely. Tests use it to drive a real session
	// against a scripted model; a future non-HTTP backend would too. Leaving it
	// nil is the normal case.
	Model model.Model
}

// Open assembles one session: config, model client, interpreter, durable
// transcript row, job registry, and the loop that ties them together. It starts
// nothing - call Run or Go for that - and it does not touch process-global state
// beyond the store it was handed.
func (p *Process) Open(spec Spec) (*Session, error) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("host: process is closed")
	}
	p.mu.Unlock()

	if spec.Config == nil {
		return nil, errors.New("host: Spec.Config is required")
	}
	agentCfg := agentConfigOf(spec.Config)
	// One funnel assembles every session - GUI, headless, subagent - so the mode
	// is validated here rather than in each front end that forgot to (A-2).
	if err := agent.ValidateMode(agentCfg.Mode.Get()); err != nil {
		return nil, fmt.Errorf("host: %w", err)
	}
	modelCfg := config.Sub(spec.Config, "model")
	envCfg := config.Sub(spec.Config, "environment")

	if agentCfg.SystemTemplate == "" {
		return nil, errors.New("the agent config needs agent.system_template")
	}

	// A subagent takes as long as it takes. No step budget, no dollar budget, no
	// wall clock - cleared here, at the one place that decides what a child is,
	// so no caller has to remember and no config can leak one in.
	//
	// The trigger was a revival: a child's spend belongs to its session and is
	// not reset by another run of it, so a helper re-driven for a second pass
	// could be stopped partway through by the first pass's cost. The alternative
	// fixes were to hand revivals a fresh ledger - which is no ledger at all,
	// since anything could then be finished in n+1 passes for the price of n - or
	// to raise the parent's number on the child's behalf, which is the human's
	// decision to make and not the harness's. Removing the budget from the case
	// that cannot use it is the smaller machine.
	//
	// What bounds a child instead is the machinery that already exists and is
	// honest about it: the parent can `job_kill` it, `Quit` ends it, closing the
	// process ends it and its whole subtree (§9.2), and the in-flight-request
	// bound is the one cost that actually matters on a single GPU (§5.7). A
	// runaway is visible in `jobs` with a name, an elapsed time and an output
	// path - which is a thing a human can act on, where a silent budget cut is a
	// thing that merely stops.
	//
	// Nothing to clear for a child: the budgets this used to zero out are gone for
	// every session, so a subagent inherits the same unboundedness simply by
	// there being no limit left to inherit (§5.14).

	// The model is resolved BEFORE the conversation exists, and the order is the
	// point. Assembling a session used to create the row first and only then ask
	// whether a model was even nameable - so every refusal from `modelClientOf`
	// ("no model set. Pass -m NAME or run `mini config setup`.") left behind a
	// top-level row that no process owns, no run will ever write, and the desktop's
	// collection pane lists as a session the human never started. An assembly that
	// cannot begin has no business having begun.
	//
	// Nothing here depends on the row: the tool set comes from the kind, the client
	// from the config, and the context-window lookup is cached per (base URL, model)
	// - so the only thing the reorder risks is one wasted lookup when row creation
	// itself fails, which is the rarer error and a cached request at worst.
	tools := model.TopLevelTools()
	if spec.Kind == session.KindSubagent {
		tools = model.SubagentTools()
	}

	m := spec.Model
	if m == nil && spec.Kind == session.KindSubagent && p.ChildModel != nil {
		m = p.ChildModel(spec.Kind)
	}
	if m == nil {
		sushi, err := modelClientOf(modelCfg)
		if err != nil {
			return nil, err
		}
		sushi.Tools = tools
		m = sushi
		// The window is the server's to know, and the lookup is cached per
		// (base URL, model) - so a subagent costs no extra request and cannot get
		// a different answer from the session that made it. A caller that brought
		// its own client has no model list to read, so the configured window
		// stands.
		agentCfg.ContextWindow, _ = sushi.DiscoverContextWindow(p.processCtx(), agentCfg.ContextWindow)
		// The image answer rides the same cached model list, so a subagent
		// costs no second request. Callers that brought their own client keep
		// whatever capability that client declares.
		sushi.DiscoverImageInput(p.processCtx())
	}

	sess, err := p.row(spec, modelCfg)
	if err != nil {
		return nil, err
	}
	log := spec.Logger
	if log == nil {
		log = p.logger().With("session", sess.ID.String())
	}

	e := NewEnvironment(envCfg)
	if spec.Workdir != "" {
		e.CWD = spec.Workdir
	}
	if e.CWD == "" {
		e.CWD = sess.Workdir
	}
	e.Logger = log

	// One tool set per session kind, and it reaches all three renderings from
	// here: the request array (client.Tools), the parser's acceptance (same
	// client), and the prompt listing (loop.Tools). Setting one without the other
	// is the drift §5.6 exists to prevent, so both are assigned from one value.
	agentCfg.OutputPath = p.explicitOutputPath(spec, agentCfg.OutputPath)

	l := &agent.Loop{
		Cfg: agentCfg, Model: m, Env: e, Logger: log, Recorder: sess, Hooks: spec.Hooks,
		Tools: tools,
		// The human's own words about the destination, if they gave any: the map
		// takes these at load, and they outrank whatever the model names later,
		// because a goal typed on purpose is not a guess at one.
		Goal: spec.Goal,
		// The same row handle the Recorder uses, handed to the loop under its
		// own name because the `ledger` tool needs the *session*, not a
		// call-recording seam: the map is one document on one row, and widening
		// Recorder to carry it would make a transcript interface do storage.
		Sess: sess,
		// One number for the foreground wait, from the same setting that governs
		// the environment's own deadline.
		CommandBudget: e.Timeout,
	}

	// Skills. The catalog is scanned once, here, because this is the one place
	// that knows both the working directory and the project; the loop gets a
	// value and stays ignorant of where skills live, exactly as it stays ignorant
	// of the store and the terminal. Nothing about the feature can stop a session:
	// an unreadable root contributes nothing, and what went wrong goes to the log
	// rather than into a refusal, because a preference layer must never be able to
	// refuse a start (docs/config-inventory.md §11.5). The warnings are the whole
	// diagnostic surface for now — a skill that failed to load and said nothing is
	// indistinguishable from one the agent chose not to use.
	// The section is hoisted into a variable rather than inlined: cmd/mini's
	// defaults test finds the settings the file ships by matching a literal key
	// passed to a typed accessor, and a nested Sub() call inside the argument is
	// invisible to it — so an unread-looking key would be a false report that a
	// shipped default has no code behind it.
	agentSection := config.Sub(spec.Config, "agent")
	home, _ := os.UserHomeDir()
	learned := skills.Learned{StateDir: config.StateDir(), Project: sess.Project}
	l.LearnedRoots = learned
	set := skills.Discover(skills.Roots(
		e.CWD, sess.Project, config.StateDir(), home,
		config.StringSlice(agentSection, "skill_dirs")))

	// Age out what this session has stopped using before it advertises anything,
	// so a directory the sweep has just moved is never in the catalog the model
	// is shown (§7.10 Rule 3). The ledger walk is the expensive half, so
	// SweepAged declines to take it unless something is already past the TTL by
	// its own timestamps: an ordinary start pays a few stats. A refusal or a
	// failure is a warning and never stops the session - a preference layer must
	// not be able to prevent a conversation (§7.3.3) - and the set is rescanned
	// either way, because whatever the sweep decided before failing is already
	// on disk.
	p.forgetMissingSkillUse()
	res, err := set.SweepAged(skills.Aging{
		Learned: learned,
		TTL: time.Duration(config.Int(agentSection, "skills_learn_ttl",
			int(skills.DefaultLearnTTL/(24*time.Hour)))) * 24 * time.Hour,
		LastUsed: p.skillUsage(),
	})
	if err != nil {
		log.Warn("skills: disuse sweep did not finish", "err", err)
		set = set.Rescan()
	} else if !res.Empty() {
		log.Info("skills: " + res.Notice())
		set = set.Rescan()
	}

	for _, w := range set.Warnings() {
		log.Warn("skills: " + w)
	}
	l.Skills = set

	// Instruction files (§7.5), looked for once here like the catalog: this is the
	// one place that knows both the working directory and the project. What is
	// recorded is the list of paths, never their contents, so the staleness is only
	// about which files exist - a file edited mid-session is read fresh the moment
	// the model opens it, and a resume re-points.
	found := instructions.Discover(e.CWD, sess.Project, home)
	for _, w := range found.Warnings() {
		log.Warn("instructions: " + w)
	}
	l.Instructions = found

	// Remembered context (§7.8), project-keyed and project-external so a project's
	// learned skills and its memory are one deletable subtree. Loaded once, like the
	// catalog and the instruction files: its contents come back inside the system
	// prompt, so the protection is at the render boundary and the cadence is a
	// documented staleness rather than a bug.
	mem := memory.Load(memory.Root(config.StateDir(), sess.Project))
	for _, w := range mem.Warnings() {
		log.Warn("memory: " + w)
	}
	l.Memory = mem

	// The read path policy, compiled once per session. It is built after the
	// skill scan because the roots a session may read for free are exactly the
	// ones it did not choose per-call: the workspace, the skill directories the
	// catalog just told the model about, and the result-file tree this harness
	// writes its own output into.
	//
	// That last one is zero's spill rule (docs/read-tool-survey.md §4.2) applied
	// here rather than a convenience: the jobs listing and the truncated
	// observation both hand the model a path under <state>/tcr and tell it to
	// read that path. A policy that then asked - or refused - turns the harness's
	// own instruction into a dead end, which is the failure where the model
	// invents a reason.
	//
	// A bad mode string is a startup error, not a silent fall-open: this is the
	// same rule `agent.mode` follows, because a typo in a permission setting that
	// quietly disables the permission is worse than a run that will not start.
	extra := []string{config.ToolCallResultsDir(), config.StateDir()}
	if l.Skills != nil {
		for _, r := range l.Skills.Roots() {
			extra = append(extra, r.Dir)
		}
	}
	paths, err := model.NewPathPolicy(e.CWD, agentCfg.ReadAllow, agentCfg.ReadDeny, extra, agentCfg.ReadOutside)
	if err != nil {
		return nil, err
	}
	l.Paths = paths

	// Job registry, one per session. It interprets backgrounded commands through
	// the same interpreter that answers the foreground bash tool, so a job is the
	// same shell with a longer leash rather than a second dialect the model
	// cannot see coming. Its parent context is the session's, not any turn's -
	// which is what makes "a job outlives a turn, never a session" a statement
	// with a referent (§5.11, §9.2).
	jctx, jcancel := context.WithCancel(p.processCtx())
	jobs := (&job.Manager{Session: sess, Local: e, Logger: log}).WithContext(jctx)
	l.Jobs = jobs

	// Every loop gets the seam; only a top-level session can use it, and Spawn
	// says so. Setting it unconditionally is what makes "the tool is advertised
	// but the call cannot land" impossible - the array, the instructions and the
	// capability are decided from the same kind (§5.6).
	s := &Session{
		born: time.Now(),
		ID:   sess.ID, Cfg: agentCfg, Model: m, Env: e, Loop: l, Sess: sess, Jobs: jobs,
		Configs: spec.Config,
		Kind:    sess.Kind, Name: sess.Title, Workdir: e.CWD, Project: sess.Project,
		proc: p, log: log, jobCancel: jcancel,
		finished: make(chan struct{}), wake: make(chan struct{}, 1),
	}
	if sess.ParentID != "" {
		if pid, err := uuid.Parse(sess.ParentID); err == nil {
			s.Parent = pid
		}
	}
	// A child's final turn reaches its parent through this seam whether the run
	// came from a job wrapper or from a front end that restored the child's tab.
	// The wrapper suppresses it for turns it owns; everything else needs it.
	if sess.ParentID != "" {
		l.OnRunEnd = s.reportToParent
	}

	// A job's result reaching the queue is the moment this session owes a step,
	// and the session may be standing in that step already with nobody watching:
	// parked in Hooks.OnSubmit at the ready prompt, or parked in waitQuiet with
	// its wrapper holding a child open. Both waits are inside Run, so every
	// boundary in Run is downstream of them and no drain can be reached. The
	// hook therefore has to reach the waiters directly - the loop's signal for a
	// prompt that is blocking on a human, and the wake channel for a wrapper that
	// is blocking on a registry. (docs/parallel-sessions.md 9.10: the alternative
	// to a push here is a poller.)
	jobs.OnFiring = func() {
		l.NotifyWork()
		s.notify()
	}

	// A resume loads the stored transcript and continues it; the stored system
	// prompt wins even if the config changed underneath it, because the database
	// is the source of truth for a resumed run. A fresh session gets nothing
	// pre-loaded and Run renders the templates as always.
	if spec.Resume != nil {
		msgs, err := sess.Transcript()
		if err != nil {
			return nil, fmt.Errorf("host: resume transcript: %w", err)
		}
		l.Cost, l.NCalls = sess.Cost, sess.NCalls
		l.Resume(msgs)
		s.ResumeMsgs, s.ResumeNote = msgs, fmt.Sprintf("resumed session %s (%d turns)", sess.ID, len(msgs))
	}

	// The sweep is only sound if the previous holder is gone - and "gone" used to
	// be an assumption rather than a check, which is A-6. A second process
	// resuming a session a GUI still holds swept that GUI's *running* jobs to
	// orphaned and queued a firing telling its model nobody owned work that was
	// still burning. The store's stance has always been that one session has one
	// driver; this is what makes the stance real without inventing the lease
	// subsystem the store deliberately does not have.
	holder, err := p.Store.Owner(sess.ID.String())
	if err != nil {
		return nil, fmt.Errorf("host: %w", err)
	}
	if resumeBlocked(holder, os.Getpid(), ProcessAlive) {
		return nil, fmt.Errorf("host: session %s is open in another mini process (pid %d); close it before resuming it here", sess.ID, holder)
	}
	if err := sess.Claim(holder); err != nil {
		return nil, err
	}
	// Nothing after the claim is safe to fail: a refusal used to leave the row
	// claimed, a fresh row unowned by any process, and a job context with a live
	// cancel. One defer owns every exit from here; only the final return hands
	// that ownership to the Session, whose Close releases it.
	claimed, success := true, false
	defer func() {
		if success {
			return
		}
		if jcancel != nil {
			jcancel()
		}
		if claimed {
			_ = sess.Release()
		}
		if spec.Resume == nil {
			_ = p.Store.Delete(sess.ID)
		}
	}()

	// The sweep runs before anything can start: a row still marked 'running' is a
	// claim about a process this mini does not own, so it becomes orphaned and
	// the human is told, which is the honest version of "still running".
	s.SweepWarn = jobs.Sweep()
	l.Spawner = s

	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil, errors.New("host: process is closed")
	}
	// The same refusal one level in. Without it a second Open of one id leaves a
	// duplicate in p.order while p.sessions keeps only the newest object, so
	// Process.Close closes that one twice and never reaps the first's jobs -
	// the in-process version of the cross-process bug above.
	if _, dup := p.sessions[s.ID]; dup {
		p.mu.Unlock()
		return nil, fmt.Errorf("host: session %s is already open in this process", s.ID)
	}
	p.sessions[s.ID] = s
	p.order = append(p.order, s.ID)
	p.mu.Unlock()

	claimed, success = false, true
	return s, nil
}

// row resolves or creates the session record for a spec.
func (p *Process) row(spec Spec, modelCfg map[string]any) (*session.Session, error) {
	if spec.Resume != nil {
		return spec.Resume, nil
	}
	kind := spec.Kind
	if kind == "" {
		kind = session.KindTop
	}
	// session.Create is what resolves root_id and enforces the two-level tree,
	// so the host passes the lineage through rather than computing it here: a
	// child inherits its parent's root, an unknown parent is an error, and a
	// grandchild is refused, whichever caller got here (§5.3, §5.6).
	return p.Store.Create(session.Row{
		ID:        uuid.NewV7(),
		Title:     spec.Name,
		Workdir:   spec.Workdir,
		Project:   spec.Project,
		ModelName: config.String(modelCfg, "model_name", ""),
		Kind:      kind,
		ParentID:  spec.ParentID,
	})
}

// explicitOutputPath is the only way a trajectory file gets written: a path the
// human asked for, through -o, agent.output_path, or a spec that names one.
// Nothing derives a path any more - writing a conversation out to a file is a
// request, not a side effect of running a session - and Loop.Save no-ops on an
// empty path, so the per-step rewrites of the whole transcript stop with it.
//
// A spawned child needs no special protection here, which is the change from the
// rule this replaces: Spawn derives the child's config with cloneConfig, which
// deletes agent.output_path (§9.8), and sets no Spec.OutputPath, so a child lands
// on "" and cannot write even the file it was once given a path of its own to
// dodge. Its transcript is in the store either way, and exporting it is a name and
// a command away.
func (p *Process) explicitOutputPath(spec Spec, configured string) string {
	if spec.Kind == session.KindSubagent {
		return ""
	}
	if spec.OutputPath != "" {
		return spec.OutputPath
	}
	return configured
}

// Sessions lists the live sessions in the order they were opened.
func (p *Process) Sessions() []*Session {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]*Session, 0, len(p.order))
	for _, id := range p.order {
		if s, ok := p.sessions[id]; ok {
			out = append(out, s)
		}
	}
	return out
}

// Children returns the live sessions opened under one parent.
func (p *Process) Children(parent uuid.UUID) []*Session {
	var out []*Session
	for _, s := range p.Sessions() {
		if s.Parent == parent {
			out = append(out, s)
		}
	}
	return out
}

// Get returns a live session by id.
func (p *Process) Get(id uuid.UUID) (*Session, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	s, ok := p.sessions[id]
	return s, ok
}

// Deletable reports whether this session's rows and files can be removed from under
// the process - the question a GUI asks before offering `mini sessions rm`'s
// irreversible cascade to a click.
//
// `sessions rm` has never asked it, and gets away with it: that command runs and
// exits, so at worst it deletes a conversation a *different* process is still
// writing, which notices on its next RecordMessage. A window is the opposite case. It
// has the session open, has a tab showing it, and intends to keep writing to it, so
// removing the tree from underneath it leaves a tab that cannot save, jobs whose rows
// vanish mid-flight, and - because Delete walks the subtree by parent_id - children
// this process is still driving.
//
// Two answers, one per holder:
//
//   - this process is driving it: refuse, and say so. The strip can close the tab
//     first, and then the row is nobody's but the human's again.
//   - another live process holds the owner stamp: refuse, by exactly the rule resume
//     already applies (resumeBlocked), so "open somewhere else" means one thing in
//     this package instead of two. A stale stamp from a crashed holder is not a
//     block - collecting a dead session's leftovers is precisely what this is for -
//     and on a platform that cannot answer liveness the refusal disables itself
//     rather than locking the row away forever.
//
// An unknown id is deletable: the store will say what it means about that, and a row
// that does not exist has no holder to protect.
func (p *Process) Deletable(id uuid.UUID) error {
	if _, live := p.Get(id); live {
		return fmt.Errorf("host: session %s is open in this window; close its tab before deleting it", id)
	}
	holder, err := p.Store.Owner(id.String())
	if err != nil {
		return err
	}
	if resumeBlocked(holder, os.Getpid(), ProcessAlive) {
		return fmt.Errorf("host: session %s is open in another mini process (pid %d); close it before deleting it", id, holder)
	}
	return nil
}

// Close ends every session in the process, children before their parents.
//
// The order is the whole point (§9.2): a parent's reap reaches into its
// children, so ending the parent first means it waits on children that are
// already being torn down by someone else, and the one state that must never be
// reachable is a running process whose session row is already closed. Children
// first makes that ordering impossible rather than merely unlikely.
//
// It does not close the store, and it does not cancel Process.ProcessCtx - the
// caller owns both. The store in particular must outlive this call, so that the
// terminal states the reaps record are still writable when they are written.
func (p *Process) Close() error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return nil
	}
	p.closed = true
	live := make([]*Session, 0, len(p.order))
	for _, id := range p.order {
		if s, ok := p.sessions[id]; ok {
			live = append(live, s)
		}
	}
	p.mu.Unlock()

	// Two passes, children then parents, because the tree is exactly two levels
	// deep by construction (§5.6) - no general topological sort is warranted for
	// a graph that cannot be three nodes tall, and saying so is better than
	// writing the loop that pretends it might be.
	for _, s := range live {
		if s.Kind != session.KindTop {
			_ = s.Close()
		}
	}
	for _, s := range live {
		if s.Kind == session.KindTop {
			_ = s.Close()
		}
	}
	return nil
}

// forget drops a closed session from the live set. The store keeps its row -
// this is a registry of what is running in this process, not of what ever
// happened, and conflating the two is how a UI ends up showing conversations the
// sweep already decided were dead.
func (p *Process) forget(id uuid.UUID) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.sessions, id)
	// A closed child is no longer attended through its parent's job card. A
	// restored one arrives through Reopen as a new handle, so keeping the old
	// object here would only retain a session nobody can drive.
	for key, child := range p.agentJobs {
		if child != nil && child.ID == id {
			delete(p.agentJobs, key)
		}
	}
	for i, o := range p.order {
		if o == id {
			p.order = append(p.order[:i], p.order[i+1:]...)
			return
		}
	}
}

// registerAgentJob records the child behind one of a parent's agent rows.
//
// The map is only a handle cache. The binding is written to the store first,
// because a process restart drops every handle and the parent must still be
// able to find the child its job was running. Failing the write fails the
// spawn: an agent job nobody can route to after a restart is the bug this
// table exists to remove, so it is not a warning to log and carry on from.
func (p *Process) registerAgentJob(parentID, jobID string, child *Session) error {
	if err := p.Store.BindAgentJob(parentID, jobID, child.ID.String()); err != nil {
		return err
	}
	p.mu.Lock()
	if p.agentJobs == nil {
		p.agentJobs = map[string]*Session{}
	}
	p.agentJobs[parentID+"/"+jobID] = child
	p.mu.Unlock()
	return nil
}

// childOfJob finds the session behind an agent row, scoped to the asking parent.
// The scope is a security property, not a nicety: job ids are unique per session,
// so an unscoped lookup would let one session send to another's subagent by
// guessing an id - and a send is a user message into somebody's conversation.
// ChildOfJob is the edge from a parent's agent-job row to the session running
// it, for a front end that has the job id and wants the child's live numbers -
// the steps it has taken, the tokens it has spent - which its own job row does
// not carry. The durable binding is read when the handle cache misses, so a
// child restored by a later process is found once its tab is open. A child
// whose handle is not in this process is still not found, and the card says
// nothing rather than guessing at numbers it cannot prove.
func (p *Process) ChildOfJob(parentID, jobID string) (*Session, bool) {
	return p.childOfJob(parentID, jobID)
}

func (p *Process) childOfJob(parentID, jobID string) (*Session, bool) {
	p.mu.Lock()
	c, ok := p.agentJobs[parentID+"/"+jobID]
	p.mu.Unlock()
	if ok && c != nil {
		return c, true
	}
	childID, err := p.Store.AgentJobChildFor(parentID, jobID)
	if err != nil || childID == "" {
		return nil, false
	}
	id, err := uuid.Parse(childID)
	if err != nil {
		return nil, false
	}
	return p.Get(id)
}

func (p *Process) processCtx() context.Context {
	if p.ProcessCtx != nil {
		return p.ProcessCtx
	}
	return context.Background()
}

// agentConfigOf and modelClientOf read the two sections Open needs from the
// merged config. They are separate functions because cmd/mini validates model
// presence in its own order and reports it its own way; the rules live here so a
// session assembled by any caller is assembled the same way.

// ClaimResumeTarget reserves a session before startup GC runs. host.New sweeps
// idle trees, and an idle tree is exactly what `mini -r` is about to open; the
// claim makes the target busy before that sweep. Claim is idempotent for our
// own pid, so host.Open can claim the same row again without conflict.
func ClaimResumeTarget(store *session.Store, id string) error {
	holder, err := store.Owner(id)
	if err != nil {
		return fmt.Errorf("host: %w", err)
	}
	if resumeBlocked(holder, os.Getpid(), ProcessAlive) {
		return fmt.Errorf("host: session %s is open in another mini process (pid %d); close it before resuming it here", id, holder)
	}
	if err := store.ClaimSession(id, holder); err != nil {
		if errors.Is(err, session.ErrAlreadyClaimed) {
			return fmt.Errorf("host: session %s was claimed by another process while starting; close it before resuming it here", id)
		}
		return fmt.Errorf("host: %w", err)
	}
	return nil
}

// resumeBlocked is the whole cross-process rule, as a function so it can be
// tested without staging a second process. An owner of 0 nobody holds the row;
// our own pid is a stale stamp from a session this process already closed (the
// release is best-effort, and a crash skips it); and a foreign pid that cannot be
// found is a crashed holder, for whom the sweep is exactly the right thing.
// Everything else - a live foreign pid - is the case that used to silently
// orphan another process's running jobs.
//
// alive is injected because on platforms that cannot answer the question
// ProcessAlive reports false, which disables the refusal rather than turning a
// "maybe dead" guess into a lockout.
func resumeBlocked(holder, mine int, alive func(int) bool) bool {
	if holder == 0 || holder == mine {
		return false
	}
	return alive(holder)
}

func agentConfigOf(merged map[string]any) *agent.Config {
	return agent.ConfigFromMap(config.Sub(merged, "agent"))
}

func modelClientOf(modelCfg map[string]any) (*model.Sushi, error) {
	m := model.NewSushi(modelCfg)
	if m.Model == "" {
		return nil, errors.New("no model set. Pass -m NAME or run `mini config setup`.")
	}
	return m, nil
}

// NewEnvironment builds the local interpreter from the `environment:` section.
// Exported so cmd/mini can keep constructing one for its own startup checks;
// Open does it for every session it creates.
func NewEnvironment(cfg map[string]any) *env.Local {
	l := &env.Local{
		CWD:     config.String(cfg, "cwd", ""),
		Env:     map[string]string{},
		Timeout: time.Duration(config.Int(cfg, "timeout", int(env.DefaultTimeout.Seconds()))) * time.Second,
	}
	for k, v := range config.Sub(cfg, "env") {
		if s, ok := v.(string); ok {
			l.Env[k] = s
			continue
		}
		l.Env[k] = fmt.Sprint(v)
	}
	return l
}

// skillUsage is the recorded use of every skill, newest per directory, handed to the
// disuse sweep as a plain map. skills never sees a store: the sweep's whole evidence is
// a lookup table now, which is why this replaced a callback over tool_calls - those rows
// are deleted with their session tree by the collector, so deriving "was it read" from
// them made skill aging a function of gc.idle_days, and archived skills whose only crime
// was having been used three weeks ago.
//
// Nil when there is no store, or when the table cannot be read: SweepAged treats nil as
// "no evidence" and refuses to act, which is the safe direction, rather than falling
// back to a directory mtime that condemns exactly the skills in daily use.
func (p *Process) skillUsage() map[string]time.Time {
	if p.Store == nil {
		return nil
	}
	uses, err := p.Store.SkillUses("")
	if err != nil {
		p.logger().Warn("skills: could not read the usage table; the disuse sweep will age nothing", "err", err)
		return nil
	}
	out := make(map[string]time.Time, len(uses))
	for _, u := range uses {
		if _, seen := out[u.Dir]; !seen {
			out[u.Dir] = u.LastUsed
		}
	}
	return out
}

// forgetMissingSkillUse drops usage rows for skill directories that are no longer on
// disk, so the table tracks the skills rather than the history of the machine.
//
// It runs before the sweep, and it is deliberately given only directories this process
// has just confirmed absent with os.Stat. That is the whole safety of the operation: a
// row is never deleted for a skill that exists, because deleting one is exactly the
// false miss the table was built to remove - the skill silently becomes "never used" and
// ages out on its mtime. A store that cannot be read is left alone rather than cleared.
//
// Rows are bounded by the number of skills, so this is a handful of stats per start and
// not a scan of anything.
func (p *Process) forgetMissingSkillUse() {
	if p.Store == nil {
		return
	}
	uses, err := p.Store.SkillUses("")
	if err != nil {
		return // logged by skillUsage on the same store; no second line for one failure
	}
	var gone []string
	for _, u := range uses {
		if _, err := os.Stat(u.Dir); os.IsNotExist(err) {
			gone = append(gone, u.Dir)
		}
	}
	if len(gone) == 0 {
		return
	}
	if err := p.Store.ForgetSkillUsage(gone); err != nil {
		p.logger().Warn("skills: could not prune the usage table", "err", err)
		return
	}
	p.logger().Info("skills: forgot the recorded use of deleted skills", "count", len(gone))
}
