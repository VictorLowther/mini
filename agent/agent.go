// Package agent runs the linear query-execute loop. The control flow began as a
// port of minisweagent/agents/default.py, which was the shortest path to a loop
// worth testing against, and it has grown past that shape: compaction, the
// session store, and background jobs each answer a problem the ported agent does
// not have. Provenance, not a ceiling.
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/instructions"
	"github.com/VictorLowther/mini/job"
	"github.com/VictorLowther/mini/memory"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
	"github.com/VictorLowther/mini/skills"
	"github.com/VictorLowther/mini/tpl"
)

// Version is reported as mini_version in every trajectory.
const Version = "0.1.0"

// ModeValue is the confirmation mode, safe to change while a turn is in
// flight. The window's menu writes it on the canvas thread while the agent
// reads it on its own goroutine; a plain string there is a data race in the
// authorization gate itself.
type ModeValue struct {
	v atomic.Value
}

// NewModeValue returns a mode holding s. Store on the zero value also works.
func NewModeValue(s string) ModeValue {
	var m ModeValue
	m.Set(s)
	return m
}

func (m *ModeValue) Get() string {
	if s, ok := m.v.Load().(string); ok {
		return s
	}
	return ""
}

func (m *ModeValue) Set(s string) { m.v.Store(s) }

// Config is AgentConfig plus InteractiveAgentConfig.
//
// It carries no budgets. Step limits, dollar limits and wall clocks are relics of
// the one-shot benchmark harness this port came from, where bounding an
// autonomous run was the only thing standing between a task and forever. Here a
// human is watching a persistent session, `jobs` reports elapsed time, and the
// brakes that work are job_kill, Quit and closing the process - so a budget
// stopped being a guardrail and became a second, invisible author of the report
// (docs/parallel-sessions.md §5.14). mode, whitelist_actions
// and confirm_exit are read by the interactive hooks and ignored when the loop
// has no hooks.
type Config struct {
	SystemTemplate string
	// No step, cost or wall-clock budget. See Cost below for what replaced them
	// and why - docs/parallel-sessions.md §5.14.
	MaxConsecutiveFormatErrors int
	OutputPath                 string

	Mode             ModeValue
	WhitelistActions []string
	// ReadAllow / ReadDeny / ReadOutside configure the `read` tool's path policy.
	// They sit beside the command whitelist because they answer the same question
	// - what may run without a human - about a different object: a path rather
	// than a command line. They are NOT a security boundary while the shell is
	// uncovered; see Loop.Paths.
	ReadAllow   []string
	ReadDeny    []string
	ReadOutside string
	ConfirmExit bool

	// Compaction (see docs/compaction-research.md §4 and agent/compaction.go):
	// the live context is append-only; a summary event fires near the edge of
	// the window, reads the warm prompt cache, and anchors the new projection.
	// ContextWindow is what the server actually runs - native extent, or the
	// YaRN-extended one. A run started by the CLI never trusts this number
	// over what the server's model list says; agent.context_window is the
	// fallback (see model.DiscoverContextWindow). The zero it can still hold
	// when a Config is built directly disables automatic compaction, crush's
	// rule for models whose window is unknown. 0 < CompactThresholdRatio <= 1
	// picks the trigger point; CompactKeepTokens is the verbatim tail budget.
	ContextWindow           int
	CompactEnabled          bool
	CompactThresholdRatio   float64
	CompactKeepTokens       int
	CompactSummaryMaxTokens int

	// MaxParallelCalls bounds how many tool calls from one assistant turn run
	// at the same time. The commands in a batch are independent by contract -
	// every action is its own shell, so nothing carries over between them - and
	// the loop now relies on that by running them together. This is the one
	// number that says how far to take it: 0 means DefaultMaxParallelCalls, a
	// negative value starts all of them at once, and a batch is never given more
	// workers than it has actions.
	MaxParallelCalls int
}

// InteractiveModes are the only values agent.mode may hold. "confirm" asks a
// human before running anything not whitelisted; "yolo" never asks; "human"
// issues the human's own commands instead of querying the model.
var InteractiveModes = []string{"human", "confirm", "yolo"}

// ValidateMode rejects a mode the port does not implement.
//
// This is the invariant upstream got for free from pydantic's Literal and the Go
// port silently dropped (A-2). Checking it at the config boundary is the fix;
// the gate now also fails closed, so a value that reaches it anyway asks rather
// than approving. Neither alone is enough: without this one, a typo is a silent
// policy change; without that one, any future caller that skips validation is a
// silent policy change again.
func ValidateMode(mode string) error {
	for _, m := range InteractiveModes {
		if mode == m {
			return nil
		}
	}
	return fmt.Errorf("agent.mode %q is not one of %s", mode, strings.Join(InteractiveModes, ", "))
}

// ConfigFromMap builds the agent section, with the upstream defaults.
func ConfigFromMap(m map[string]any) *Config {
	return &Config{
		SystemTemplate:             config.String(m, "system_template", ""),
		MaxConsecutiveFormatErrors: config.Int(m, "max_consecutive_format_errors", 3),
		OutputPath:                 config.String(m, "output_path", ""),
		Mode:                       NewModeValue(config.String(m, "mode", "confirm")),
		WhitelistActions:           config.StringSlice(m, "whitelist_actions"),
		ReadAllow:                  config.StringSlice(m, "read_allow"),
		ReadDeny:                   config.StringSlice(m, "read_deny"),
		ReadOutside:                config.String(m, "read_outside_workspace", "ask"),
		ConfirmExit:                config.Bool(m, "confirm_exit", true),
		ContextWindow:              config.Int(m, "context_window", 0),
		CompactEnabled:             config.Bool(m, "compact_enabled", true),
		CompactThresholdRatio:      config.Float(m, "compact_threshold_ratio", 0.9),
		CompactKeepTokens:          config.Int(m, "compact_keep_tokens", 40000),
		CompactSummaryMaxTokens:    config.Int(m, "compact_summary_max_tokens", 16384),
		MaxParallelCalls:           config.Int(m, "max_parallel_calls", 0),
	}
}

// Dump is the "agent" section of the trajectory config.
func (c *Config) Dump() map[string]any {
	outPath := any(nil)
	if c.OutputPath != "" {
		outPath = c.OutputPath
	}
	return map[string]any{
		"system_template":               c.SystemTemplate,
		"max_consecutive_format_errors": c.MaxConsecutiveFormatErrors,
		"output_path":                   outPath,
		"mode":                          c.Mode.Get(),
		"whitelist_actions":             c.WhitelistActions,
		"read_allow":                    c.ReadAllow,
		"read_deny":                     c.ReadDeny,
		"read_outside_workspace":        c.ReadOutside,
		"confirm_exit":                  c.ConfirmExit,
		"context_window":                c.ContextWindow,
		"compact_enabled":               c.CompactEnabled,
		"compact_threshold_ratio":       c.CompactThresholdRatio,
		"compact_keep_tokens":           c.CompactKeepTokens,
		"compact_summary_max_tokens":    c.CompactSummaryMaxTokens,
		"max_parallel_calls":            c.MaxParallelCalls,
	}
}

// Hooks is the user-in-the-loop seam: nil means yolo with no prompts, which is
// DefaultAgent's behaviour. Each method returns either nil (proceed), or an
// *model.Interrupt whose messages the loop appends.
type Hooks interface {
	// BeforeExecute runs before any action is executed. Returning an
	// interrupt skips the whole batch.
	BeforeExecute(ctx context.Context, actions []model.Action, tvars map[string]any) error
	// OnSubmit is asked whether the run really ends here; an interrupt (a new
	// task, or a mode switch) continues the run instead.
	OnSubmit(ctx context.Context, exitMsg model.Message) error
	// OnLimits went away with the budgets it existed to lift (§5.14). It is not
	// replaced here on purpose: a hook nothing can call is still a method every
	// implementation has to answer for, and there were four of them.
	// NextHumanCommand asks the user for a command to run instead of querying
	// the model; ok is false whenever the mode is not "human".
	NextHumanCommand(ctx context.Context) (command string, ok bool)
	// OnMessage is called for every message appended to the history, which is
	// where an interactive front end prints things.
	OnMessage(m model.Message)
	// OnInterrupt turns a cancelled turn into the messages that record it.
	OnInterrupt(ctx context.Context) error
}

// CallOpener is the optional half of Hooks: it tells a front end that one of the
// actions it announced has its result file open, and where that file is.
//
// Optional for the same reason Issuer is on the UI side: the half that wants it is
// a window that streams a running command's output into the card that call was
// issued into, and a front end that prints text has nothing to do with the path.
// The loop opens the slot before executing, so this is the only moment the
// information exists to hand over - after the call there is only the result.
type CallOpener interface {
	OnCallOpened(action model.Action, path string)
}

// QueueNotifier is the optional half of Hooks: it says a message has entered the
// steering queue and will reach the history at the next step boundary, so a front
// end can show it waiting rather than showing nothing until it lands.
//
// Optional for the reason CallOpener is: a front end that prints text prints the
// message when it arrives and has no card standing in for a turn not yet taken,
// and an empty method on every implementation is the dead-code shape this package
// keeps deleting elsewhere.
//
// Unlike every other Hooks method this one can arrive on any goroutine, because
// QueueMessage does: it is how a parent's job_send reaches a running child and how
// a keystroke reaches a loop that is mid-call. An implementation may record or
// post, and must neither touch a canvas nor block - a notifier that waits on the
// toolkit would let a typing human stall the agent goroutine, and a queued message
// is supposed to cost nothing until the boundary.
type QueueNotifier interface {
	OnMessageQueued(m model.Message)
}

// Recorder is the session store's write side. One call records one thing;
// every method is called from the agent goroutine only. *session.Session
// satisfies it structurally; agent never imports session, only model, so
// storage can be dropped or replaced without touching the loop.
type Recorder interface {
	// RecordMessage appends one turn and returns its number.
	RecordMessage(m model.Message) (turn int64, err error)
	RecordProgress(cost float64, nCalls int) error
	// OpenToolCall acquires action idx of msg - whose row and transcript slot
	// the recording of the issuing turn already allocated - and returns the
	// call with its result file open for writing.
	OpenToolCall(msg model.Message, idx int, action model.Action) (model.ToolCall, error)
	// CompleteToolCall closes the call's row with the outcome the loop
	// measured on the closed file, including the byte offset of the model's
	// view.
	CompleteToolCall(c model.ToolCall, out model.ToolOutcome) error
}

// Loop is the DefaultAgent equivalent.
type Loop struct {
	Cfg   *Config
	Model model.Model
	Env   env.Environment
	// CommandBudget is how long a foreground command is waited on before it is
	// moved to the background. Set it from the environment's configured
	// timeout so there is one number; zero means env.DefaultTimeout. Keeping it
	// here rather than reading it off the Environment is deliberate: the
	// interface has no timeout to expose, and a container environment's idea of
	// a sane wait should not have to widen the contract.
	CommandBudget time.Duration
	// Jobs is the registry backgrounded commands are handed to. nil means this
	// run cannot background anything - a test harness, or a front end that has
	// not wired one up - and `background: true` then comes back as a reported
	// failure rather than a command that silently ran in the foreground.
	Jobs  *job.Manager
	Hooks Hooks
	// Recorder persists the transcript; nil turns persistence off, but never
	// the capture: the loop still writes each command's output to a scratch
	// file it reads back.
	Recorder Recorder
	// Tools is the set this session was advertised, and the authority for what
	// its own prompts may say about them (§5.6). Zero means the top-level set.
	// A subagent gets model.SubagentTools, which is how "no spawn tool for
	// children" reaches the instructions rather than only the request body: a
	// capability that is hidden from the array but discussed in the prose is a
	// capability the model will try to use and be refused for.
	Tools model.ToolSet
	// Paths is the read path policy: which files the `read` tool may open, and
	// which it must refuse without asking. nil allows everything, which is what a
	// session configured with neither list gets, and it is checked inside the
	// tool rather than only in the confirmation gate for the reason given at
	// readObservation.
	//
	// This is policy, not isolation: the shell is not covered by it, because mini
	// has no OS sandbox to put the same list into. See docs/read-tool-survey.md
	// §6.5.3 before describing it to anyone as a restriction.
	Paths *model.PathPolicy
	// Sess is the session row the `ledger` tool keeps its map on. nil means this
	// loop has no store to write to, and the tool reports that rather than
	// keeping a map nobody will ever read back - the failure qwen-code shipped,
	// where the sidecar file is written and no production code reads it
	// (todoWrite.ts:643).
	Sess *session.Session
	// ledger is the map as this loop last saw it, and ledgerStats its size. The
	// document itself is re-read from the store on every write (see
	// agent/ledger.go), because it has two authors and a cached copy held across
	// turns would let a model write overwrite a destination the human set in the
	// meantime; what is cached here is the copy the status line reads on the
	// paint path, where a disk query is not allowed.
	// mutated records that this run performed an action that could change
	// something: a command, or a delegation that runs commands. It is the
	// trigger condition for the one look-back question (§6), and it is
	// deliberately not derived from the map - a plan the model wrote and then
	// closed without running anything has nothing to examine.
	mutated     bool
	ledgerMu    sync.Mutex
	ledger      model.Ledger
	ledgerStats session.LedgerStats
	// reads counts identical `read` results so the third one says so out loud.
	// Per-session and in-memory: a repeat across two sessions is not a loop, and
	// persisting it would tell a fresh session its first read is a re-read.
	// A value, not a pointer: parallel calls reach it from the first read, so
	// there must be no lazy init for them to race on.
	reads repeatReads
	// Origin names this session to a human when a question about it is asked
	// somewhere else. It is empty for a top-level session and the subagent's
	// chosen name for a child, and it reaches prompts through TemplateVars as
	// `asker` rather than through a new argument on Hooks, because the seam
	// already carries the loop's own variables (decision 13).
	//
	// Carried rather than derived is the point: qwen's `subagentId` exists because
	// ids from different layers cannot be compared to tell own work from nested,
	// and a prompt that cannot say who is waiting is how a human approves a
	// subagent's command believing it was their own (§5.5).
	Origin string
	// OnRunEnd, when set, is called once with exactly what Run returns. It is the
	// owner's seam, not a front end's: a delegated session can be driven by a
	// parent's job wrapper or by a front end that reopened its tab, and the loop
	// is the only path both take. Hooks cannot carry it - they are a front end's
	// questions, and a restored child may have none at all.
	OnRunEnd func(info map[string]any, err error)
	// Goal is the destination as the human stated it, from --goal. It is the one
	// write the map takes before the model has acted, and it lands over anything
	// already there: one-shot constrains the tool and not the author, so a goal
	// typed on purpose is never something the model has to be beaten to
	// (docs/polya-rewrite.md §2.5, as amended). The `ledger` tool may name the
	// same field, but only on the call that creates the map.
	Goal string
	// Spawner is the host seam the subagent tools need: the loop is not allowed
	// to know what a session is, in the same way it is not allowed to know what
	// a store is (Recorder) or what a terminal looks like (Hooks). nil means
	// this loop cannot spawn, and the tools say so rather than failing quietly -
	// they are not even advertised to it, since a loop built without a Spawner
	// gets the subagent tool set (§5.6).
	Spawner Spawner
	// Skills is the catalog this session advertises, already scanned from the
	// roots the caller resolved. nil means this session has no skills at all, which
	// is not a degraded mode: the Skills section still renders, with "No skills
	// loaded." as its stated value.
	//
	// It used to be gated on the listing being non-empty, on zero's byte-identical
	// guarantee, and that was reversed on purpose - a session that picked up a skill
	// mid-run had been told nothing about how to use one, and its notice described a
	// capability the prompt never mentioned. So a fresh install pays the section, and
	// this field no longer claims otherwise: the comment said "pays nothing" for as
	// long as the section has been unconditional, which is the sort of sentence that
	// sends the next person trimming prompt cost to optimise a saving that is not
	// there. What is free is the catalog listing itself, not the prose around it.
	//
	// The loop is deliberately handed a scanned set rather than a list of
	// directories: knowing where skills live is a product rule about checkouts
	// and state dirs, which is host territory, exactly as the store is for
	// Recorder and the terminal is for Hooks. Rescan keeps the roots inside
	// the value, so a mid-session refresh needs no path knowledge here.
	Skills *skills.Set
	// Instructions is the AGENTS.md / CLAUDE.md block, already read when the session
	// was built (§7.5). Nil means this session has none, which is a normal state and
	// not a degraded one: Render is nil-safe and the template section is conditional,
	// so a session with no instruction files renders a prompt byte-identical to the
	// one this feature shipped without.
	Instructions *instructions.Set
	// Memory is this project's remembered context (§7.8), loaded when the session was
	// built. Nil is normal: no section renders at all, and both Block and CaptureBlock
	// are nil-safe, which is what lets the template variables be supplied
	// unconditionally under missingkey=error. A real root with no files renders the
	// capture section: a fresh project has to be told where a lesson goes.
	Memory *memory.Memory
	// GlobalMemory is the common margin: lessons true in every project, loaded from
	// <state>/memory rather than keyed on this session's checkout. It reaches the
	// prompt in its own block before the project's, so a preference is visible even
	// in a session with no project. Nil and empty render nothing.
	GlobalMemory *memory.Memory
	// LearnedRoots are the two directories a session may author skills into (§7.10),
	// handed over by host for the same reason Skills is: knowing where state lives is
	// a product rule about checkouts and the state tree, which is host's business and
	// not the loop's. The window reads it to offer promotion; a zero value simply
	// means there is nothing to offer, and Promote refuses rather than guessing.
	LearnedRoots skills.Learned
	// Handler receives streamed reasoning/content while Model.Query runs.
	Handler *model.Handler
	Logger  *slog.Logger

	// messages is the transcript the conversation is built from. It is
	// unexported because the field being public was the bug (A-4): the loop
	// owns this slice, every write happens on the agent goroutine, and
	// `agent.go` has said for as long as it existed that reading it from
	// another goroutine races - a convention the type system could not enforce
	// and a second reader duly violated, which is what turned `go test -race
	// ./agent/` red. Outside the loop, read Messages().
	messages []model.Message
	Cost     float64
	NCalls   int

	consecutiveFormatErrors int
	start                   time.Time
	resumed                 []model.Message
	extraVars               map[string]any
	// skillAdvertised is the catalog the model has already been shown: name to
	// description, taken from the system prompt at Run and updated with each
	// notice. It is the diff base for the append-only update path, and on a
	// resumed session it is rebuilt from the *stored* prompt rather than from
	// disk, because the prompt the model is reading is the old one and seeding
	// from disk would hide every skill added while mini was closed (§7.3.6).
	skillAdvertised map[string]skills.AdvertisedSkill
	// skillsLive is the catalog as most recently rescanned. It is separate from
	// the caller-supplied Skills because a rescan happens on the agent goroutine
	// at each step boundary while TemplateVars is read from others (the GUI's
	// prompt preview, a parent building a child's variables), and swapping one
	// exported field under both is the race that split already caused once.
	skillsLive *skills.Set
	mu         sync.Mutex
	cancelTurn context.CancelFunc
	// paused is non-nil while the session is held at a step boundary; closing it
	// releases the wait. pauseMu guards the pointer only - a waiter holds its own
	// copy, so a Pause racing an Unpause cannot strand a second waiter on a
	// channel nobody will close.
	pauseMu sync.Mutex
	paused  chan struct{}
	running bool
	snap    Snapshot
	pending Snapshot
	runCtx  context.Context
	// queued is the in-memory half of the pending queue: what the human typed
	// that the model has not been shown yet. A session with a store writes its
	// queue to pending_messages instead, so this slice holds only a store-less
	// loop's messages and any that the store refused - see QueueMessage.
	queued []model.Message
	// work is the "the harness has armed a step" signal; see work.go. Lazily
	// created and mu-guarded, because a Loop is built by struct literal in
	// several places and a nil channel would silently never fire.
	work chan struct{}
	// scratchDir holds the temp result files of a run without a Recorder;
	// empty otherwise. It must live until Run returns, not merely until its
	// turn is rendered, because the trajectory written after every step
	// reads the result files back.
	scratchDir string

	// Compaction state (see compaction.go). Everything except manualCompact
	// belongs to the agent goroutine; manualCompact is the UI's cross-goroutine
	// request, guarded by mu.
	manualCompact  bool
	compactFails   int
	autoCompactOff bool
	overflowBudget int
	lastCtxTokens  int
	tokensIn       int
	tokensOut      int
	costIn         float64
	costOut        float64
}

// scratchToolCall is the no-store fallback: an anonymous temp file in the
// run's scratch directory. Number stays 0, which is the "not recorded"
// sentinel the loop and CompleteToolCall both respect.
func (l *Loop) scratchToolCall(action model.Action) (model.ToolCall, error) {
	f, err := os.CreateTemp(l.scratchDir, "*.log")
	if err != nil {
		return model.ToolCall{}, err
	}
	return model.ToolCall{Path: f.Name(), File: f, Action: action}, nil
}

// Resume seeds the history from the session store before Run. The stored
// transcript already carries the system and instance messages, so Run will not
// render or append them again; Cost and NCalls are seeded by the caller from
// the session row.
//
// It also seeds the run's own numbers from those same rows, and publishes them,
// so a reopened tab opens showing what it knows. Before this, the footer read
// "step 0" with no cost and no tokens until the human sent a message: the row
// had the calls and the spend, the transcript had every reply's usage, and
// nothing put them in front of the reader. The window that reloaded a 40-step
// conversation had less on screen than the one that never loaded it.
//
// The figures are folded with the SAME readers a live run uses (see
// recordCostSplit) rather than with a query over the table, which is what keeps
// a restored total and a live total meaning one thing -- the mistake this
// project has already made once with two sources for one number (section 8.19).
// PrimeForView loads what the front ends display before the first turn of a resumed
// session.
//
// Resume hands the transcript to the loop and loadLedger reads the map, but both are
// deferred: the map is loaded by Run, and the history is installed by Run. A session
// reopened and left at the ready line therefore has no in-memory transcript and no
// in-memory map, and everything that reads the live copy says so - the rail's map
// section reads "no map yet" for a session with a full route in the store, and its
// skills section counts zero read because read-ness is derived from the commands in
// the transcript, which is the one thing not yet installed. Resume's own comment
// objects to a restored conversation showing less than one that never had to load;
// this is that same complaint one screen over.
//
// Both loads are deliberately narrow. The map is only copied when the loop holds
// none, because Run's loadLedger is the authoritative path - it also folds in a
// --goal the human set - and this must not pre-empt it or arm the goal notice early.
// The history is only installed when empty AND there is a resumed transcript waiting,
// so a fresh session's empty history stays empty and Run's own setHistory sequence is
// unaffected.
//
// It reads the store, so it is not for the paint path. Callers are the off-thread
// refresh that already fetches the job list (GUI.refreshLiveJobsSoon).
func (l *Loop) PrimeForView() {
	if l.Sess == nil {
		return
	}
	l.ledgerMu.Lock()
	if l.ledger.Empty() {
		if doc, err := l.Sess.GetLedger(); err == nil {
			l.ledger = doc
		}
	}
	l.ledgerMu.Unlock()

	l.mu.Lock()
	if len(l.messages) == 0 && len(l.resumed) > 0 {
		l.messages = l.resumed
	}
	l.mu.Unlock()
}

func (l *Loop) Resume(msgs []model.Message) {
	l.resumed = msgs
	l.rememberStoredProgress(msgs)
}

// rememberStoredProgress folds the stored transcript's per-call numbers into the
// loop's totals and publishes the result. Called from Resume, before any run is
// in flight, so the writes need no lock beyond the one the snapshot itself is
// read under.
//
// What it declines to restore is deliberate:
//
//   - Cost and NCalls come from the session row, from the caller. They are what
//     RecordProgress persisted for exactly this purpose, and they are what the
//     step and cost limits are compared against, so a second arithmetic -- this
//     sum over rows -- would be a figure that can disagree with the number that
//     decides whether a run continues.
//   - A reply stored before the priced split existed contributes nothing to the
//     halves. costText already omits a half it does not have, which is the right
//     answer: "$0.00" would claim a free turn, and an absent half says the
//     transcript never said.
//   - The context figure is anchored on the newest reply that reported usage,
//     which understates whatever was appended after it -- the observation that
//     follows the last answer. That is the same relationship the live number
//     has to its anchor, so the footer's tilde logic keeps working unchanged.
//     A transcript with no usage anywhere leaves it at zero, and the footer
//     omits ctx rather than inventing a chars/4 figure for a conversation this
//     process has not yet projected.
func (l *Loop) rememberStoredProgress(msgs []model.Message) {
	var ctxTokens int
	var ctxReported bool
	var tokPerSec float64
	for _, m := range msgs {
		extra, _ := m["extra"].(map[string]any)
		if extra == nil {
			continue
		}
		l.costIn += config.Float(extra, "cost_in", 0)
		l.costOut += config.Float(extra, "cost_out", 0)
		// model.UsageOf, not a direct key read: a reply stored a turn ago carries
		// its usage under response, and the live loop folds it from model_stats.
		// Reading one of the two would make the restored footer quietly zero for
		// transcripts that do have the numbers.
		if usage := model.UsageOf(m); usage != nil {
			l.tokensIn += model.UncachedPromptTokens(usage)
			l.tokensOut += int(config.Float(usage, "completion_tokens", 0))
			if prompt := int(config.Float(usage, "prompt_tokens", 0)); prompt > 0 {
				ctxTokens, ctxReported = prompt, true
			}
		}
		// The last call's speed is genuinely that call's own, and the newest
		// reply that has it is still the newest there is: a resumed tab showing
		// no tok/s beside a tok/s it will show after one keystroke is the same
		// inconsistency in miniature.
		if resp, ok := extra["response"].(map[string]any); ok {
			if timings, ok := resp["timings"].(map[string]any); ok {
				if v := config.Float(timings, "predicted_per_second", 0); v > 0 {
					tokPerSec = v
				}
			}
		}
	}
	l.lastCtxTokens = ctxTokens
	l.mu.Lock()
	l.pending = Snapshot{
		Calls: l.NCalls, Cost: l.Cost,
		CostIn: l.costIn, CostOut: l.costOut,
		TokensIn: l.tokensIn, TokensOut: l.tokensOut,
		ModelTokPerSec: tokPerSec,
		CtxTokens:      ctxTokens, CtxReported: ctxReported,
	}
	// snap, not merely pending: publish() would also record progress back to the
	// row, and a reload that has run nothing has nothing to report.
	l.snap = l.pending
	l.mu.Unlock()
}

// callContext applies the model's own budget for one command. The deadline
// travels on the context because that is how env.Local is told to prefer a
// caller's number over its default, which keeps the Environment signature free
// of a timeout argument a container environment would have to imitate blindly.
func (l *Loop) callContext(ctx context.Context, action model.Action) (context.Context, context.CancelFunc) {
	if action.TimeoutS <= 0 {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, time.Duration(action.TimeoutS)*time.Second)
}

// runForeground is one command with the model's own budget applied and released.
func (l *Loop) runForeground(ctx context.Context, action model.Action, sink io.Writer) (env.Result, error) {
	cctx, cancel := l.callContext(ctx, action)
	defer cancel()
	return l.Env.Execute(cctx, action.Command, "", sink)
}

// runCommand executes one action, deciding what happens when it outruns its
// budget: the command becomes a job rather than a corpse.
//
// Both cases go through the job manager, and that is the load-bearing part.
// Waiting and running have to be separate things before the deadline arrives,
// because env's handler kills the process group when its context expires - so a
// design that ran the command normally and "promoted" it afterwards would be
// promoting something it had already killed. With the manager holding the run,
// expiring the wait means stopping the wait and keeping the run.
//
// detached reports that the caller handed off, which means the result file is
// still open for writing and the observation is the handoff note, not a tail.
func (l *Loop) runCommand(ctx context.Context, action model.Action, tc model.ToolCall, sink io.Writer) (res env.Result, detached bool, err error) {
	if l.Jobs == nil {
		if action.Background {
			// Refuse rather than obey the letter of the request and break its
			// intent: running a 30-second command in the foreground after being
			// told not to wait for it is worse than an error, because the model
			// would have no way to tell the two apart.
			return noRegistryResult(), false, nil
		}
		// No registry, so nothing can be promoted: the environment's own
		// deadline is the only bound, and it still ends the command.
		r, err := l.runForeground(ctx, action, sink)
		return r, false, err
	}
	run, err := l.Jobs.Launch(job.Spec{
		Command: action.Command, Label: action.Description,
		TCNO: tc.Number, File: tc.File, Path: tc.Path,
	})
	if err != nil {
		return refusedObservation(err), false, nil
	}

	if action.Background {
		return l.handoff(run, action, "started in the background")
	}

	budget := l.budget()
	if action.TimeoutS > 0 {
		budget = time.Duration(action.TimeoutS) * time.Second
	}
	timer := time.NewTimer(budget)
	defer timer.Stop()
	select {
	case <-run.Done():
		return run.Result(), false, nil
	case <-ctx.Done():
		// A user interruption ends the run too: the command was asked for by a
		// turn that the human just cancelled, and leaving it burning would be
		// the abandoned-job failure this design exists to prevent. Promotion is
		// for a budget running out, not for a person running out of patience.
		_ = run.Kill()
		return env.Result{}, false, ctx.Err()
	case <-timer.C:
		return l.handoff(run, action, fmt.Sprintf(
			"still running after %s", budget.Truncate(time.Second)))
	}
}

// jobsObservation answers the jobs tool by writing the registry listing into the
// call's own result file. That is deliberate: a session with two hundred
// finished jobs then gets mini's normal truncate-and-spill treatment instead of a
// special case, and the model gets a path it already knows how to page through.
func (l *Loop) jobsObservation(action model.Action, sink io.Writer) env.Result {
	if l.Jobs == nil {
		return noRegistryResult()
	}
	list, err := l.Jobs.List()
	if err != nil {
		return env.Result{ReturnCode: 1, ExceptionInfo: err.Error()}
	}
	want := action.Command
	running := 0
	var b strings.Builder
	for _, j := range list {
		if want != "" && j.ID != want {
			continue
		}
		if j.State == session.JobRunning {
			running++
		}
		fmt.Fprintf(&b, "%s  %s  %s", j.ID, j.State, jobAge(j))
		if j.ExitCode != nil {
			fmt.Fprintf(&b, "  exit %d", *j.ExitCode)
		}
		if why := jobWhy(l, j); why != "" {
			fmt.Fprintf(&b, "  why=%s", why)
		}
		fmt.Fprintf(&b, "\n    out=%s", j.OutputPath)
		if size, age, ok := jobFileStat(j.OutputPath); ok {
			fmt.Fprintf(&b, "  (%s, last write %s)", size, age)
		}
		if j.Label != "" {
			fmt.Fprintf(&b, "\n    label=%s", j.Label)
		}
		if j.Command != "" {
			fmt.Fprintf(&b, "\n    cmd=%s", oneLine(j.Command, 200))
		}
		b.WriteString("\n")
	}
	if b.Len() == 0 {
		if want != "" {
			return env.Result{ReturnCode: 1,
				View: fmt.Sprintf("no job %s in this session\n", want)}
		}
		return env.Result{ReturnCode: 0, View: "no jobs in this session. A command that outlives " +
			"its wait, or one started with background: true, appears here with its id and output path.\n"}
	}
	// The pointer to the log has to name a tool this session was actually given:
	// `tail -n` is the right instruction for a session without `read`, and the
	// wrong one for every session that has it - a job's log is exactly the file
	// where `read` beats `tail`, because the header it prints names the total and
	// `tail` never does.
	how := fmt.Sprintf("Read a log with %s, or from=N for a known part", l.readCommand("<out>", true))
	fmt.Fprintf(&b, "%d job(s), %d running. %s; end one with job_kill.\n",
		strings.Count(b.String(), "\n    out="), running, how)
	if sink != nil {
		_, _ = io.WriteString(sink, b.String())
	}
	return env.Result{ReturnCode: 0}
}

// killObservation ends jobs. It is the only way to do that, and the reason is
// structural rather than a permission: the interpreter is in-process, so a
// command may be holding several external children at once (a pipeline, a
// `&`, make -j, a loop) and none of them is addressable as "the job" from
// inside a shell. Cancellation reaches all of them, because the run owns the
// context every command it started was signalled through.
// spawnObservation answers an `agent` call the way a backgrounded bash call is
// answered: with the job's id and where its output is going, and no result,
// because there is not one yet. That is the contract the tool description sells
// and the reason the row exists before the report does.
func (l *Loop) spawnObservation(ctx context.Context, action model.Action, sink io.Writer) env.Result {
	if l.Spawner == nil {
		// Unreachable for a session assembled by host - a loop without a
		// Spawner is not offered the tool - but a hand-built Loop could get
		// here, and "this harness cannot spawn" is a truer answer than a panic.
		return refusedObservation(errors.New("subagent spawning is not available in this session"))
	}
	name, _ := action.Args["name"].(string)
	prompt, _ := action.Args["prompt"].(string)
	workdir := action.Str("workdir")
	if strings.TrimSpace(name) == "" || strings.TrimSpace(prompt) == "" {
		return refusedObservation(errors.New("agent needs both a short 'name' and the full 'prompt' for the subagent"))
	}
	reply, err := l.Spawner.Spawn(ctx, SpawnRequest{Name: name, Prompt: prompt, Workdir: workdir})
	if err != nil {
		fmt.Fprintf(sink, "refused: %v\n", err)
		return refusedObservation(err)
	}
	fmt.Fprintf(sink, "started subagent %q as job %s, output at %s\n", reply.Name, reply.JobID, reply.OutputPath)
	fmt.Fprintf(sink, "it runs in its own session; its report arrives as a background result when it finishes.\n")
	// The waiting rule is repeated here on purpose. The `agent` schema and the
	// system prompt both say it, and both may be many turns and one compaction
	// away; this line is read at the moment the parent decides what to do next,
	// which is the only moment the rule has any value. A subagent is the same
	// model on the same task in the same tree, so the tempting move - starting
	// on it while the child is out of the way - is precisely the one that buys
	// one answer twice, and the second copy of the sentence costs a line.
	fmt.Fprintf(sink, "the task is its work now, not yours: doing it beside it pays for one answer twice.\n")
	fmt.Fprintf(sink, "start any other agents you need, then end your turn - the report resumes you by itself.\n")
	fmt.Fprintf(sink, "to steer it or ask it for more, use job_send with this id.\n")
	// Pending, not returncode 0 - the same lesson the handoff path already
	// records (see the comment on `detached` above). A freshly spawned subagent
	// has done nothing yet, and a 0 here is read by every front end as "this
	// call finished successfully", which would close the card on a conversation
	// that has not produced a line.
	return env.Result{
		Pending: true,
		Extra: map[string]any{
			"job_id": reply.JobID, "job_output_path": reply.OutputPath,
			"subagent": reply.Name,
		},
	}
}

// sendObservation answers `job_send`. Success is a bare ok: the message is not
// an result the model waits on, and inventing a shape for "it was delivered"
// would be one more thing to describe in the tool.
func (l *Loop) sendObservation(ctx context.Context, action model.Action, sink io.Writer) env.Result {
	if l.Spawner == nil {
		return refusedObservation(errors.New("this session cannot speak to subagents"))
	}
	id, _ := action.Args["id"].(string)
	text, _ := action.Args["text"].(string)
	if strings.TrimSpace(id) == "" || strings.TrimSpace(text) == "" {
		return refusedObservation(errors.New("job_send needs an 'id' (from the jobs tool) and the 'text' to send"))
	}
	if err := l.Spawner.Send(ctx, id, text); err != nil {
		fmt.Fprintf(sink, "refused: %v\n", err)
		return refusedObservation(err)
	}
	fmt.Fprintf(sink, "delivered to %s\n", id)
	return env.Result{ReturnCode: 0}
}

func (l *Loop) killObservation(action model.Action, sink io.Writer) env.Result {
	if l.Jobs == nil {
		return noRegistryResult()
	}
	all := action.Bool("all")
	ids := []string{}
	switch {
	case all:
		list, err := l.Jobs.List()
		if err != nil {
			return env.Result{ReturnCode: 1, ExceptionInfo: err.Error()}
		}
		for _, j := range list {
			if j.State == session.JobRunning {
				ids = append(ids, j.ID)
			}
		}
	case action.Command != "":
		ids = append(ids, action.Command)
	default:
		return env.Result{ReturnCode: 1,
			View: "job_kill needs an id from the jobs tool, or all: true\n"}
	}

	var b strings.Builder
	failed := 0
	for _, id := range ids {
		run, err := l.Jobs.Get(id)
		if err != nil {
			// No live handle. It may be a row this process never started -
			// after a restart mini cannot prove a pid is still the job's, and
			// guessing is how you kill somebody else's recycled process.
			row, rerr := l.Jobs.Session.GetJob(id)
			switch {
			case rerr != nil:
				failed++
				fmt.Fprintf(&b, "%s: no such job in this session\n", id)
			case row.State == session.JobOrphaned:
				failed++
				fmt.Fprintf(&b, "%s: already orphaned when mini restarted; its process is outside this run's ownership and was not signalled\n", id)
			default:
				fmt.Fprintf(&b, "%s: already finished (%s)\n", id, row.State)
			}
			continue
		}
		if err := run.Kill(); err != nil {
			failed++
			fmt.Fprintf(&b, "%s: %v\n", id, err)
			continue
		}
		row, _ := run.Row()
		fmt.Fprintf(&b, "%s: killed\n", id)
		if row != nil && row.Command != "" {
			fmt.Fprintf(&b, "  stopped: %s\n", oneLine(row.Command, 120))
		}
	}
	if len(ids) == 0 {
		b.WriteString("no running jobs to kill\n")
	}
	code := 0
	if failed > 0 && failed == len(ids) {
		code = 1
	}
	if sink != nil {
		_, _ = io.WriteString(sink, b.String())
	}
	return env.Result{ReturnCode: code}
}

// wakeLimit caps how much one boundary reports. It is a batching rule for
// message size, not a limit on work: firings past the batch stay queued and are
// delivered at the following boundaries, so no job's result is ever refused or
// lost. Eight matches the default job
// cap, and it keeps a pathological queue from turning one message into a log
// dump; anything left over is still in the queue, claimed by nobody, and comes
// back at the next boundary.
const wakeLimit = 8

// jobWake drains the firing queue into the message the design promises: one
// appended user message at a step boundary, bounded, holding one delivery section
// per firing, and never an edit to anything already in history.
//
// The batch is what the shape is for. Every ending still owed at this boundary
// goes into the same message, each in its own labelled section, so eight jobs
// that finished during one turn cost one turn of attention rather than eight
// messages and eight holes in the transcript. That is only readable because a
// delivery is self-contained - id, exit, path, counts, guidance - so the sections
// concatenate in any order and any one of them survives being quoted back or
// clipped without losing which job it reported.
//
// It returns zero or one message - an empty slice when there is nothing to say,
// because a wake that says nothing costs a message, a turn of attention, and a
// permanent hole in the transcript that a resumed run has to reason around.
//
// This replaces asking the model to call a wait tool. Results arrive on their
// own, so the only thing the model has to decide is whether it has work left: if
// all that remains is waiting for a job, it should stop, and the harness will
// bring it back with the outcome. That is why the queue is durable and claimed
// only on delivery - a job that ends after a submission is still here at the next
// boundary, in this run or the next one.
func (l *Loop) jobWake() ([]model.Message, []int64) {
	if l.Jobs == nil {
		return nil, nil
	}
	fire, err := l.Jobs.PendingFirings(wakeLimit)
	if err != nil {
		// A queue that cannot be read must not end the run: the events are still
		// there and the next boundary tries again.
		l.logger().Error("jobs: could not drain the wake queue", "err", err)
		return nil, nil
	}
	if len(fire) == 0 {
		return nil, nil
	}
	var b strings.Builder
	if len(fire) == 1 {
		b.WriteString("A background job ended while you were working on something else.\n")
	} else {
		fmt.Fprintf(&b, "%d background jobs ended while you were working on something else.\n", len(fire))
	}
	// The pending set is concatenated into this one message rather than appended
	// as one message per job: the model sees every ending in a single turn, and
	// the transcript keeps one harness-authored hole instead of one per job. Each
	// record carries the facts the others do not - id, exit, path, counts - which
	// is what lets a section be read on its own, quoted back, or survive a front
	// end clipping the message, without losing which job it was about.
	// The ids travel beside the digest so a card can name the jobs that ended
	// without quoting the whole message at the human: extra is stripped before the
	// request (model/sushi.go), so this is the same fact the content already states,
	// in the shape a front end renders.
	ids := make([]string, 0, len(fire))
	eventIDs := make([]int64, 0, len(fire))
	for _, f := range fire {
		eventIDs = append(eventIDs, f.Event.ID)
		row := f.Job
		ids = append(ids, row.ID)
		b.WriteString(wakeSection(row.ID))
		b.WriteString(l.jobDelivery(&row))
	}
	b.WriteString("\n")
	if still := l.Jobs.StillRunning(); still > 0 {
		fmt.Fprintf(&b, "%d other job(s) still running: call jobs to list them or job_kill to stop one. \n", still)
		b.WriteString("Do not poll their logs - you will be told when each one ends.\n")
	} else {
		b.WriteString("Nothing else is running in this session.\n")
	}
	// A delivery is the harness reporting, never the human replying. That
	// distinction only exists now that a turn with no tool call can mean "I have a
	// question", and then it matters a lot: without this line the model reads a
	// job's exit as the answer to what it asked, and answers itself. The floor is
	// what the model itself declared (docs/polya-rewrite.md §5), so the harness can
	// say which of the two this is without parsing prose - the alternative is
	// oh-my-pi's ~120 lines of question-shaped regex (todo-tracker.ts:494), which
	// exists only because it self-continues.
	//
	// It lives here rather than in deliverOwed because three paths produce a wake
	// - the step boundary, the exit branch, and an interrupt handover - and a label
	// applied at one of them is a label missing from two.
	if l.LedgerFloor() == model.FloorHuman {
		b.WriteString("\n(This is the harness reporting work that finished. It is not an answer to " +
			"your question: the human still has the floor, so do not write as though you had been " +
			"replied to. Say what the report changes and stop, or set the floor back to `none` with " +
			"the ledger tool if the question no longer needs asking.)\n")
	}
	return []model.Message{{
		"role":    "user",
		"content": b.String(),
		// Marked as harness-authored, so the front ends show it as feedback
		// rather than something the human typed, and a resumed run can tell the
		// two apart without parsing prose.
		"extra": map[string]any{
			"interrupt_type":      model.KindJobUpdate,
			"job_updates":         len(fire),
			model.JobUpdateIDsKey: ids,
		},
	}}, eventIDs
}

// addCost records what a model call cost, under the same lock that guards the rest of
// the per-run state TemplateVars snapshots.
func (l *Loop) addCost(c float64) {
	l.mu.Lock()
	l.Cost += c
	l.mu.Unlock()
}

// SkillsSet is the catalog as most recently rescanned, for a front end that lists
// what is available. It reads the same guarded value the prompt does, so the menu
// and the model cannot be shown different sets.
func (l *Loop) SkillsSet() *skills.Set { return l.liveSkills() }

// LoadedSkills reports which of the advertised skills this conversation has
// engaged.
//
// It is derived from the transcript rather than counted as commands run, for the
// reasons the store is the source of truth everywhere else: a resumed session
// arrives with its history and no counters, and a count maintained beside the
// transcript is a second record that can disagree with the first. The commands are
// already in each tool row's extra, so this reads the same facts the cards show.
func (l *Loop) LoadedSkills() map[string]bool {
	set := l.liveSkills()
	if set.Empty() {
		return map[string]bool{}
	}
	var cmds []string
	for _, m := range l.Messages() {
		extra, ok := m["extra"].(map[string]any)
		if !ok {
			continue
		}
		if c, ok := extra["command"].(string); ok && c != "" {
			cmds = append(cmds, c)
		}
	}
	return set.Loaded(cmds)
}

// skillsCatalog is the system prompt's skill listing, and the empty string when there
// is nothing to list. It exists as one function so the prompt, the notice and any future
// `/skills` command all render from the same value — the drift between an advertised
// capability and an accepted one is the bug §5.6 was written about, and it is just as
// real for a skill the model was told about and cannot find.
func (l *Loop) skillsCatalog() string { return l.liveSkills().Catalog() }

// liveSkills is the rescanned set if there is one, and the configured set otherwise.
func (l *Loop) liveSkills() *skills.Set {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.skillsLive != nil {
		return l.skillsLive
	}
	return l.Skills
}

// skillsNotice reports skills that appeared, changed or disappeared since the catalog was
// put into the system prompt.
//
// It is a wake, not a feature: the prompt is rendered once per session and a resumed
// session replays the stored one, so a skill added after the fact cannot be added to the
// model's view by editing the prefix — that would cost the cache and break the
// resume-replays-stored rule. Appending a delta is the one move the append-only history
// allows, and because it lists only what changed and updates the diff base as it goes, an
// unchanged tree adds nothing at all (oh-my-pi solves the same bind the same way, §3.6).
func (l *Loop) skillsNotice() []model.Message {
	if l.Skills == nil {
		return nil
	}
	fresh := l.Skills.Rescan()
	l.mu.Lock()
	l.skillsLive = fresh
	l.mu.Unlock()
	if l.skillAdvertised == nil {
		// Run seeds this before the first boundary; a Loop driven any other way
		// would otherwise write into a nil map and panic inside the notice that
		// is meant to be the gentlest thing in the loop.
		l.skillAdvertised = map[string]skills.AdvertisedSkill{}
	}
	d := skills.Diff(l.skillAdvertised, fresh)
	if d.Empty() {
		return nil
	}
	// The names travel beside the notice so a card can say which skills moved without
	// quoting the delta at the human, exactly as a job update carries its ids (jobWake).
	names := make([]string, 0, len(d.Added)+len(d.Updated)+len(d.Removed))
	snapshot := map[string]skills.AdvertisedSkill{}
	for _, sk := range d.Added {
		adv := skills.AdvertisedSkill{Description: sk.Description, Path: sk.Path, Label: sk.Label()}
		l.skillAdvertised[sk.Name] = adv
		snapshot[sk.Name] = adv
		names = append(names, sk.Name)
	}
	for _, sk := range d.Updated {
		adv := skills.AdvertisedSkill{Description: sk.Description, Path: sk.Path, Label: sk.Label()}
		l.skillAdvertised[sk.Name] = adv
		snapshot[sk.Name] = adv
		names = append(names, sk.Name)
	}
	for _, n := range d.Removed {
		delete(l.skillAdvertised, n)
		names = append(names, n)
	}
	return []model.Message{{
		"role":    "user",
		"content": skills.Notice(d),
		// Harness-authored, like a job update: the front ends put it on the
		// feedback side, where it cannot be mistaken for something the human
		// typed, and a resumed run can tell the two apart without parsing prose.
		"extra": map[string]any{
			"interrupt_type":              model.KindSkillsUpdate,
			model.SkillsUpdateNamesKey:    names,
			model.SkillsUpdateSnapshotKey: snapshot,
		},
	}}
}

// advertisedBaseline rebuilds what the model has been shown out of the system prompt it is
// actually carrying.
//
// Reading the prompt rather than the disk is the point: on a resumed session the prompt in
// history was rendered by an earlier process, and seeding the diff base from today's disk
// would mean a skill added while mini was closed never gets announced. A prompt with no
// catalog block — a session that had no skills when it started, or one older than this
// feature means the model was shown *nothing*, so the base is empty and the next
// boundary announces everything. Seeding it from the current scan — what this
// function first did — is the inverse of the truth: it declares every skill already
// known, which is exactly how a session resumed from before the feature landed sits
// forever with skills on disk and no catalog in its context. That case is not
// hypothetical; it is every long conversation on the day this ships, and it is
// invisible from the outside.
func (l *Loop) advertisedBaseline() map[string]skills.AdvertisedSkill {
	base := map[string]skills.AdvertisedSkill{}
	seenSystem := false
	for _, m := range l.messages {
		role, _ := m["role"].(string)
		switch role {
		case "system":
			if seenSystem {
				continue // only the prompt the session actually started with
			}
			seenSystem = true
			content, _ := m["content"].(string)
			if found, ok := parseAdvertisedSkills(content); ok {
				for k, v := range found {
					base[k] = v
				}
			}
		case "user":
			// A notice already in the history was shown to the model, and on the
			// next resume the prompt alone cannot say so. Without this the diff
			// base is rebuilt from a prompt that predates the catalog, every
			// skill on disk reads as brand new, and the same "Now available"
			// block is appended once per resume, forever.
			extra, _ := m["extra"].(map[string]any)
			kind, _ := extra["interrupt_type"].(string)
			if kind != model.KindSkillsUpdate {
				continue
			}
			for k, v := range announcedSkills(extra[model.SkillsUpdateSnapshotKey]) {
				base[k] = v
			}
		}
	}
	return base
}

// announcedSkills reads a notice's snapshot back out of message extra, which arrives as
// map[string]string inside the process and as map[string]any once it has been through the
// store's JSON. A missing or malformed snapshot reads as nothing announced, so the worst
// case is the redundant notice this replaces.
func announcedSkills(v any) map[string]skills.AdvertisedSkill {
	switch m := v.(type) {
	case map[string]skills.AdvertisedSkill:
		return m
	case map[string]any:
		out := make(map[string]skills.AdvertisedSkill, len(m))
		for k, val := range m {
			switch rec := val.(type) {
			case skills.AdvertisedSkill:
				out[k] = rec
			case map[string]any:
				desc, _ := rec["Description"].(string)
				path, _ := rec["Path"].(string)
				label, _ := rec["Label"].(string)
				out[k] = skills.AdvertisedSkill{Description: desc, Path: path, Label: label}
			}
		}
		return out
	}
	return nil
}

// PromptVersion is the revision of the shipped system prompt. Bump it by one in the
// same commit that changes what the loop tells the model, and nothing else.
//
// It exists because of a tension §12.5 names and the plan had not accounted for. A
// resumed session replays the system prompt stored on its row, deliberately: the
// database is the source of truth for a conversation already in progress, so that
// changing the shipped skill set, or editing a config tier, cannot quietly change what
// an ongoing session believes it is doing. That is right for configuration: a
// session keeps the prompt it started with, however old the text has become.
//
// So the two are separated by a number a human increments. The revision is a record
// of which shipped text a session began under, not a trigger to rewrite that
// conversation: step 13's re-injection was removed, and prompt_version_test.go
// asserts a resumed session keeps its system prompt forever.
//
// The bump is enforced rather than remembered. agent/prompt_version_test.go pins a digest of
// the shipped template beside this constant and fails when the template moves without
// the constant moving with it, which is the same lesson extraction already learned the
// hard way: a fingerprint over content alone stays current for the wrong reason, and
// every install made by the old build keeps its old result forever.
const PromptVersion = 11

// instructionSteer is the short note that re-issues, on a resumed session, the guidance
// its system prompt already carries: go read the repository's instruction files yourself.
//
// It exists because a resumed conversation's system prompt is frozen at whatever revision
// it started under, and that is correct and stays that way - the prompt is the cache
// prefix, and mini does not rewrite a session's operating instructions under it. What
// genuinely can go stale across a resume is not the rules but the *pointer*: the files it
// was told about may have appeared, moved or changed since. So the harness re-points
// rather than re-pasting, and the model reads the current text through its own tool, which
// is also the only way it sees content that changed mid-session.
//
// A resumed session is the one moment this is worth a message. Mid-session the steer is in
// the prompt already, and repeating it every turn would be the noise 4950cee exists to
// prevent.
func (l *Loop) instructionSteer() (model.Message, bool) {
	if l.resumed == nil {
		return model.Message{}, false
	}
	list := l.Instructions.List()
	if list == "" {
		return model.Message{}, false
	}
	return model.Message{
		"role": "user",
		"content": "Reminder for this resumed session: your operating instructions are " +
			"unchanged from the ones you started with, but the repository's own instruction " +
			"files may have changed since. Read the ones relevant to this turn before you " +
			"act, with the `read` tool:\n\n" + list,
		"extra": map[string]any{"interrupt_type": model.KindInstructionUpdate},
	}, true
}

// stampPromptVersion records the revision a brand-new session just rendered, so the
// next resume of it is a comparison and not a surprise. Best-effort by design: a run
// with nowhere to write still has the right prompt for its own lifetime, and failing
// a conversation because its row could not be annotated trades a certain break for an
// uncertain one.
func (l *Loop) stampPromptVersion() {
	if l.Sess == nil {
		return
	}
	if err := l.Sess.SetPromptVersion(PromptVersion); err != nil {
		l.logger().Error("could not stamp the prompt revision; this session will be told it again on resume", "err", err)
	}
}

// parseAdvertisedSkills reads the name/description pairs out of an
// <available_skills> block. It is deliberately small and forgiving: an unparseable block
// reports "not found" and the caller treats the baseline as the current scan, so the
// worst case is one redundant notice rather than a wrong catalog.
func parseAdvertisedSkills(prompt string) (map[string]skills.AdvertisedSkill, bool) {
	start := strings.Index(prompt, "<available_skills>")
	if start < 0 {
		return nil, false
	}
	rest := prompt[start:]
	end := strings.Index(rest, "</available_skills>")
	if end < 0 {
		return nil, false
	}
	out := map[string]skills.AdvertisedSkill{}
	for _, chunk := range strings.Split(rest[:end], "<skill>") {
		name, hasName := taggedField(chunk, "name")
		if !hasName {
			continue
		}
		desc, _ := taggedField(chunk, "description")
		path, _ := taggedField(chunk, "location")
		label, _ := taggedField(chunk, "origin")
		out[name] = skills.AdvertisedSkill{Description: desc, Path: path, Label: label}
	}
	return out, true
}

// taggedField reads one <tag>value</tag> and unescapes it, since the catalog escapes the
// fields it prints.
func taggedField(chunk, tag string) (string, bool) {
	open, close := "<"+tag+">", "</"+tag+">"
	i := strings.Index(chunk, open)
	if i < 0 {
		return "", false
	}
	rest := chunk[i+len(open):]
	j := strings.Index(rest, close)
	if j < 0 {
		return "", false
	}
	return strings.TrimSpace(html.UnescapeString(rest[:j])), true
}

// jobDelivery is one ended job's half of a wake: the record of an ending that
// happened while the model was busy elsewhere, and nothing else. It carries the
// facts that decide the next move - which job, how it ended, how long it ran,
// where its bytes are, and how many of them there are - and then the guidance
// for reading the file itself.
//
// It does not carry the output. An earlier version inlined a subagent's report
// body up to the observation window, on the argument that making the parent pay
// a turn to fetch the answer handed back the cost the child was meant to save.
// That reasoning held only while a wake was a one-job event. A boundary now
// reports the whole pending set at once, so applying it eight times over turns
// the design's cheapest message into eight bodies, competes with the live
// transcript for the context window, and spends it on jobs the model may not
// care about - and the one kind it never applied to, a bash job, was already
// just a pointer. So the delivery is uniform: a pointer for every kind, with the
// counts that make reading it a decision instead of a guess. "142 lines, 9 KB"
// says the whole thing fits in one read; "410 thousand lines, 900 MB" says do not
// read this, grep it. The body is not lost, only moved to the one place that can
// hold all of it: the file, at the path in the record.
//
// It returns a string rather than writing into a builder, because a delivery is
// now a unit that gets concatenated - see jobWake - and a function with a
// builder in its signature cannot be joined to anything. A monitor firing will
// want the same record for the same reason, which is why it is a function at all
// and not a few lines inside the wake.
func (l *Loop) jobDelivery(j *session.JobRow) string {
	var b strings.Builder
	fmt.Fprintf(&b, "job %s ended: %s after %s", j.ID, j.State, jobAge(*j))
	switch {
	case j.ExitCode != nil && *j.ExitCode != 0:
		fmt.Fprintf(&b, " (exit %d)", *j.ExitCode)
	case j.ExitCode != nil:
		b.WriteString(" (exit 0)")
	case j.State == session.JobKilled:
		b.WriteString(" (killed; no exit code - the run was interrupted, not finished)")
	}
	if j.ExitReason != "" && j.ExitReason != "killed on request" {
		fmt.Fprintf(&b, "\n  reason=%s", oneLine(j.ExitReason, 120))
	}
	if j.Label != "" {
		fmt.Fprintf(&b, "\n  label=%s", j.Label)
	}
	if j.Command != "" {
		fmt.Fprintf(&b, "\n  cmd=%s", oneLine(j.Command, 200))
	}
	info := jobOutputStat(j.OutputPath)
	fmt.Fprintf(&b, "\n  out=%s", j.OutputPath)
	if !info.Exists {
		b.WriteString("  (no file at that path: the job ended before writing anything)")
	} else {
		fmt.Fprintf(&b, "  (%s)", info.String())
	}
	fmt.Fprintf(&b, "\n%s\n", l.jobReadGuidance(j, info))
	return b.String()
}

// jobOutputInfo is what a job's output file amounts to. Bytes and lines are
// exact as far as the scan got - Short says when it did not - and Age is the
// file's own, so an empty log, a stalled one, and a finished one are three
// different answers rather than one path and a hope.
type jobOutputInfo struct {
	Exists bool
	Lines  int64
	Bytes  int64
	Age    string
	Short  error
}

func (i jobOutputInfo) String() string {
	if !i.Exists {
		return "no output file"
	}
	s := fmt.Sprintf("%s, %s, last write %s", countOf(i.Lines, "line"), countOf(i.Bytes, "byte"), i.Age)
	if i.Short != nil {
		s += fmt.Sprintf(", counts stop here: %v", i.Short)
	}
	return s
}

// jobOutputStat counts a job's output bytes and lines.
//
// Only a delivery calls it, and that is the whole reason it exists next to
// jobFileStat rather than replacing it: the listing runs over every row in the
// registry, where a line count would be a full scan per job over logs that are
// routinely hundreds of megabytes, and jobFileStat's comment says so. A wake
// counts at most wakeLimit files, and it counts them because the model is about
// to decide whether to read them - which is exactly when the line count stops
// being a luxury and becomes the answer to the question being asked.
//
// The scan is streaming over a fixed buffer, so no file is ever held in memory
// and the cost is one pass of disk bandwidth. Lines counts newline-terminated
// lines plus a final partial one, so a report that does not end in a newline
// still reports the line it has; that can be one above what `wc -l` says, and
// the figure is meant to size a read, not to agree with a shell builtin.
//
// A read that fails halfway reports what was confirmed and names the error in
// Short rather than passing off a truncated scan as a complete count.
func jobOutputStat(path string) jobOutputInfo {
	var info jobOutputInfo
	if path == "" {
		return info
	}
	f, err := os.Open(path)
	if err != nil {
		return info
	}
	defer f.Close()
	info.Exists = true
	if st, err := f.Stat(); err == nil {
		info.Age = time.Since(st.ModTime()).Truncate(time.Second).String()
	} else {
		info.Age = "unknown"
	}
	const chunk = 256 << 10
	buf := make([]byte, chunk)
	var last byte
	for {
		n, err := f.Read(buf)
		if n > 0 {
			info.Bytes += int64(n)
			info.Lines += int64(bytes.Count(buf[:n], jobNewline))
			last = buf[n-1]
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				info.Short = err
			}
			break
		}
	}
	if info.Bytes > 0 && last != '\n' {
		info.Lines++
	}
	return info
}

var jobNewline = []byte{'\n'}

// jobReadGuidance is the "so how do I look at this" line, and it is why the
// counts are in the record at all: with no body inline, the guidance is the only
// way in, so it has to be actionable without a guess beforehand.
//
// Two things vary, both from what the file is. A build log ends with its answer,
// so it is tailed; a subagent's report leads with it, so it is headed - the
// excerpt rule the inline body used to apply on the model's behalf now shapes the
// command instead of costing a message. And a file small enough for one read is
// called what it is, because instructing the model to tail twelve lines is worse
// than telling it the whole output is right there.
func (l *Loop) jobReadGuidance(j *session.JobRow, info jobOutputInfo) string {
	if !info.Exists {
		return "  nothing to read yet: there is no output file at that path."
	}
	if info.Bytes == 0 && info.Short == nil {
		return fmt.Sprintf("  the job wrote nothing: %s is empty.", j.OutputPath)
	}
	if info.Short != nil {
		// The counts are what the scan confirmed before it failed, so the one
		// thing the guidance must not do is promise a clean read of a file the
		// harness could not count. The model can still try; it should know the
		// size figures came with an asterisk.
		return fmt.Sprintf("  the output could not be counted (%v) - read it with: %s",
			info.Short, l.readCommand(j.OutputPath, true))
	}
	if info.Lines <= model.MaxViewLines && info.Bytes <= model.MaxViewChars {
		// Small enough that the default call is the whole file, so it is worth
		// saying: a model that knows the answer is complete stops paging.
		return fmt.Sprintf("  read it with: %s   (the whole output is %s, so one read holds it all)",
			l.readCommand(j.OutputPath, false), countOf(info.Lines, "line"))
	}
	// A report leads with its answer; a log ends with it.
	tail := j.Kind != session.KindSubagent
	end := "last"
	if !tail {
		end = "first"
	}
	return fmt.Sprintf("  read it with: %s   (or grep -n PATTERN %s for the %s %d lines)",
		l.readCommand(j.OutputPath, tail), j.OutputPath, end, model.MaxViewLines)
}

// wakeSection is the seam between two delivered jobs in one message. A boundary
// reports the whole pending set, and a concatenation without seams reads as one
// long job that mentions several ids, so each section is introduced by a rule
// naming the job it opens. Naming it twice - in the separator and again in the
// first line of the record - is deliberate: a section quoted back, or clipped by
// a front end, still says which job it belongs to.
func wakeSection(id string) string {
	return "\n" + strings.Repeat("-", 20) + " job " + id + " " + strings.Repeat("-", 20) + "\n"
}

// lastJobSummary picks out the most recent ended job for the "nothing is
// running" answer, so a model that waited after its job finished learns the
// difference between "already done" and "never started".
func lastJobSummary(list []session.JobRow) (id, ago string) {
	if len(list) == 0 {
		return "-", "unknown"
	}
	first := list[0]
	ago = jobAge(first)
	return first.ID, ago
}

func jobStateOf(list []session.JobRow) string {
	if len(list) == 0 {
		return "none"
	}
	return list[0].State
}

// jobWhy is the answer to "why is this still here". For a live run the manager
// knows whether the model backgrounded it or it outran its budget; for one that
// has already ended, or an orphan from before a restart, the row's own reason is
// all that survives, and the difference is worth having in the listing rather
// than inferred.
func jobWhy(l *Loop, j session.JobRow) string {
	if run, err := l.Jobs.Get(j.ID); err == nil {
		if r := run.Reason(); r != "" {
			return r
		}
	}
	return j.ExitReason
}

// jobAge is how long the run has been around, ending at its end time.
func jobAge(j session.JobRow) string {
	end := j.StartedAt
	if j.EndedAt != nil {
		end = *j.EndedAt
	}
	d := time.Duration(end-j.StartedAt) * time.Millisecond
	if d < 0 {
		d = 0
	}
	return d.Truncate(100 * time.Millisecond).String()
}

// jobFileStat reports a job log's size and how long since its last write, which
// is the cheap version of the stall question: a running job that has not written
// in twenty minutes is worth looking at, and nothing here needs to read the file
// to say so. Line counts are deliberately not reported - that would be a full
// scan per listing over logs that are routinely hundreds of megabytes, and
// `wc -l` on the path is exact and local to the one job being asked about.
func jobFileStat(path string) (size, age string, ok bool) {
	st, err := os.Stat(path)
	if err != nil {
		return "", "", false
	}
	return humanBytes(st.Size()), time.Since(st.ModTime()).Truncate(time.Second).String(), true
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// countOf renders a count with its unit and its plural, because a record that
// says "1 lines" on the first job of a batch is the kind of detail that makes a
// model wonder whether the number is trustworthy.
func countOf(n int64, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// oneLine keeps a multi-line command from breaking the listing's shape.
func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "..."
	}
	return s
}

func noRegistryResult() env.Result {
	return env.Result{
		ReturnCode:    -1,
		ExceptionInfo: "this run has no job registry: restart mini with sessions enabled",
		Extra:         map[string]any{"exception_type": "JobsUnavailable"},
	}
}

// budget is the foreground wait, honouring whatever the configuration set for
// the environment: a user who raised environment.timeout to two minutes expects
// long commands to be *waited on* for two minutes, and promoting them at 30
// seconds anyway would make that setting lie in a new and more confusing way.
func (l *Loop) budget() time.Duration {
	if l.CommandBudget > 0 {
		return l.CommandBudget
	}
	return env.DefaultTimeout
}

// handoff detaches a run and composes what the model reads instead of output:
// the job id, the path its bytes are accumulating at, and a recipe that fits the
// observation window - so the first read of a job log cannot waste a turn on a
// re-truncation.
func (l *Loop) handoff(run *job.Run, action model.Action, why string) (env.Result, bool, error) {
	if _, err := l.Jobs.Detach(run, why); err != nil {
		// The run has already burned its whole foreground wait to get here -
		// that is the only reason a handoff on this path happens - so a
		// bookkeeping failure must not destroy it. Manager.Start kills for
		// exactly the opposite reason: nothing had run yet. Here the work is
		// real, its bytes are on disk, and the process is already in its own
		// group, so the honest answer is to say out loud that the job is
		// untracked and let the human and the model decide. KillAll at session
		// close still reaps it, so this leaks nothing that outlives the run.
		l.logger().Error("jobs: could not register a promoted run; leaving it burning and untracked",
			"id", run.ID(), "err", err)
		// The flag says who owns the result file, not whether a row exists:
		// phase 3 must leave the file open for a run that is still writing,
		// even when that run has no row and no one but the human can stop it.
		return untrackedObservation(run, err), true, nil
	}
	path := run.OutputPath()
	var b strings.Builder
	fmt.Fprintf(&b, "%s as job %s and is still running in its own process group.\n", why, run.ID())
	fmt.Fprintf(&b, "output is appended to %s\n", path)
	fmt.Fprintf(&b, "read it with: %s   (or grep -n PATTERN %s; prefer narrowing to searching)\n",
		l.readCommand(path, true), path)
	fmt.Fprintf(&b, "the job keeps running when this turn ends, and is killed when the session closes.\n")
	if action.Background {
		b.WriteString("do not wait on it: continue, and it will be here when you look.")
	} else {
		b.WriteString("This is not a timeout - nothing was killed and the command does not need re-running.")
	}
	// No OutputPath or OutputBytes on the result: the observation template only
	// offers a spill pointer when the call's file was measured, and a file that
	// is still growing has no final size to name. Pending, not returncode 0:
	// the command has not finished, and a 0 here is what made a handed-off call
	// look like a succeeded one in every front end that reads it.
	return env.Result{Pending: true, View: b.String(),
		Extra: map[string]any{"job_id": run.ID(), "job_output_path": path}}, true, nil
}

// refusedObservation is a job the registry would not start. It comes back as an
// observation rather than an error so a model that receives it as a crash still
// learns something it can act on.

// untrackedObservation is a run that is burning and has no row: it cannot be
// listed, woken, or stopped through the registry, so the note says that plainly,
// names the output path that does exist, and leaves the decision with the reader
// rather than quietly killing forty seconds of someone's build.
func untrackedObservation(run *job.Run, err error) env.Result {
	return env.Result{
		// Pending, not a return code: the process is running and has no
		// outcome, and a -1 here would read as a crash that never happened.
		Pending: true,
		View: fmt.Sprintf(
			"The command was promoted out of the foreground and is still running, but the registry could not open a row for it, so `jobs` will not list it and its ending will not be reported.\n"+
				"id: %s\noutput is appended to %s\n"+
				"It will be killed when the session closes. Stop it now with job_kill id %s if you do not want it to keep running.\nstore said: %v",
			run.ID(), run.OutputPath(), run.ID(), err),
		ExceptionInfo: err.Error(),
		Extra:         map[string]any{"exception_type": "JobUntracked", "job_id": run.ID(), "job_output_path": run.OutputPath()},
	}
}
func refusedObservation(err error) env.Result {
	return env.Result{
		ReturnCode:    -1,
		ExceptionInfo: err.Error(),
		Extra:         map[string]any{"exception_type": "JobRefused"},
	}
}

// QueueMessage appends a user message to the history before the next model
// call. This is the GUI's steering input: the user can always type, even while
// a command is running, and nothing races with the agent goroutine.
func (l *Loop) QueueMessage(m model.Message) {
	// Durable when the session has a store. This used to be a slice append only,
	// which meant the human's words died with the process: a message typed while
	// a long command ran was drawn as a waiting card and recorded nowhere, and a
	// session resumed after a quit showed no gap because there was nothing there
	// to be missing. A job firing has always been a row for exactly this reason
	// (session/job_events), so a steering line becomes one too.
	stored := false
	if l.Sess != nil {
		if _, err := l.Sess.QueuePendingMessage(m, pendingSupersede(m)); err != nil {
			l.logger().Error("queue: could not store the pending message; it lives only in this process",
				"err", err)
		} else {
			stored = true
		}
	}
	if !stored {
		// The fallback is the old behaviour, chosen deliberately over dropping the
		// text: losing a human's steering message is the bug this table exists to
		// fix, so an undurable queue beats no queue. The log says so, because a
		// message that survives only until the window closes is worth knowing about.
		l.mu.Lock()
		l.queued = append(l.queued, m)
		l.mu.Unlock()
	}
	// A human who has typed has moved, so a declared wait on them is over before
	// the message is announced - a front end repainting on the notice must not read
	// the floor it just made stale. Harness rows (goal notices, job updates) take
	// the other branch and leave the map alone.
	if model.TypedByHuman(m) {
		l.ClearHumanFloor()
	}
	// Queued first, then announced: a front end that reads the queue while
	// handling the notice must never find a card with no message behind it.
	if n, ok := l.Hooks.(QueueNotifier); ok {
		n.OnMessageQueued(m)
	}
}

// pendingWakeLimit bounds one drain. It is a message-size guard and not a limit on
// work: undelivered rows stay in the table and the next boundary takes the rest,
// which is wakeLimit's rule for firings applied to a different queue.
const pendingWakeLimit = 64

// QueuedMessages peeks at what the model has not been told yet, claiming nothing.
//
// The window rebuilds its waiting region from this. The queue is durable now, so a
// session reopened in a new process still owes the same messages, and a transcript
// that showed nothing would read as though the human's words had been dropped -
// when in fact the next boundary delivers them. Peeking rather than draining is
// the whole contract: reading for display must not retire a debt.
func (l *Loop) QueuedMessages() []model.Message {
	l.mu.Lock()
	out := append([]model.Message(nil), l.queued...)
	l.mu.Unlock()
	if l.Sess == nil {
		return out
	}
	rows, _, err := l.Sess.PendingMessages(pendingWakeLimit)
	if err != nil {
		// A queue that cannot be read shows what it can: the in-memory half, and
		// the log. The rows are untouched, so nothing is lost by not seeing them.
		l.logger().Error("queue: could not read the pending messages for the transcript", "err", err)
		return out
	}
	return append(out, rows...)
}

// pendingSupersede names the queue group a message replaces instead of queueing
// behind. Only the goal notice has one: it says nothing but "the destination
// changed", and the map already holds the latest words, so two edits inside one
// turn are one notice. A human's two steering lines are two things to read.
func pendingSupersede(m model.Message) string {
	extra, _ := m["extra"].(map[string]any)
	if kind, _ := extra["interrupt_type"].(string); kind == model.KindGoalUpdate {
		return "goal"
	}
	return ""
}

// takeQueued returns everything the model is owed, oldest first, plus the row ids
// behind the durable half. In-memory rows (a loop with no store, or one whose
// store write failed) come first: they were typed first.
func (l *Loop) takeQueued() ([]model.Message, []int64) {
	l.mu.Lock()
	mem := l.queued
	l.queued = nil
	l.mu.Unlock()
	if l.Sess == nil {
		return mem, nil
	}
	rows, ids, err := l.Sess.PendingMessages(pendingWakeLimit)
	if err != nil {
		// Nothing is claimed, so the rows are still owed on the next boundary: a
		// queue that cannot be read must not end the run. Same rule as jobWake.
		l.logger().Error("queue: could not read the pending messages", "err", err)
		return mem, nil
	}
	return append(mem, rows...), ids
}

// deliverQueued hands the model everything it is owed and only then retires the
// rows. The order is the point: claiming first and recording second loses a
// human's words to a crash in between, while recording first and claiming second
// costs at worst a repeated line. For text somebody typed, replay is the cheap
// direction to fail.
func (l *Loop) deliverQueued() {
	msgs, ids := l.takeQueued()
	if len(msgs) == 0 {
		return
	}
	l.addMessages(msgs...)
	if len(ids) == 0 {
		return
	}
	if err := l.Sess.MarkPendingDelivered(ids); err != nil {
		l.logger().Error("queue: delivered but could not claim; the next run may repeat it", "err", err)
	}
}

// refusedObservations unwraps the results a hook that stopped a batch supplied
// with its interruption. It is a function rather than a field read at the call
// site because the hook hands back an error, and the interesting half of it is
// buried in that error's payload.
func refusedObservations(err error) []env.Result {
	var in *model.Interrupt
	if errors.As(err, &in) {
		return in.Observations
	}
	return nil
}

// Messages returns a copy of the transcript, safe to read from any goroutine.
//
// It copies rather than handing back the slice because the loop appends to the
// original on its own goroutine: an aliased read would be a race on the header
// at best and on the array behind it at worst. Callers that walk the history are
// already O(n) over it, so the copy costs what the walk costs and buys the one
// guarantee the exported field never had.
func (l *Loop) Messages() []model.Message {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]model.Message, len(l.messages))
	copy(out, l.messages)
	return out
}

// setHistory replaces the transcript under the same lock Messages() takes. It is
// for the two moments that legitimately rebuild the whole history - a fresh Run
// starting empty and a resume seeding itself from the store - and not for
// appending: use addMessages for that, or the recorder and the hooks get skipped.
func (l *Loop) setHistory(msgs []model.Message) {
	l.mu.Lock()
	l.messages = msgs
	l.mu.Unlock()
}

// Snapshot is the immutable view of the loop's progress that a UI may read from
// another goroutine. Reading Loop.messages / NCalls / Cost directly races with
// the agent goroutine, so the loop publishes this at every safe point instead.
type Snapshot struct {
	Calls int
	// Cost is the run to date, and CostIn/CostOut are its priced halves. They
	// are accumulated rather than read off the last reply so that everything in
	// this group means the same thing: a footer that shows "step 4" and "$0.28"
	// as totals and a token figure from one call is a list of three numbers in
	// two different tenses, which is exactly how the old ModelTokens read as the
	// sum of the cards above it.
	Cost    float64
	CostIn  float64
	CostOut float64
	// TokensIn is what the run made the model read: each call's prompt minus the
	// prefix that call served from KV cache (model.UncachedPromptTokens), summed.
	// prompt_tokens itself cannot be summed and called input - every call re-sends
	// the whole projected context, so across a 40-step loop that total is about
	// twenty times the ctx figure beside it - but the uncached suffix of each call
	// is genuinely additive, and it is the same count cost_in is priced on. So the
	// money and the token total in this group are two views of one quantity, and a
	// card's per-step "in:" is one term of it.
	TokensIn int
	// TokensOut is what the model wrote across the run.
	TokensOut int
	// ModelTokPerSec is the last call's generation speed. Instantaneous by
	// nature, unlike the totals above, and labelled tok/s so it cannot be read
	// as one.
	ModelTokPerSec float64
	// CtxTokens estimates the projected context at the last model call, the
	// number behind the footer's ctx% and the compaction trigger.
	CtxTokens int
	// CtxReported says whether a server-reported usage figure anchors CtxTokens
	// at all. It is a statement about the anchor, not a promise that every token
	// in the number was counted: whatever is appended after the newest reported
	// reply is always estimated on top of it, which is why the footer tilts the
	// figure ("ctx ~9k") only when there is no anchor beneath it at all. Marking
	// the estimated tail would put a tilde on nearly every step of a tool loop -
	// a reply is always followed by the observations it produced - and a mark
	// that is always on says nothing by the third turn.
	CtxReported bool
}

func (l *Loop) publish() {
	l.mu.Lock()
	l.snap = l.pending
	l.mu.Unlock()
	if l.Recorder != nil {
		// A killed run still has spend/call counters to resume from.
		if err := l.Recorder.RecordProgress(l.Cost, l.NCalls); err != nil {
			l.logger().Error("session store: could not record progress", "err", err)
		}
	}
}

// Snapshot returns the most recently published progress view.
func (l *Loop) Snapshot() Snapshot {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.snap
}

// Running reports whether a Run is in progress. The GUI uses it to decide
// whether esc cancels the turn or closes a dialog.
func (l *Loop) Running() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running
}

// InTurn reports whether a step is executing: the model call, or the actions it
// asked for. It is the same fact the esc key acts on - CancelTurn cancels exactly
// this handle, and Run clears it the moment the step returns - so it is not a new
// notion of busyness with a second chance to drift.
//
// What it distinguishes is a loop that is *working* from one that is merely still
// inside Run: a loop parked at a step boundary holding for /resume, or parked on a
// prompt waiting for a human, has no turn in flight, and nothing is cut short by
// leaving it.
func (l *Loop) InTurn() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.cancelTurn != nil
}

// CancelTurn aborts the command that is running right now, the way Ctrl+C
// interrupts a step in Python: the interruption message lands in the history
// and the loop goes on. A cancelled parent context ends the whole run instead.
func (l *Loop) CancelTurn() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cancelTurn != nil {
		l.cancelTurn()
	}
}

// Pause holds this session at its next step boundary. Nothing already in flight
// is disturbed: the turn finishes, its observations land, and the loop waits
// before the next model call. This is §5.7's other remedy beside kill - a
// background session that should stop taking gate slots without losing its
// transcript, its jobs or its place in the conversation.
func (l *Loop) Pause() {
	l.pauseMu.Lock()
	defer l.pauseMu.Unlock()
	if l.paused == nil {
		l.paused = make(chan struct{})
		l.logger().Info("session paused; it stops at its next step boundary")
	}
}

// Unpause releases a held session, which carries on at the step it had reached. A
// session that was never paused is untouched, so the control is idempotent and a
// release that raced a pause cannot close somebody else's channel.
func (l *Loop) Unpause() {
	l.pauseMu.Lock()
	defer l.pauseMu.Unlock()
	if l.paused != nil {
		close(l.paused)
		l.paused = nil
		l.logger().Info("session resumed")
	}
}

// Paused reports whether the session is being held, including the window between
// asking and actually stopping at the boundary.
func (l *Loop) Paused() bool {
	l.pauseMu.Lock()
	defer l.pauseMu.Unlock()
	return l.paused != nil
}

// waitUnpaused parks at a step boundary until the session is released or the run
// ends. Cancellation wins: a held session must be escapable by the same esc that
// ends any other turn, or pause becomes a way to make a run unkillable.
func (l *Loop) waitUnpaused(ctx context.Context) error {
	l.pauseMu.Lock()
	release := l.paused
	l.pauseMu.Unlock()
	if release == nil {
		return nil
	}
	select {
	case <-release:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l *Loop) setCancelTurn(cancel context.CancelFunc) {
	l.mu.Lock()
	l.cancelTurn = cancel
	l.mu.Unlock()
}

// SpawnRequest is one subagent as the model asked for it. Name is the
// human-facing label and Prompt the whole task, because a subagent starts with
// no context at all (docs/parallel-sessions.md §5, ruling 1).
type SpawnRequest struct {
	Name   string
	Prompt string
	// Workdir is the child's working directory. Empty means the parent's;
	// project, config and skills are the parent's either way.
	Workdir string
}

// SpawnReply is what the tool call returns immediately: the job the spawner can
// already list, kill and send to. The report is not here - it arrives later, at
// a step boundary, like any other background result (§5.10).
type SpawnReply struct {
	JobID      string
	OutputPath string
	Name       string
}

// Spawner is the host's side of the subagent tools. The loop calls it from the
// agent goroutine only, exactly like the rest of the seams.
type Spawner interface {
	// Spawn opens the child session, registers it as a job of this session, and
	// returns as soon as it is running.
	Spawn(ctx context.Context, req SpawnRequest) (SpawnReply, error)
	// Send delivers text to one of this session's agent jobs: a user message at
	// the next boundary if it is running, a resume-and-deliver if it has stopped
	// (§9.3). A job of any other kind is refused.
	Send(ctx context.Context, jobID, text string) error
}

// ErrRunInProgress is what Run returns when the loop is already driving a
// conversation. It names the alternative because the caller who hits it almost
// always wanted the alternative: to say something to a running session.
var ErrRunInProgress = errors.New("agent: a run is already in progress on this session; use QueueMessage to speak to it")

// beginRun claims the loop for one run, reporting whether it was free. The test
// and the set are one critical section - checking Running() and then setting it
// is the race, not a narrower version of it.
func (l *Loop) beginRun() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.running {
		return false
	}
	l.running = true
	return true
}

// tools is the advertised set, defaulting to the top-level one so a Loop built
// by hand - every test, and any future caller that did not think about kinds -
// renders the prompt it always has.
func (l *Loop) tools() model.ToolSet {
	if len(l.Tools) > 0 {
		return l.Tools
	}
	return model.TopLevelTools()
}

func (l *Loop) logger() *slog.Logger {
	if l.Logger != nil {
		return l.Logger
	}
	return slog.Default()
}

// TemplateVars merges the config dump, the environment's variables, the
// model's variables, the run statistics and the run kwargs, in that precedence
// order (agents/default.py:get_template_vars).
func (l *Loop) TemplateVars(kwargs ...map[string]any) map[string]any {
	// The per-run fields are written by Run and by step on the agent goroutine,
	// and read here by callers on other goroutines (the GUI's prompt preview,
	// and host/spawn.go for a child that is already running). Snapshotting them
	// under the transcript lock is what makes that legal; the race was latent
	// until the skills catalog shifted the timing enough for `go test -race` to
	// catch the parent reading a running child's start time (2026-11-21).
	l.mu.Lock()
	start, extra, calls, cost := l.start, l.extraVars, l.NCalls, l.Cost
	l.mu.Unlock()

	vars := config.Merge(
		l.Cfg.Dump(),
		l.Env.TemplateVars(),
		l.Model.TemplateVars(),
		map[string]any{
			"n_model_calls":   calls,
			"model_cost":      cost,
			"elapsed_seconds": int(time.Since(start).Seconds()),
			"total_tokens":    0,
			// The observation window, handed to the prompts. Both the system
			// prompt and the observation template state how much of a command's
			// output the model can ever see, and a number written down twice is
			// a number that drifts: the shipped example advertised reading 200
			// lines through a 100-line window, which guarantees the re-read
			// comes back truncated again. Interpolate the consts instead.
			"view_lines": model.MaxViewLines,
			"view_chars": model.MaxViewChars,
			// The tools, generated from the one set rather than written again.
			// `subagent` is derived from the absence of the spawn tool rather
			// than stored beside it, so the two cannot disagree: visibility is
			// the mechanism, and this makes it the same fact in three places.
			"tool_list": l.tools().Listing(),
			// The skills catalog, from the same one value the /skills listing
			// reads, so the two cannot drift (§5.6's discipline applied to a
			// second capability).
			//
			// It is never empty: with nothing loaded it says so, which lets the
			// Skills section of the prompt be unconditional. The alternative -
			// an `if .skill_list` that drops the whole section - meant a session
			// that gained a skill mid-run had already been told nothing about
			// how to use one, and it left the section's existence depending on a
			// directory scan. Absence is now a stated value rather than a
			// missing key.
			"skill_list": skills.Listing(l.skillsCatalog()),
			// Supplied unconditionally, empty when there is nothing: the template renders under
			// missingkey=error, so an absent key fails the whole prompt at startup.
			"instruction_files":   l.Instructions.List(),
			"global_memory_block": l.GlobalMemory.Block(),
			"memory_block":        l.Memory.Block(),
			// An empty memory still teaches the write path. CaptureBlock is nil-safe
			// and empty when there is no root, the same stated-absence contract as
			// skill_list; a fresh session is not left guessing where a lesson goes.
			"global_capture_block": l.GlobalMemory.CaptureBlock(),
			"capture_block":        l.Memory.CaptureBlock(),
			"learned_roots_line":   learnedRootsLine(l.LearnedRoots),
			// No has_jobs gate: `bash` promotes a command that outlives its
			// timeout into a job, so the job tools are a consequence of the shell
			// rather than an optional capability a session might lack. Gating the
			// prose would leave a model that had just backgrounded something with
			// no instruction about it. `agent` is the only gated tool.
			"has_agent": l.tools().Has(model.ToolAgent),
			"asker":     l.Origin,
			"subagent":  !l.tools().Has(model.ToolAgent),
		},
		extra,
	)
	for _, kw := range kwargs {
		vars = config.Merge(vars, kw)
	}
	return vars
}

// learnedRootsLine names the two directories a session may write skills into. The
// host supplies them on the Loop, so the prompt cannot disagree with the scan; a
// hand-built loop gets a prose fallback rather than empty backticks.
func learnedRootsLine(roots skills.Learned) string {
	var parts []string
	if roots.StateDir != "" {
		if p := roots.ProjectRoot(); p != "" {
			parts = append(parts, "`"+p+"` (this repo)")
		}
		parts = append(parts, "`"+roots.Root()+"` (any repo)")
	}
	if len(parts) == 0 {
		return "the two agent-written roots described by the capturing-lessons skill"
	}
	return strings.Join(parts, " and ")
}

func (l *Loop) render(name, template string) (string, error) {
	// Strict, unlike the observation templates: this context is fixed, so a key
	// the template asks for and the loop does not supply is a mistake in one of
	// the two, and it has to be loud. A system prompt that silently lost its
	// tool listing would otherwise be diagnosed as a bad model (A-7).
	return tpl.RenderStrict(name, template, l.TemplateVars())
}

func (l *Loop) addMessages(msgs ...model.Message) []model.Message {
	// The lock covers the append and nothing else. Holding it across the
	// Recorder and Hooks calls below would deadlock: OnMessage reaches the front
	// ends, and the window's OnMessage path takes l.mu itself to read Snapshot.
	l.mu.Lock()
	l.messages = append(l.messages, msgs...)
	l.mu.Unlock()
	if l.Recorder != nil {
		for _, m := range msgs {
			// The recorder stamps the turn number into the message's own
			// extra. Persistence failure must not kill the agent.
			if _, err := l.Recorder.RecordMessage(m); err != nil {
				l.logger().Error("session store: could not record turn", "err", err)
			}
		}
	}
	if l.Hooks != nil {
		for _, m := range msgs {
			l.Hooks.OnMessage(m)
		}
	}
	return msgs
}

// addMessagesChecked is addMessages with the persistence result returned, for
// the one caller that must acknowledge a queue entry only after it is written.
func (l *Loop) addMessagesChecked(msgs ...model.Message) error {
	l.mu.Lock()
	l.messages = append(l.messages, msgs...)
	l.mu.Unlock()
	var firstErr error
	if l.Recorder != nil {
		for _, m := range msgs {
			if _, err := l.Recorder.RecordMessage(m); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if l.Hooks != nil {
		for _, m := range msgs {
			l.Hooks.OnMessage(m)
		}
	}
	return firstErr
}

// deliverJobWake appends the wake and acknowledges its queue entries only if
// every message was persisted. A failed write leaves the events owed, so the
// next boundary tries again instead of losing the result.
func (l *Loop) deliverJobWake() {
	w, eventIDs := l.jobWake()
	if len(w) == 0 {
		return
	}
	err := l.addMessagesChecked(w...)
	if err != nil {
		l.logger().Error("session store: could not record turn", "err", err)
		return
	}
	if l.Jobs != nil && len(eventIDs) > 0 {
		if err := l.Jobs.AckFirings(eventIDs); err != nil {
			l.logger().Error("jobs: could not acknowledge delivered firings", "err", err)
		}
	}
}

// taskMessage is the row a session opens with: the task as its author wrote it,
// and who that author was.
//
// It used to be the rendered instance_template, appended with no extra at all, and
// that absence is what made a session's first message invisible: "carries an extra"
// was how the front ends told a real turn from prompt plumbing, so the opening row
// was discarded on replay and, live, replaced by whatever task string the window
// happened to have remembered - which is not the same text the model was given
// whenever a config wrapped the task in anything. Deleting the template removes the
// only reason the two could disagree: the transcript now shows the bytes that were
// sent, and the same row shape a resumed session and the ready line already produce
// (docs/harness-turn-framing.md decision 5).
//
// Authorship is carried, never inferred (model.UserTypedKey). A top-level task came
// off a keyboard; a subagent's opening prompt was written by its parent, which is
// what every later job_send to that child already says about itself, so both land on
// the harness's side of the transcript instead of borrowing the human's voice.
func (l *Loop) taskMessage(task string) model.Message {
	if l.Origin != "" {
		return model.Message{
			"role":    "user",
			"content": task,
			"extra":   map[string]any{"interrupt_type": model.KindParentMessage},
		}
	}
	return model.Message{
		"role":    "user",
		"content": task,
		"extra":   map[string]any{"interrupt_type": model.KindUserNewTask, model.UserTypedKey: true},
	}
}

// Run executes the task: render the prompts, then loop step() until an exit
// message lands at the end of the history. It returns the last message's extra
// (exit_status, submission), or the error that ended the run.
func (l *Loop) Run(ctx context.Context, task string, kwargs ...map[string]any) (info map[string]any, err error) {
	// Single-flight, and it refuses rather than queues. Running() has always
	// been advisory - the front ends use it to grey out a button - but a Loop
	// owns one history, one cost ledger and one cancel slot, so a second
	// concurrent Run would interleave turns into the first one's transcript and
	// both would believe they held the cancel. With one session per process the
	// UI's discipline was enough; with subagents and a multi-session window the
	// loop is reachable from goroutines that were never going to coordinate, so
	// the guarantee belongs here (docs/parallel-sessions.md §3.5.6).
	//
	// Refusing rather than blocking is the half that comes from mini having a
	// steering channel: QueueMessage is the supported way to reach a live loop
	// (agent.go:676-678), so a second caller has made a mistake the loop can
	// name, not a request to be queued. zero blocks for exactly this reason and
	// can afford to - its ACP sessions have nothing else to say with.
	if !l.beginRun() {
		return nil, ErrRunInProgress
	}
	// Named results make this one defer cover every exit below, including the
	// render and model failures that return before the step loop starts. A
	// caller that ends a run needs no extra call to tell the loop's owner.
	defer func() {
		if l.OnRunEnd != nil {
			l.OnRunEnd(info, err)
		}
	}()
	l.setRunCtx(ctx)
	defer func() {
		l.mu.Lock()
		l.running = false
		l.cancelTurn = nil
		l.mu.Unlock()
	}()
	if l.Recorder == nil {
		// A store-backed run must not litter $TMPDIR: the real result files
		// outlive the run by design. The scratch directory lives for the
		// whole run because the trajectory written after every step reads the
		// result files back.
		l.scratchDir, _ = os.MkdirTemp("", "mini-tcr-")
		defer func() { _ = os.RemoveAll(l.scratchDir) }()
	}
	// extraVars is finished before it is published. A reader on another
	// goroutine — host/spawn.go builds a running child's prompt variables — would
	// otherwise be handed a map that is still being written to, which is a
	// concurrent map write rather than a benign torn read.
	runExtra := map[string]any{"task": task}
	for _, kw := range kwargs {
		for k, v := range kw {
			runExtra[k] = v
		}
	}
	// Compaction state is per run: the breaker and the reactive budget
	// restart, and a stale /compact request from a previous run must not
	// fire.
	l.compactFails = 0
	l.autoCompactOff = false
	l.overflowBudget = maxOverflowCompactions
	l.manualCompact = false
	l.mutated = false
	l.checkWindowParams()
	l.loadLedger()
	l.mu.Lock()
	l.start = time.Now()
	l.extraVars = runExtra
	l.mu.Unlock()
	l.setHistory(nil)

	// Resume seeds the history from the session store. The stored transcript
	// already carries the system prompt and the opening task, so Run must not
	// render or append them again; the stored system prompt wins even when
	// the config changed under it, because the database is the source of
	// truth for a resumed run.
	if l.resumed != nil {
		l.setHistory(l.resumed)
		if task != "" {
			l.addMessages(l.taskMessage(task))
		}
		// The instruction-file pointer is re-issued on every resume, as steering
		// rather than as a rewrite of the system prompt: the session keeps the
		// operating instructions it started with for its whole life, and only the
		// out-of-date part - which files to go read - is refreshed.
		if note, fired := l.instructionSteer(); fired {
			l.addMessages(note)
		}
	} else {
		system, err := l.render("system_template", l.Cfg.SystemTemplate)
		if err != nil {
			return nil, fmt.Errorf("rendering system_template: %w", err)
		}
		l.addMessages(
			model.Message{"role": "system", "content": system},
			l.taskMessage(task),
		)
		l.stampPromptVersion()
	}

	// The skill diff base is taken from the prompt the model is about to read,
	// not from the disk: on a resumed session those two differ by every skill
	// added while mini was closed, and the whole point of the notice path is to
	// tell the model about exactly that.
	l.mu.Lock()
	l.skillsLive = l.Skills
	l.mu.Unlock()
	l.skillAdvertised = l.advertisedBaseline()

	for {
		// A step boundary. A held session stops here, with the turn it was in
		// allowed to finish: abandoning a command mid-write is what CancelTurn is
		// for, and pause means the opposite - keep everything, take no next step.
		if err := l.waitUnpaused(ctx); err != nil {
			l.save()
			return nil, err
		}
		// Anything a background job reported since the last one
		// is appended here, as one message, before the next model call - the
		// only place this design writes to history besides an observation, and
		// deliberately not in the middle of a turn: a wake is an appended
		// message like every other observation, never an edit (the cache-prefix
		// rule docs/compaction-research.md §4 puts first).
		l.deliverJobWake()
		// A skill folder that appeared, changed or vanished since the catalog was
		// rendered is reported the same way — appended, never edited into the
		// cached prefix — and only when something actually moved.
		l.addMessages(l.skillsNotice()...)

		stepCtx, cancel := context.WithCancel(ctx)
		l.setCancelTurn(cancel)
		err := l.step(stepCtx)
		cancel()
		l.setCancelTurn(nil)
		var in *model.Interrupt
		switch {
		case err == nil:
			l.consecutiveFormatErrors = 0
		case errors.As(err, &in) && in.Kind == model.KindFormatError:
			// handleFormatError answers with a non-nil error only when the
			// breaker tripped and the human took the wheel: their guidance is an
			// interrupt like any other, appended here so the loop asks the model
			// again with it in the history. Anything else that comes back is a
			// prompt that could not be asked, and unwinds the way an uncaught
			// error already does.
			if back := l.handleFormatError(ctx, in); back != nil {
				var steer *model.Interrupt
				if errors.As(back, &steer) {
					l.acceptInterrupt(steer)
				} else {
					l.handleUncaught(back)
					l.save()
					return nil, back
				}
			}
		case errors.As(err, &in):
			// The boundary where the agent has just decided it can stop. A job
			// that ended during the last turn would otherwise be recorded after
			// the run's final message - which is to say, never read by anyone.
			// Delivered first, so the exit row stays the last thing in history
			// and the run's return value keeps its shape.
			l.acceptInterrupt(in)
		default:
			l.handleUncaught(err)
			l.save()
			return nil, err
		}
		l.save()
		if l.lastRole() == "exit" {
			// Ending a turn is the model saying *it* has nothing to do, not
			// that nothing remains to be done. Those were conflated, and the
			// conflation is what made a wait tool look necessary - and made
			// submitting with live jobs destroy them. A job that has finished
			// without its result reaching the conversation is an obligation of
			// the harness, and discharging it is what drives the next step.
			delivered := l.deliverOwed()
			if delivered && l.LedgerFloor() == model.FloorHuman {
				// The obligation is discharged and the question is still
				// outstanding, so the run stops where the model stopped. The
				// next human message starts the next turn, and the delivery
				// lands in front of it in the transcript either way.
				l.logger().Info("delivered an owed result to a session waiting on the human; ending the turn",
					"floor", model.FloorHuman)
				break
			}
			if delivered {
				continue
			}
			if note, ok := l.lookBackNote(); ok {
				// Asked once, then the stop stands. Resuming forever because
				// the model did not like the question is the failure every
				// peer's continuation machinery has to budget for; mini neither
				// self-continues nor gates a stop, so the budget here is one.
				l.addMessages(note)
				continue
			}
			if n := l.liveJobCount(); n > 0 {
				l.logger().Info("the task ended with jobs still running; they will be reaped at session close",
					"running", n)
			}
			break
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	last := model.Message{}
	if len(l.messages) > 0 {
		last = l.messages[len(l.messages)-1]
	}
	extra, _ := last["extra"].(map[string]any)
	return extra, nil
}

// deliverOwed discharges the harness's side of the job state machine and reports
// whether the run should take another step.
//
// A job moves started -> running -> finished -> delivered. Backgrounded and
// foreground jobs differ in only one respect: a foreground call returns its tool
// result *at* the delivered transition, because the waiting call is the
// delivery; a backgrounded call returns during running, and reaches delivered
// later, as a user message the harness authors at a step boundary. "Later" can
// mean after the model has stopped talking, which is the whole reason this
// function exists: the conversation is not finished while a result is owed, and
// nothing about that requires waiting. Undelivered work is not a thing to block
// on, it is a thing to say - so the loop takes the step that says it.
//
// Termination is structural rather than a timeout. Firings are claimed as they
// are delivered, so each continuation retires one obligation and cannot repeat
// itself; jobs only finish a finite number of times; and a job that is still
// *running* is not an owed result at all. That last case is why the run can end
// beside a server that never exits: the model stopped working, nothing is
// outstanding, and the session keeps the job - with its card live and its
// result queued for the next run - until a human closes it or the model stops it
// with job_kill.
func (l *Loop) deliverOwed() bool {
	if l.Jobs == nil {
		return false
	}
	w, eventIDs := l.jobWake()
	if len(w) == 0 {
		return false
	}
	err := l.addMessagesChecked(w...)
	if err != nil {
		l.logger().Error("session store: could not record turn", "err", err)
	} else if l.Jobs != nil && len(eventIDs) > 0 {
		if err := l.Jobs.AckFirings(eventIDs); err != nil {
			l.logger().Error("jobs: could not acknowledge delivered firings", "err", err)
		}
	}
	l.save()
	return true
}

// liveJobCount is the run's view of the registry, and nil-safe: a Loop without
// a registry has no jobs by definition.
func (l *Loop) liveJobCount() int {
	if l.Jobs == nil {
		return 0
	}
	return l.Jobs.StillRunning()
}

// acceptInterrupt appends what an interrupt brought: first the job results the
// harness owes, then the messages the front end authored. Both halves of one
// step-boundary handover, and shared by every producer of them - including the
// format-error breaker handing a stuck session to the human - so the wake can
// never be delivered in one path and dropped in the next.
func (l *Loop) acceptInterrupt(in *model.Interrupt) {
	if in == nil {
		return
	}
	l.deliverJobWake()
	l.addMessages(in.Messages...)
}

// handleFormatError bills the failed call, counts it, and deals with the
// threshold. It answers with a non-nil error only when the trip handed the
// session to a human who then said something: the caller appends that and the
// run carries on.
//
// Reaching the limit used to mean appending the exit row unconditionally. That is
// the wrong response to what this actually counts: a model that cannot get its
// tool calls right is not a run that has nothing left to do, and it is very often
// one sentence from being fine. Ending was worse in the window than on a terminal,
// because a finished last session takes the app down with it (guiView.showRunDone)
// - so a run of malformed calls quit the program out from under a human who had
// not been asked anything at all.
//
// So the trip hands over instead, through the same confirm_exit seam that already
// refuses to treat a submission as the end of a conversation: the transcript gets
// a note saying what happened and why the agent stopped, and the human is asked
// for the next thing. Their answer continues the run and re-arms the counter,
// because guidance is a fresh start; a model that fails the same way again trips
// it again and asks again, which cannot spin, since every trip past the first now
// costs a keystroke. Only an explicit leave - or nobody there to ask: no hooks,
// confirm_exit off, stdin exhausted - takes the exit row and ends the run exactly
// as it always did.
func (l *Loop) handleFormatError(ctx context.Context, in *model.Interrupt) error {
	if len(in.Messages) > 0 {
		l.addCost(config.Float(model.Extra(in.Messages[0]), "cost", 0))
	}
	l.consecutiveFormatErrors++
	l.addMessages(in.Messages...)

	lim := l.Cfg.MaxConsecutiveFormatErrors
	tripped := lim > 0 && l.consecutiveFormatErrors >= lim
	if !tripped {
		return nil
	}
	exitMsg := model.Message{
		"role":    "exit",
		"content": model.KindRepeatedFormatErr,
		"extra":   map[string]any{"exit_status": model.KindRepeatedFormatErr, "submission": ""},
	}
	if l.Hooks == nil {
		// Nothing can be asked, which is the batch case this breaker was built
		// for: end, and end with the history shaped exactly as it was before.
		l.addMessages(exitMsg)
		return nil
	}

	// The note goes in before the prompt rather than after the answer, because
	// it is what the human reads to work out what to type - and the model reads
	// the same line, which is what tells it the next call is not another free
	// attempt at the one that just failed.
	l.addMessages(repeatedFailureNote(l.consecutiveFormatErrors))
	l.consecutiveFormatErrors = 0
	if err := l.Hooks.OnSubmit(ctx, exitMsg); err != nil {
		return err
	}
	l.addMessages(exitMsg)
	return nil
}

// repeatedFailureNote is what the harness records when the breaker trips.
//
// It is a user-role message carrying its own interrupt_type for the same reason
// every other harness statement is (ui/slash.go interruptUser): the line has to
// reach the model inside the conversation, and the front ends already know how to
// render such a message as the harness speaking rather than the human - so the
// note needs no second copy painted onto the screen.
func repeatedFailureNote(n int) model.Message {
	return model.Message{
		"role": "user",
		// Worded for whoever reads it, because four different front ends do:
		// a window that is being asked, a terminal that is, a batch whose stdin
		// ran out, and a subagent nobody can ask (host.childHooks answers nil,
		// and its parent model reads this history). Only the count, the stop,
		// and what to do with a next message are asserted - and a child that
		// has no next message is not told a human was consulted.
		"content": fmt.Sprintf(
			"%d tool calls in a row came back malformed, so the harness stopped rather than "+
				"continuing. Do not repeat the failed call unchanged: the next message, if one comes, "+
				"is guidance from whoever is steering this session, and it is there to be taken.", n),
		"extra": map[string]any{"interrupt_type": model.KindRepeatedFormatErr},
	}
}

// handleUncaught appends the exit message the Python agent records before
// letting the exception escape.
func (l *Loop) handleUncaught(err error) {
	l.addMessages(model.Message{
		"role":    "exit",
		"content": err.Error(),
		"extra": map[string]any{
			"exit_status":   exitStatusName(err),
			"submission":    "",
			"exception_str": err.Error(),
			"traceback":     string(debug.Stack()),
		},
	})
}

// exitStatusName classifies an uncaught error for the exit row, the store's
// exit_status column and the report a parent reads about its child.
//
// Cancellation is called what it is. Every interactive quit reaches here as
// context.Canceled - the answer to a prompt fails the moment the run's context
// ends - and the fallthrough name made that read "RuntimeError", so a session the
// human simply left produced a row saying the program had failed, and the exit card
// printed "✓ RuntimeError" beside "context canceled". Nothing failed, and a report
// that says otherwise is worse than no report.
func exitStatusName(err error) string {
	if errors.Is(err, context.Canceled) {
		return model.KindCancelled
	}
	var api *model.APIError
	if errors.As(err, &api) {
		return "APIError"
	}
	return "RuntimeError"
}

func (l *Loop) lastRole() string {
	if len(l.messages) == 0 {
		return ""
	}
	role, _ := l.messages[len(l.messages)-1]["role"].(string)
	return role
}

// step queries the model and executes what it asked for.
func (l *Loop) step(ctx context.Context) error {
	msg, err := l.Query(ctx)
	if err != nil {
		var in *model.Interrupt
		if errors.As(err, &in) {
			return err
		}
		if ctx.Err() != nil {
			// Ctrl+C during the model call, like Python's KeyboardInterrupt
			// inside step(): an interruption rather than a crash. The hook is
			// handed the run context, so it can still prompt for a comment.
			return l.interrupted(err)
		}
		return err
	}
	return l.ExecuteActions(ctx, msg)
}

// interrupted turns a cancellation into the interruption message the Python
// agent appends, or leaves it alone when nobody is listening.
func (l *Loop) interrupted(cause error) error {
	if l.Hooks == nil {
		return cause
	}
	return l.Hooks.OnInterrupt(l.runContext())
}

// runContext returns the context of the whole run (never a cancelled turn
// context), falling back to Background when no run is active.
//
// Both sides of runCtx take l.mu. The field used to be touched only from the
// agent goroutine, which is why it escaped the mutex, but a second reader now
// exists by design: anything watching a live loop from another goroutine - a
// parent polling a subagent, a front end with more than one session - asks this
// question while Run is writing the answer.
func (l *Loop) runContext() context.Context {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.runCtx != nil {
		return l.runCtx
	}
	return context.Background()
}

func (l *Loop) setRunCtx(ctx context.Context) {
	l.mu.Lock()
	l.runCtx = ctx
	l.mu.Unlock()
}

// Query asks the model for the next turn, after checking the limits (which
// happen before the call counter is incremented, so a rejected query costs
// nothing).
func (l *Loop) Query(ctx context.Context) (model.Message, error) {
	// Steering typed while the previous turn ran lands here, so the model sees
	// it on the turn it is about to answer.
	l.deliverQueued()
	if l.Hooks != nil {
		// Human mode: the user's command replaces the model's turn, before any
		// limit check, exactly as InteractiveAgent.query does.
		if command, ok := l.Hooks.NextHumanCommand(ctx); ok {
			msg := model.Message{
				"role":    "user",
				"content": "User command: \n```bash\n" + command + "\n```",
				"extra":   map[string]any{"actions": []model.Action{{Command: command}}},
			}
			l.addMessages(msg)
			return msg, nil
		}
	}
	l.mu.Lock()
	l.NCalls++
	l.mu.Unlock()
	// Project (and compact first if the projection outgrew its trigger) right
	// here: every step passes this point, which is what makes the trigger
	// tool-loop-mid-run instead of only between user prompts.
	proj, est, reported := l.prepareContext(ctx)
	// Publish before the call so a UI streaming this turn labels it with the
	// step it belongs to, instead of the previous one.
	l.pending.CtxTokens = est
	l.pending.CtxReported = reported
	l.publish()
	msg, err := l.Model.Query(ctx, proj, l.Handler)
	if err != nil && model.IsContextOverflow(err) && l.overflowBudget > 0 {
		// The reactive path: the server itself said the prompt did not fit.
		// Compact once (forced, breaker aside) and retry this call once; if it
		// still does not fit, the error is the run's to report (pi's one-shot
		// recovery, budgeted across the run because sushi does not evict the
		// cache between attempts).
		l.overflowBudget--
		l.logger().Warn("server rejected the prompt as too large; forcing compaction", "err", err, "remaining_attempts", l.overflowBudget)
		if l.compact(ctx, proj, est, true) {
			proj = model.ProjectContext(l.messages)
			est, reported = model.ContextTokens(proj)
			l.lastCtxTokens = est
			l.pending.CtxTokens = est
			l.pending.CtxReported = reported
			msg, err = l.Model.Query(ctx, proj, l.Handler)
		}
	}
	if err != nil {
		return nil, err
	}
	l.addCost(config.Float(model.Extra(msg), "cost", 0))
	l.recordCostSplit(model.Extra(msg))
	l.pending = progressOf(l, msg)
	// progressOf built a fresh Snapshot; the estimate is not in a reply's
	// usage until this call's is folded in next step.
	l.pending.CtxTokens = est
	l.pending.CtxReported = reported
	l.publish()
	l.addMessages(msg)
	return msg, nil
}

// recordCostSplit folds one reply's priced halves into the run totals. It reads
// the same two extra keys the card header reads, so the footer's totals are the
// sum of what was shown rather than a second calculation that can drift from it.
func (l *Loop) recordCostSplit(extra map[string]any) {
	l.costIn += config.Float(extra, "cost_in", 0)
	l.costOut += config.Float(extra, "cost_out", 0)
	// Summed per-step usage. Input is the uncached suffix of each request rather
	// than its whole prompt, for the reason on Snapshot.TokensIn - and because it
	// is the same count cost_in is priced from, these two totals always describe one
	// quantity rather than agreeing by luck.
	usage, _ := extra["model_stats"].(map[string]any)
	l.tokensIn += model.UncachedPromptTokens(usage)
	l.tokensOut += int(config.Float(usage, "completion_tokens", 0))
}

// progressOf lifts the numbers a UI wants out of the run and one model reply, so
// the GUI never has to touch the message maps from another goroutine. Run totals
// come from the loop; only the generation speed is the reply's own, and it is the
// one figure that is legitimately about a single call.
func progressOf(l *Loop, msg model.Message) Snapshot {
	snap := Snapshot{Calls: l.NCalls, Cost: l.Cost,
		TokensIn: l.tokensIn, TokensOut: l.tokensOut,
		CostIn: l.costIn, CostOut: l.costOut}
	extra, _ := msg["extra"].(map[string]any)
	resp, _ := extra["response"].(map[string]any)
	if timings, ok := resp["timings"].(map[string]any); ok {
		snap.ModelTokPerSec = config.Float(timings, "predicted_per_second", 0)
	}
	return snap
}

func exitMessage(kind, submission string) model.Message {
	return model.Message{
		"role":    "exit",
		"content": kind,
		"extra":   map[string]any{"exit_status": kind, "submission": submission},
	}
}

// ExecuteActions runs the model's commands and appends the observations.
// A turn with no tool calls is the model putting its tools down: the prompt
// contract says that response - and only that response - ends the task, and
// its text becomes the submission. Turns that do run commands follow the
// Python InteractiveAgent's ordering: observations are recorded in the
// finally block, after asking the user whether the run really ends.
//
// The commands of one turn are a batch, and the batch runs concurrently. That is
// sound because the environment is stateless by contract - every action gets its
// own shell, which is why `cd` and `export` do not persist - so a call cannot
// depend on a sibling's side effects, and the prompt says so in those terms.
// Concurrency is confined to the waiting: opening a call, announcing it to the
// front end, completing its row and appending to the transcript all stay on this
// goroutine, in issue order, so the Hooks and Recorder contracts - both
// documented as agent-goroutine-only - are untouched by this function's speedup.
//
// What the model and the transcript see is unchanged: one observation per call,
// in the order the calls were issued, whatever order they finished in.
func (l *Loop) ExecuteActions(ctx context.Context, msg model.Message) error {
	actions := model.ActionsOf(msg)
	for _, a := range actions {
		// `bash` and `agent` are the two ways a session reaches the world;
		// `ledger` records a claim and the rest read. See Loop.mutated.
		if a.ToolName() == model.ToolBash || a.ToolName() == model.ToolAgent {
			l.mu.Lock()
			l.mutated = true
			l.mu.Unlock()
			break
		}
	}
	var results []env.Result

	if len(actions) == 0 {
		submission, _ := msg["content"].(string)
		exitMsg := model.Message{
			"role":    "exit",
			"content": submission,
			"extra":   map[string]any{"exit_status": model.KindSubmitted, "submission": submission},
		}
		if l.Hooks == nil {
			return &model.Interrupt{Kind: model.KindSubmitted, Messages: []model.Message{exitMsg}}
		}
		if err := l.Hooks.OnSubmit(ctx, exitMsg); err != nil {
			return err
		}
		return &model.Interrupt{Kind: model.KindSubmitted, Messages: []model.Message{exitMsg}}
	}

	if l.Hooks != nil {
		if err := l.Hooks.BeforeExecute(ctx, actions, l.TemplateVars()); err != nil {
			// The batch did not run, and the hook that stopped it may say why:
			// that reason belongs in each call's result, which is where the model
			// looks for what happened to a call. With nothing supplied the
			// padding is the plain "action was not executed" it has always been.
			l.addMessages(l.Model.FormatObservations(msg, refusedObservations(err), l.TemplateVars())...)
			return err
		}
	}

	// ---- Phase 1: open and announce, serially, in issue order. ----
	//
	// The batch is prepared here rather than inside the workers on purpose, and
	// it is what keeps this change from widening any contract. Opening a call is
	// a store write and announcing it is a hook call, and both are documented as
	// agent-goroutine work: Recorder says so at its definition (agent.go:172),
	// and OnCallOpened's whole promise to the window is that the card a call is
	// issued into already exists when the call is announced. Fan either of those
	// out and every front end inherits an ordering problem it cannot see coming.
	//
	// Doing them up front costs a serial database write per call, which is
	// microseconds against the command that follows, and buys the expensive half
	// of the loop a clean run at concurrency. The rows also already exist:
	// recording the issuing turn allocated the ledger row and the transcript slot
	// for every call it carried (session/calls.go), so this opens what was
	// promised rather than inventing N promises at once.
	opens := make([]model.ToolCall, len(actions))
	for i, action := range actions {
		// One call row and one result file per action. The file is the sink
		// even when the database row failed: the observation must always
		// have something to read.
		var tc model.ToolCall
		if l.Recorder != nil {
			var err error
			tc, err = l.Recorder.OpenToolCall(msg, i, action)
			if err != nil {
				l.logger().Error("session store: could not record tool call", "err", err)
				tc = model.ToolCall{}
			}
		}
		// A self-contained tool needs no sink, so it gets none - and the
		// scratch fallback is skipped with it, because overwriting tc there would
		// throw away the row number the recorder just allocated. The recorder's
		// own branch (session/calls.go) makes the same decision for the same
		// reason: the file follows the tool, not the other way round.
		if tc.File == nil && !model.SelfContained(action.ToolName()) {
			var err error
			if tc, err = l.scratchToolCall(action); err != nil {
				tc = model.ToolCall{}
			}
		}
		if o, ok := l.Hooks.(CallOpener); ok && tc.Path != "" {
			o.OnCallOpened(action, tc.Path)
		}
		opens[i] = tc
	}

	// ---- Phase 2: execute them all at once. ----
	runs := l.runCallsConcurrently(ctx, actions, opens)

	// ---- Phase 3: settle serially, in issue order. ----
	//
	// results[i] belongs to actions[i]. That pairing is not a convention here, it
	// is what model.formatObservations zips on, what the stored transcript is
	// built from, and what the model is told next turn - so it is filled by index
	// and never appended, and a command that finishes early cannot be credited
	// with a slower sibling's exit code, cwd or result file. Execution order is
	// whatever the machine manages; the reported order is the order issued.
	//
	// Every slot starts as the padding value, because "unfinished" and "finished
	// with exit 0" must not share a representation.
	results = make([]env.Result, len(actions))
	for i := range results {
		results[i] = model.NotExecutedResult()
	}
	// cause is the interruption the turn ends with, if any: the first action that
	// reported one, by issue order, which is the one a serial run would have
	// reached first and therefore the honest thing to name.
	var cause error

	for i := range actions {
		run, tc := runs[i], opens[i]
		// Stop the shell's writes and measure the file once, before any branch
		// returns: this is the only place tail arithmetic happens. Closing
		// first keeps the fd from leaking on the cancellation path; res is
		// returned by value, so these fields survive an early return.
		//
		// A detached run skips all of it. The job is still appending to that
		// file, so the loop must not close it, and the observation is the
		// handoff rather than a tail of a log that has no end yet - the model
		// is told the path and how to read it, and reads it when it wants.
		//
		// A call that never started still closes here, and must: phase 1 opened
		// every file in the batch, so a batch cut short by a cancellation would
		// otherwise leak one descriptor per command that never ran.
		if tc.File != nil && !run.detached {
			_ = tc.File.Sync()
			_ = tc.File.Close()
			run.res.OutputPath = tc.Path
			run.res.OutputBytes = sizeOf(tc.Path)
			view, offset, elided, verr := model.ViewOf(tc.Path)
			run.res.View, run.res.ViewOffset, run.res.ElidedLines, run.res.Truncated = view, offset, elided, offset > 0
			if verr != nil {
				run.res.ViewError = verr.Error()
			}
		} else if !run.detached && run.res.View != "" {
			// A self-contained result (a `read`) is the string the tool
			// returned, never a window over a file, so its size is the length
			// of that string. Recording 0 here would make the ledger claim a
			// 4 KB result was empty, and the observation's size column is what
			// anything auditing a session reads first.
			run.res.OutputBytes = int64(len(run.res.View))
		}
		// Context cancellation: a user interruption, not an observation. The
		// call row keeps status='started' - the honest record that the command
		// never finished - and the slot keeps the padded "action was not
		// executed" observation, so the transcript stays legal either way.
		//
		// It does not stop here any more. Serially, an interruption ended the
		// batch and everything after it was simply never run; concurrently, the
		// commands issued alongside it are already in flight, and the choice is
		// between throwing away results that exist and reporting them. So the
		// loop settles every sibling, records the cause, and interrupts after
		// the batch: a cancelled turn still tells the model what its other
		// commands actually did.
		if run.err != nil {
			if cause == nil {
				cause = run.err
			}
			continue
		}
		// A detached run leaves its call row 'started', which is the truth: the
		// call did not complete, it handed off. The job's own row carries the
		// outcome, and closing the call row with a return code the command has
		// not produced yet would put a number in the ledger that nobody measured.
		if l.Recorder != nil && !run.detached {
			if err := l.Recorder.CompleteToolCall(tc, model.ToolOutcome{
				Bytes:      run.res.OutputBytes,
				ViewOffset: run.res.ViewOffset,
				ViewElided: run.res.ElidedLines,
				ReturnCode: run.res.ReturnCode,
				CWD:        run.res.CWD,
			}); err != nil {
				l.logger().Error("session store: could not record tool call outcome", "err", err)
			}
		}
		if tc.Path == "" && run.res.View != "" {
			// A call with no result file has no bytes for a later reader to go and
			// look at, so its text travels in the row's own extra - the
			// transcript's only other source would be parsing the rendered
			// observation back apart, which is a format dependency waiting to
			// break. Bounded by maxKeptBytes, never larger.
			//
			// Recorded whatever the ledger says. This used to sit inside the
			// `tc.Number != 0` guard below, filed beside the numbers that row
			// owns, which made the body of a read conditional on a thing that has
			// nothing to do with it: a run with no Recorder - a scripted test, a
			// session whose store would not open - rendered a successful `read` as
			// "(no output)", because nothing else carries a fileless call's text
			// into the transcript.
			if run.res.Extra == nil {
				run.res.Extra = map[string]any{}
			}
			run.res.Extra["view"] = run.res.View
		}
		if tc.Number != 0 {
			if run.res.Extra == nil {
				run.res.Extra = map[string]any{}
			}
			run.res.Extra["tcno"] = tc.Number
			run.res.Extra["tcr_offset"] = run.res.ViewOffset
			run.res.Extra["tcr_bytes"] = run.res.OutputBytes
			run.res.Extra["elided_lines"] = run.res.ElidedLines
		}
		results[i] = run.res
	}

	l.addMessages(l.Model.FormatObservations(msg, results, l.TemplateVars())...)
	if cause != nil {
		if l.Hooks == nil {
			return cause
		}
		return l.interrupted(cause)
	}
	return nil
}

// callRun is one action's share of a batch: what its execution produced, and the
// two facts only the worker knows. It is a value in a slice the workers index
// into, so no lock is involved - each action owns its own element and the
// elements are never touched by a goroutine that does not own one.
type callRun struct {
	res env.Result
	// detached reports a handoff: the run outlived the call, so its result file
	// stays open and belongs to the job, not the loop.
	detached bool
	// err is the caller's context ending, which is the only failure a command
	// execution reports as a Go error and the only one that interrupts a turn.
	err error
}

// DefaultMaxParallelCalls is how many of one batch run at once. It is a
// safety stop rather than a scheduling policy: a batch is what the model asked
// for, so the default sits far above any turn it could write, and the number
// that actually binds a large batch is the operating system's.
//
// It deliberately no longer tracks model.DefaultGate. That gate bounds
// concurrent chat completions, whose limit is a measured decode-throughput
// optimum rather than an arbitrary one - decoding is memory-bandwidth-bound, so
// concurrent requests divide one stream instead of adding to it. These are local
// shells, which contend for none of that, and making a model wait behind a GPU
// semaphore to find out whether a file exists restricts the wrong resource.
const DefaultMaxParallelCalls = 256

// parallelBound is how many workers a batch of n actions gets: the configured
// ceiling when there is one, unbounded when the config says so, and never more
// than there is work for.
func (l *Loop) parallelBound(n int) int {
	max := DefaultMaxParallelCalls
	if l.Cfg != nil && l.Cfg.MaxParallelCalls != 0 {
		max = l.Cfg.MaxParallelCalls
	}
	if max < 0 || max > n {
		return n
	}
	return max
}

// runCallsConcurrently executes every action of a batch and does not return
// until nothing the batch started is still being written to. It hands back one
// callRun per action, in issue order, and it is the whole of the parallel half:
// no store write, no hook, no template variable and no transcript append happens
// here, because those all stay on the goroutine that owns the loop.
//
// What makes this safe rather than merely fast is that the work being fanned out
// owns nothing in common. env.Local is stateless by design - every action is a
// fresh shell, which is why `cd` and `export` do not persist - and Execute builds
// a new interpreter per call, reading l.CWD/l.Env/l.Timeout without writing them.
// Each command writes its own result file, holds its own call row keyed by
// (turn, idx), and is launched as its own job under an id derived from its own
// tcno, so Manager cannot see two of them collide. job.Manager and Run are
// documented and built for concurrent use, and the foreground wait holds no lock
// at all: it is a bare select over run.Done, the caller's context and the budget
// timer, so N waits are N goroutines parked on channels and nothing else.
//
// Cancelling the turn now reaches every command in the batch at once rather than
// the one it happened to be waiting on. That is the intended reading of a cancel,
// and it is why nothing here is left detached by accident: a run that outlives
// the batch is a run whose file the loop must not close, which the detached flag
// already says.
func (l *Loop) runCallsConcurrently(ctx context.Context, actions []model.Action, opens []model.ToolCall) []callRun {
	runs := make([]callRun, len(actions))
	// A bounded fan-out. The bound is not for the machine's sake so much as the
	// model's: a batch is whatever the turn asked for, and a turn that asked for
	// forty commands should get forty processes eventually rather than forty at
	// once and an unresponsive box.
	sem := make(chan struct{}, l.parallelBound(len(actions)))
	var wg sync.WaitGroup
	for i := range actions {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			// A batch already cancelled - by a sibling's interruption, or by a
			// human who pressed stop before this one got a worker - is not
			// started. Its slot keeps the padding, which is the truth: this
			// action was never executed.
			if ctx.Err() != nil {
				runs[i] = callRun{err: ctx.Err()}
				return
			}
			runs[i] = l.runCall(ctx, actions[i], opens[i])
		}(i)
	}
	wg.Wait()
	return runs
}

// runCall executes one action into its call's result file. It returns a value
// rather than writing anything down precisely so that the caller stays the only
// place any state changes hands.
func (l *Loop) runCall(ctx context.Context, action model.Action, tc model.ToolCall) callRun {
	var sink io.Writer
	if tc.File != nil {
		sink = tc.File
	}
	var run callRun
	switch action.ToolName() {
	case model.ToolJobs:
		run.res = l.jobsObservation(action, sink)
	case model.ToolJobKill:
		run.res = l.killObservation(action, sink)
	case model.ToolAgent:
		run.res = l.spawnObservation(ctx, action, sink)
	case model.ToolJobSend:
		run.res = l.sendObservation(ctx, action, sink)
	case model.ToolRead:
		run.res = l.readObservation(action)
	case model.ToolLedger:
		run.res = l.ledgerObservation(action)
	case model.ToolHistory:
		run.res = l.historyObservation(action)
	default:
		run.res, run.detached, run.err = l.runCommand(ctx, action, tc, sink)
	}
	return run
}

// Serialize builds the trajectory document (rule 12).
func (l *Loop) Serialize(extra ...map[string]any) map[string]any {
	lastExtra := map[string]any{}
	if len(l.messages) > 0 {
		// Read without creating: Extra() would add an "extra" key to the
		// messages that never had one, and the trajectory would gain a field
		// mid-document.
		if e, ok := l.messages[len(l.messages)-1]["extra"].(map[string]any); ok {
			lastExtra = e
		}
	}
	messages := withRawOutputs(l.messages)
	agentData := map[string]any{
		"info": map[string]any{
			"model_stats": map[string]any{
				"instance_cost": l.Cost,
				"api_calls":     l.NCalls,
			},
			"config": map[string]any{
				"agent":      l.Cfg.Dump(),
				"agent_type": "mini/agent.Loop",
			},
			"mini_version": "mini-go/" + Version,
			"exit_status":  stringOr(lastExtra["exit_status"]),
			"submission":   stringOr(lastExtra["submission"]),
		},
		"messages":          messages,
		"trajectory_format": "mini-swe-agent-1.1",
	}
	return config.Merge(append([]map[string]any{agentData, l.Model.Serialize(), l.Env.Serialize()}, extra...)...)
}

func stringOr(v any) string {
	s, _ := v.(string)
	return s
}

// withRawOutputs copies the history and gives every observation turn an
// extra["raw_output"] holding its result file's complete bytes, which is what
// the trajectory format has always carried and the only reason anything reads
// a whole result file. Turns with no file (the "action was not executed"
// padding) get "", exactly as before. Live messages are never mutated: the
// copies own the key, so nothing else in the process sees tool text in memory.
func withRawOutputs(msgs []model.Message) []model.Message {
	out := make([]model.Message, 0, len(msgs))
	for _, m := range msgs {
		if !model.IsToolResult(m) {
			out = append(out, m)
			continue
		}
		cp := model.Message{}
		for k, v := range m {
			cp[k] = v
		}
		src, _ := m["extra"].(map[string]any)
		extra := make(map[string]any, len(src)+1)
		for k, v := range src {
			extra[k] = v
		}
		raw := ""
		if p, _ := extra["tcr_path"].(string); p != "" {
			if b, err := os.ReadFile(p); err == nil {
				raw = string(b)
			}
		}
		extra["raw_output"] = raw
		cp["extra"] = extra
		out = append(out, cp)
	}
	return out
}

func sizeOf(path string) int64 {
	if info, err := os.Stat(path); err == nil {
		return info.Size()
	}
	return 0
}

// Save writes the trajectory; the parent directory is created on demand.
func (l *Loop) Save(path string, extra ...map[string]any) (map[string]any, error) {
	data := l.Serialize(extra...)
	if path == "" {
		return data, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return data, err
	}
	b, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return data, fmt.Errorf("encoding trajectory: %w", err)
	}
	// Written after every step, so a crash or a kill leaves the last complete
	// step on disk.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return data, err
	}
	return data, os.Rename(tmp, path)
}

func (l *Loop) save() {
	if _, err := l.Save(l.Cfg.OutputPath); err != nil {
		l.logger().Error("could not save trajectory", "path", l.Cfg.OutputPath, "err", err)
	}
}
