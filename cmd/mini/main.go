// Command mini is the local bash agent: the Go port of mini-swe-agent's `mini`
// executable, talking to a sushi server.
package main

import (
	"bufio"
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"uuid"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/app"

	"github.com/VictorLowther/mini/agent"
	"github.com/VictorLowther/mini/config"
	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/host"
	"github.com/VictorLowther/mini/job"
	"github.com/VictorLowther/mini/model"
	"github.com/VictorLowther/mini/session"
	"github.com/VictorLowther/mini/ui"
)

// helpText and helpEpilog wrap the flag list: the header is printed first, the
// examples after the defaults. Both are written with io.WriteString so their
// backticks and quotes need no escaping.
const helpText = `mini - a local bash agent

Usage:
  mini [flags]

With no -p, mini opens its desktop window; -p (or a stdout that is not a
terminal) runs headless on plain stdout with prompts on stdin.

A bare mini opens the window with no conversation in it: the tabs you quit with
come back, or the window asks what you want to start (and, the first time, for the
model server to talk to). mini -t "..." and mini -r name a conversation, and open
it immediately.

Flags:
`

const helpEpilog = `
Examples:
  mini -t "add a main() guard to a.py, then submit"
  mini -p -y -t "run 'echo hi' then submit" -o /tmp/traj.json
  mini -c mini.yaml -c model.max_tokens=2048
  mini -cpuprofile cpu.pprof -memprofile heap.pprof   # profile the whole run

By default the config comes from the embedded mini.yaml; adding a -c spec
replaces that default file, so pass "-c mini" first when you only want to
override one key.

Run "mini help" to list the subcommands and the topics this program
can go into detail about: modes, jobs, subagents, compaction, skills, memory, the window.


`

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

type options struct {
	task string
	// goal is the destination the human states, and the only thing besides the
	// window's own command that may write the map's objective
	// (docs/polya-rewrite.md §2.5).
	goal            string
	modelName       string
	url             string
	thinking        string
	maxTokens       int
	yolo            bool
	configSpecs     stringList
	output          string
	exitImmediately bool
	printMode       bool
	logFile         string
	cpuProfile      string
	memProfile      string
	showVersion     bool
	resume          resumeFlag
}

// resumeFlag distinguishes `-r` (resume newest, no value) from `-r <id>`
// (resume a specific session) from the flag being absent. IsBoolFlag makes
// the flag package treat a bare -r as valueless instead of eating "-t".
type resumeFlag struct {
	present bool
	value   string
}

func (r *resumeFlag) String() string { return r.value }
func (r *resumeFlag) Set(v string) error {
	r.present = true
	r.value = v
	return nil
}
func (r *resumeFlag) IsBoolFlag() bool { return true }

// resumeArgs rewrites argv so Go's flag package — which has no native
// optional-value flag — always sees the =-form: a bare -r gets the empty
// value (resume the newest session), `-r <id>` binds the id, and neither
// ever swallows the following flag. Session ids never start with "-", so a
// dash after -r means the next flag, not the value.
func resumeArgs(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-r" || a == "--r" || a == "-resume" || a == "--resume" {
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				out = append(out, a+"="+args[i+1])
				i++
			} else {
				out = append(out, a+"=")
			}
			continue
		}
		out = append(out, a)
	}
	return out
}

// declareFlags writes every command-line flag into fs, bound to o. It is a function
// rather than a block inside parseFlags because `mini help flags` prints this list
// from the same FlagSet that `-h` does: a second copy of the flag documentation is
// a second thing to forget to update, and the whole point of the help command is
// that it says what the binary accepts.
func declareFlags(fs *flag.FlagSet, o *options) {
	fs.StringVar(&o.task, "t", "", "task text (omit to be asked)")
	fs.StringVar(&o.task, "task", "", "task text (omit to be asked)")
	fs.StringVar(&o.modelName, "m", "", "model name (falls back to $MINI_MODEL_NAME)")
	fs.StringVar(&o.modelName, "model", "", "model name (falls back to $MINI_MODEL_NAME)")
	fs.StringVar(&o.url, "url", "", "sushi base URL (default "+model.DefaultBaseURL+")")
	fs.StringVar(&o.goal, "goal", "", "state the destination for this session's map (the human's words; the agent may not rewrite it)")
	fs.StringVar(&o.thinking, "thinking", "", "sushi reasoning effort: off|low|medium|high|xhigh|max")
	fs.IntVar(&o.maxTokens, "max-tokens", 0, "output token budget (0 lets the server decide)")
	fs.BoolVar(&o.yolo, "y", false, "run without confirmation (mode=yolo)")
	fs.BoolVar(&o.yolo, "yolo", false, "run without confirmation (mode=yolo)")
	fs.Var(&o.configSpecs, "c", "key=value override, or the path of a config file to layer over the built-in defaults (repeatable)")
	fs.StringVar(&o.output, "o", "", "trajectory file")
	fs.StringVar(&o.output, "output", "", "trajectory file")
	fs.BoolVar(&o.exitImmediately, "exit-immediately", false, "don't prompt when the agent is ready; end the run at the submission")
	fs.BoolVar(&o.printMode, "p", false, "headless: plain stdout plus stdin prompts, no GUI window")
	fs.BoolVar(&o.printMode, "print", false, "headless: plain stdout plus stdin prompts, no GUI window")
	fs.StringVar(&o.logFile, "log-file", "", "also write DEBUG logs here")
	fs.StringVar(&o.cpuProfile, "cpuprofile", "", "write a CPU profile of the whole run to FILE")
	fs.StringVar(&o.memProfile, "memprofile", "", "write a heap profile at the end of the run to FILE")
	fs.BoolVar(&o.showVersion, "version", false, "print the version and exit")
	fs.Var(&o.resume, "r", "resume a session for this repo (optionally: -r <uuid prefix>)")
	fs.Var(&o.resume, "resume", "resume a session for this repo (optionally: -r <uuid prefix>)")
}

func parseFlags(args []string) (*options, error) {
	o := &options{}
	fs := flag.NewFlagSet("mini", flag.ContinueOnError)
	declareFlags(fs, o)
	fs.Usage = func() {
		var b strings.Builder
		fs.SetOutput(&b)
		fs.PrintDefaults()
		fs.SetOutput(os.Stderr)
		_, _ = io.WriteString(os.Stderr, helpText+b.String()+helpEpilog)
	}
	if err := fs.Parse(resumeArgs(args)); err != nil {
		return nil, err
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return nil, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	return o, nil
}

// flagDefaults renders the flag list exactly as -h would print it, from a FlagSet
// nobody parses with.
func flagDefaults() string {
	fs := flag.NewFlagSet("mini", flag.ContinueOnError)
	declareFlags(fs, &options{})
	fs.SetOutput(io.Discard)
	var b strings.Builder
	fs.SetOutput(&b)
	fs.PrintDefaults()
	fs.SetOutput(io.Discard)
	return b.String()
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "help" {
		if err := runHelpCommand(os.Args[2:], os.Stdout, os.Stderr); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return
			}
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "config" {
		if err := runConfigCommand(os.Args[2:], os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, "mini: "+err.Error())
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "sessions" {
		if err := runSessionsCommand(os.Args[2:], os.Stdout); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return
			}
			fmt.Fprintln(os.Stderr, "mini: "+err.Error())
			os.Exit(1)
		}
		return
	}
	code := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	os.Exit(code)
}

func run(args []string, stdin *os.File, stdout, stderr io.Writer) int {
	o, err := parseFlags(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(stderr, "mini:", err)
		return 2
	}
	if o.showVersion {
		fmt.Fprintf(stdout, "mini-go %s\n", agent.Version)
		return 0
	}

	// Profiling brackets the whole run: the CPU profile covers everything
	// from before config resolution to the last deferred act of run, and the
	// heap profile is written as run returns, while everything the run built
	// is still resident. (The subcommands that never reach run - config,
	// sessions - are not profiled: there is no suspect there.) A profile
	// file that cannot be opened aborts the run: a measurement that silently
	// did not happen is worthless.
	if o.cpuProfile != "" {
		f, err := os.Create(o.cpuProfile)
		if err != nil {
			fmt.Fprintln(stderr, "mini: -cpuprofile:", err)
			return 1
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			f.Close()
			_ = os.Remove(o.cpuProfile)
			fmt.Fprintln(stderr, "mini: -cpuprofile:", err)
			return 1
		}
		defer func() {
			pprof.StopCPUProfile()
			if err := f.Close(); err != nil {
				fmt.Fprintln(stderr, "mini: closing -cpuprofile:", err)
			}
		}()
	}
	if o.memProfile != "" {
		defer func() {
			f, err := os.Create(o.memProfile)
			if err != nil {
				fmt.Fprintln(stderr, "mini: -memprofile:", err)
				return
			}
			defer f.Close()
			// The heap profile carries both resident and cumulative
			// allocations; debug=0 is the complete protobuf form every pprof
			// reader takes.
			if err := pprof.Lookup("heap").WriteTo(f, 0); err != nil {
				fmt.Fprintln(stderr, "mini: writing -memprofile:", err)
			}
		}()
	}

	// A stdout that is not a terminal (or an explicit -p) means the headless
	// front end; a terminal means the desktop window is the UI the user chose.
	if !o.printMode && !isTerminal(stdout) {
		o.printMode = true
	}

	// The logger writes through an indirection the GUI can mute: raw writes
	// to the launching terminal are noise nobody reads while the window owns
	// the screen.
	logTarget := ui.NewLogTarget(stderr)
	closeLog := setupLogging(o.logFile, logTarget)
	defer closeLog()

	// The fyne app exists before setup so a startup failure still has a
	// surface: once the window is the chosen front end, errors go there,
	// not to a stderr the user may not be watching.
	var a fyne.App
	if !o.printMode {
		a = app.New()
	}

	// Does this invocation name a conversation? A task, a resume, and the headless
	// front end (which has no pane to ask in) each answer yes. A bare `mini` on a
	// desktop answers no - and the window it opens creates nothing until the human
	// says what they want, which is the difference between a GUI-first tool and a
	// terminal tool that happens to draw a window.
	openPrimary := o.printMode || o.task != "" || o.resume.present

	r, err := buildRun(o, stdin, stdout, logTarget, openPrimary)
	if err != nil {
		if o.printMode {
			fmt.Fprintln(stderr, "mini: "+err.Error())
			return 1
		}
		// Show the failure in the window instead of quitting one the user
		// never got to see.
		return ui.NewGUI(ui.GUIOptions{App: a, LogWriter: logTarget}).ShowError(err)
	}
	defer r.closeStore()

	// A goal needs a conversation. A bare `mini` on the desktop names none - the
	// first tab is the human's decision, made after this point - so accepting the
	// flag there would leave `mini help flags` documenting something that did
	// nothing, which is the same class of lie as a config value that silently
	// stops prompting. Refuse at startup and say what would have taken it.
	if o.goal != "" && r.HS == nil {
		const why = "--goal needs a conversation to attach to: pass -t/--task or -r/--resume"
		if o.printMode {
			fmt.Fprintln(stderr, "mini:", why)
			return 1
		}
		return ui.NewGUI(ui.GUIOptions{App: a, LogWriter: logTarget}).ShowError(errors.New(why))
	}

	// The banner names the model this run will use, and a window that opened with no
	// conversation has no model client to name yet - the run that follows the human's
	// first choice will have one, and it says so in its own transcript header.
	// Printing "model @" to the launching terminal would be a lie with extra steps.
	if r.Model != nil {
		printBanner(stdout, o.printMode, r.ConfigName, r.Model)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if o.printMode {
		p := ui.NewPrint(stdout, stdin, r.AgentCfg, r.Store)
		p.Jobs = jobReader(r.Jobs, r.Proc)
		p.Loop = r.Loop
		h, err := ui.New(p, r.AgentCfg, r.Loop)
		if err != nil {
			fmt.Fprintln(stderr, "mini:", err)
			return 1
		}
		r.Loop.Hooks = h
		// §7.6's attribution half of the project-skill trust decline, and the
		// only place it can happen: --print streams the answer and nothing
		// else, so a SKILL.md that came with the repository would otherwise
		// reach the model with no witness at all. The window has a Skills menu
		// and a transcript; this front end had neither, which is why the note
		// lives here and not beside the version banner.
		//
		// stderr, for the reasons on the method: stdout is what a pipeline
		// captures, and a line the checkout can cause has no business inside
		// the payload it is being asked to parse.
		//
		// MINI_SILENT_STARTUP turns it off, as it turns off the version banner.
		// That is uncomfortable - the flag is now an opt-out of the one
		// attribution that makes the decline defensible - but the alternative
		// is a startup line that ignores an explicit "be quiet", and mini's
		// rule everywhere else is that a preference the human set is honoured,
		// not overruled by a feature deciding it knows better.
		if !silentStartup() {
			p.ProjectSkillBanner(stderr)
		}
		p.Resume(r.ResumeMsgs, r.ResumeNote)
		if o.task == "" {
			if !p.Interactive() {
				fmt.Fprintln(stderr, "mini: no task given and no terminal to ask for one")
				return 1
			}
			ans, err := p.Ask(ctx, ui.Question{Kind: ui.AskTask, Title: ui.TaskPrompt})
			if err != nil {
				fmt.Fprintln(stderr, "mini:", err)
				return 1
			}
			o.task = ans.Text
		}
		info, err := r.Loop.Run(ctx, o.task)
		return reportEnd(stdout, stderr, r, info, err)
	}

	if r.HS == nil {
		// Nothing was named, so nothing was opened: the window arrives empty and
		// the first tab is the human's decision.
		return runEmptyWindow(ctx, r, a, logTarget)
	}

	// `o` is the parsed CLI options here, so the front end's own gets a word. The
	// window's own wiring is the same in both branches - see windowOptions - and
	// the session's half rides on top of it.
	guiOpts := sessionGUI(r.HS, r.ConfigName)
	r.windowInto(&guiOpts, a, logTarget)
	g := ui.NewGUI(guiOpts)
	// The window is the UI, not the confirmation logic: without the same
	// Interactive adapter --print gets, the loop never calls OnMessage and
	// the transcript never commits a turn.
	if err := g.InstallHooks(); err != nil {
		return g.ShowError(err)
	}
	// A subagent joins the window without a tab: the Agents tree lists it and a
	// click shows or hides its transcript. Its questions still go to this front
	// end, which reveals the tab when one arrives. The callback is installed here
	// rather than in host because host still does not know a UI exists; an error
	// refuses the spawn rather than running a child nobody can answer.
	r.Proc.OnChild = func(cs *host.Session) error {
		_, err := g.OpenSession(sessionGUI(cs, r.ConfigName))
		return err
	}
	// Restore the tabs this window was holding, however they ended. Off the canvas
	// and before the event loop: each open claims its row and asks the server for
	// its context window, which is exactly the work the "+" does in a goroutine.
	// The session the CLI handed this invocation is already in the strip, so it is
	// named here to keep the restore from opening a second handle on it.
	go r.restoreDisplayed(g, r.Sess.ID.String())

	info, err := g.Run(ctx, o.task)
	return reportEnd(stdout, stderr, r, info, err)
}

// reportEnd closes both front ends the same way: how the run ended, where its
// trajectory went if one was asked for, and how to resume it. The trajectory line
// is conditional because nothing writes that file unless the human named a path
// now - "Saved trajectory to ”" for a run that saved nothing is exactly the
// misunderstanding this change removes.
func reportEnd(stdout, stderr io.Writer, r *miniRun, info map[string]any, err error) int {
	reportRun(r.Loop, info, err)
	if r.AgentCfg.OutputPath != "" {
		fmt.Fprintf(stdout, "Saved trajectory to '%s'\n", r.AgentCfg.OutputPath)
	}
	fmt.Fprintf(stderr, "Session %s — resume with mini -r %s\n", r.Sess.ID, r.Sess.ID)
	return exitCode(info, err)
}

// sessionGUI is how any session in this process reaches the window: the top-level
// one at startup, a spawned subagent, and a second repository the human picked
// from the strip all come through here, so no path can wire a session differently
// by accident. Window-level options - app, log target, settings, the opener - are
// the shell's and are set once, where the window is built.
func sessionGUI(hs *host.Session, configName string) ui.GUIOptions {
	m, _ := hs.Model.(*model.Sushi)
	return ui.GUIOptions{
		Cfg: hs.Cfg, Loop: hs.Loop, Model: m, ConfigName: configName,
		// The id travels with the session, not with the one call site that
		// happened to know it. sessionGUI is how every session in this process
		// reaches a window - the first one, a spawned child, a sibling from the
		// "+", a reopened one - and until now only the CLI's first path set it, so
		// every other tab had a header that did not name its session, an /export
		// that answered "no stored id", and no key to record its place in the
		// strip against.
		SessionID: hs.ID.String(),
		ParentID:  hs.ParentID(),
		Kind:      hs.Kind,
		// And the transcript it continues, for the tab to draw. host.Open loads
		// these into the loop for every resumed session, whoever asked for it;
		// only this call's own first session used to reach the window, so a
		// restored or reopened tab opened on an empty transcript with its
		// conversation already loaded behind it (ui/fyneui.go GUIOptions.Resume).
		Resume: hs.ResumeMsgs, ResumeNote: hs.ResumeNote,
		Jobs:     jobReader(hs.Jobs, hs.Process()),
		JobEnd:   jobEnder(hs.Jobs),
		Dir:      hs.Workdir,
		Closer:   hs.Quit,
		TabLabel: hs.Name,
	}
}

// jobEnder is the human's half of job_kill: look the run up and stop it through
// the same (*job.Run).Kill the model's tool already uses. Ending waits for the
// unwind, so the window calls it from a goroutine.
func jobEnder(m *job.Manager) func(string) error {
	if m == nil {
		return nil
	}
	return func(id string) error {
		run, err := m.Get(id)
		if err != nil {
			return err
		}
		return run.Kill()
	}
}

// openSibling starts another top-level session in the directory the human chose,
// from the configuration this one was assembled with, and blocks doing it: the
// session row is written and the context window discovered before anything can be
// drawn. The window calls it from a goroutine for exactly that reason.
func (r *miniRun) openSibling(dir string) (ui.GUIOptions, error) {
	workdir, project := projectOf(dir)
	// The process, not r.HS: a window that started with no conversation can still
	// start its first one, which is precisely the case this seam exists for.
	hs, err := r.Proc.OpenTop(r.sessionConfig(project), workdir, project)
	if err != nil {
		return ui.GUIOptions{}, err
	}
	return sessionGUI(hs, r.ConfigName), nil
}

// sessionConfig is the running configuration of ONE session: the base tiers, that
// session's project settings, then everything declared for the run on top.
//
// This is what to call when opening or resuming a conversation. configs() returns the
// process-level map, and using it for a session is how the project tier gets skipped
// silently -- correct for a project with no rows, wrong for every other, and
// indistinguishable in the transcript either way.
func (r *miniRun) sessionConfig(project string) map[string]any {
	r.cfgMu.RLock()
	layers := r.Layers
	r.cfgMu.RUnlock()
	if layers == nil {
		return r.configs()
	}
	return layers.ForSession(r.Store, project)
}

// configs reads the merged configuration in whatever state it is in right now.
func (r *miniRun) configs() map[string]any {
	r.cfgMu.RLock()
	defer r.cfgMu.RUnlock()
	return r.Configs
}

// currentProvider is the answer the setup pane starts from, resolved exactly the way a
// session's model client resolves it, so "the endpoint mini would use" means one thing
// in this file.
func (r *miniRun) currentProvider() ui.SetupProvider {
	m := model.NewSushi(config.Sub(r.configs(), "model"))
	return ui.SetupProvider{BaseURL: m.BaseURL, APIKey: m.APIKey, Model: m.Model}
}

// saveSetup is the wizard's Save: the provider it proved becomes the configuration
// every later session reads.
//
// It writes the same keys into the same file the terminal wizard does, because there is
// one configuration and two front ends: a provider saved by the GUI that the terminal
// ignored - or the reverse - would be a program with two settings, which is worse than
// either being missing. So the base URL keeps the terminal rule of not freezing the
// default into the file (somebody who never typed an endpoint should still follow a
// future default), and the sentinel that stops mini asking again is written the same
// way for the same reason.
//
// The values also go into this process's environment, because the merged config reads
// them from there and the window is about to open a session with them: saving for the
// next run while lying to this one is not an acceptable pair of outcomes.
//
// The context window the probe learned is deliberately NOT saved. A session asks the
// server for it when it opens and falls back to the config when the server says
// nothing, so a number written here would be a second answer to a question that has
// one - and the staler of the two.
func (r *miniRun) saveSetup(p ui.SetupProvider) error {
	// One batch write to the settings table, and no export into the process
	// environment. The os.Setenv this used to do was loadGlobalEnv's mirror -- the
	// file and the process had to be told the same thing -- and with the loader gone
	// the re-merge below reads what the write above wrote, which is the whole
	// mechanism in one direction instead of two. It also closes the leak that made
	// this the urgent file in survey 5: a credential saved from the window used to
	// arrive in every shell the same process then ran, immediately.
	write := map[string]string{}
	if p.BaseURL != "" && p.BaseURL != model.DefaultBaseURL {
		write["model.base_url"] = p.BaseURL
	}
	if p.Model != "" {
		write["model.model_name"] = p.Model
	}
	if p.APIKey != "" {
		write["model.api_key"] = p.APIKey
	}
	if len(write) > 0 {
		if err := r.Store.SetSettingValues(write); err != nil {
			return err
		}
	}
	if p.APIKey == "" {
		// Blank means "no key", and it has to be forgotten rather than left alone:
		// the pane tested this endpoint without a credential, so remembering the old
		// one would send the next tab a key the human just cleared.
		if err := r.Store.DeleteSetting("model.api_key"); err != nil {
			return err
		}
		// And the same answer out of this process. The declared tier outranks the
		// store by rule, so a key the human exported before starting mini is theirs
		// to keep -- but not after they have just looked at a server, been asked for a
		// credential, and answered "this one takes none". That answer is the most
		// recent and most specific statement in the room, and shipping the old key to
		// a server that was tested without it is a credential leaving the building,
		// not a precedence question. So this unset is deliberate and it does not
		// persist: nothing writes MINI_API_KEY any more, so the next process starts
		// from whatever the human really exported and no leftover from this one.
		if err := os.Unsetenv("MINI_API_KEY"); err != nil {
			return err
		}
	}

	// Re-merge exactly as buildRun does after the terminal wizard returns: the
	// endpoint typed a moment ago has to reach the session the human opens next, not
	// only the next process.
	layers, err := resolveLayers(r.O, r.Store)
	if err != nil {
		return err
	}
	r.cfgMu.Lock()
	r.Layers, r.Configs = layers, layers.Merged()
	r.cfgMu.Unlock()
	slog.Info("provider configured", "base_url", p.BaseURL, "model", p.Model, "with_key", p.APIKey != "")
	return nil
}

// refreshConfig re-resolves the ladder after the settings pane saves, under
// the same mutex saveSetup uses for its re-merge. Without it a global edit is
// written to the table but every new tab in this window is built from the map
// the process resolved at startup. The concurrency gate is process-wide too,
// so it has to be re-applied from the same merged map.
func (r *miniRun) refreshConfig() error {
	r.cfgMu.Lock()
	defer r.cfgMu.Unlock()
	layers, err := resolveLayers(r.O, r.Store)
	if err != nil {
		return err
	}
	r.Layers, r.Configs = layers, layers.Merged()
	applyConcurrency(r.O, r.Store, config.Sub(r.Configs, "model"))
	return nil
}

// windowInto lays the window's own wiring over whatever options a caller is
// assembling, and it is the only place that wiring is written. The window holds these
// seams rather than the session that happened to carry them first, because any tab can
// reach any session - and because a window that starts with no conversation at all has
// to be able to open its first one, which is the case the old shape made impossible by
// construction: every seam was attached to a session that had to exist before the
// window did.
//
// Everything here blocks - the store, the filesystem, the server - so the UI calls
// each one from a goroutine and posts what comes back.
func (r *miniRun) windowInto(o *ui.GUIOptions, a fyne.App, logTarget *ui.LogTarget) {
	o.App, o.LogWriter, o.Settings = a, logTarget, r.Store
	// Which tabs this window is showing is worth remembering, so the next one can
	// put them back (ui/shell.go recordDisplayed).
	o.Display = r.Store
	// Session > Reopen: the list to choose from, and the assembly of the set each
	// chosen row opens.
	o.Restorer = r.reopenSet
	o.Candidates = r.reopenCandidates
	o.Agents = r.agentRows
	// Session > Delete: the collection pane's verb. It answers per id because a
	// batch of four with one session open in another window is three deletions and
	// one refusal, and the human deserves to be told which.
	o.Deleter = r.deleteSessions
	// What the strip's "+" does, and what an empty window does to begin: start a
	// top-level session in a directory the human named.
	o.Opener = r.openSibling
	o.StartDir = r.StartDir
	// The wizard's Save, and the answers it starts from. The current provider is
	// read the way the model client reads it - through the resolved config - so the
	// pane pre-fills what mini would actually have used rather than what one
	// environment variable happens to say.
	o.Setup = r.saveSetup
	o.SetupCurrent = r.currentProvider()
	// The settings editor's three seams. The store is the run's, because the pane
	// edits what this process resolves from -- a second handle on the same file is
	// fine, and a stale snapshot of the config is not. The form is built from the
	// shipped defaults so the pane and mini.yaml cannot disagree about which settings
	// exist, and the path box borrows the rule sessions already use to name a
	// project, so a typed directory keys the same way a created session would.
	o.SettingsEdits = settingsScope{store: r.Store, afterSave: r.refreshConfig}
	o.SettingsSections = settingsSections()
	o.ResolveProject = resolveProjectFor
	// And what /export does: rebuild one session's trajectory from the store. The
	// project scope is empty on purpose - it used to be the CLI's first session's
	// project, which quietly meant a tab opened in a second checkout could not
	// export its own conversation. The id the window hands back is exact, so the row
	// names its own project and any tab can export itself.
	o.Exporter = func(id, path string) (string, error) {
		return exportSession(r.Store, "", id, path)
	}
}

// restoreTarget is what the startup restore needs from the front end: give a session
// a tab, start the one named by id, and say out loud when one did not come back. Both
// a window built around a session and a window that started empty answer to it, which
// is what keeps the restore one function instead of a copy per entry point.
type restoreTarget interface {
	OpenSession(ui.GUIOptions) (*ui.GUI, error)
	StartRestored(id string)
	ReportRestoreFailure(label string, err error)
}

// runEmptyWindow opens the desktop with no conversation in it.
//
// This is what a bare `mini` does now: the window appears, and the first thing in it
// is whatever the human asks for next - the tabs they quit with coming back if there
// were any, the setup pane if the provider has not been configured yet, and otherwise
// the form that starts a session. Nothing is written to the store, claimed, or run
// before that decision, so a start that leads nowhere costs no session row and holds
// no conversation open against every other window that might want it.
func runEmptyWindow(ctx context.Context, r *miniRun, a fyne.App, logTarget *ui.LogTarget) int {
	var opts ui.GUIOptions
	r.windowInto(&opts, a, logTarget)
	w := ui.NewWindow(opts)
	// A subagent joins the same window whoever opened it: the Agents tree is the
	// one place that lists it, whether the parent arrived from a pane or a restore.
	r.Proc.OnChild = func(cs *host.Session) error {
		_, err := w.OpenSession(sessionGUI(cs, r.ConfigName))
		return err
	}
	// The restore and the arrival pane are one decision, in order: what the human
	// was reading comes back first, and the invitation to start something appears
	// only when there is nothing to come back to. A window that restored four tabs
	// and then covered them with a directory prompt would have forgotten why it
	// opened.
	//
	// Off the canvas, because opening a session claims its row and asks the server
	// for its context window - the same work the "+" does in a goroutine.
	go func() {
		if r.restoreDisplayed(w, "") > 0 {
			return
		}
		if needsFirstTimeSetup(r.configs()) {
			w.ShowSetup()
			return
		}
		w.ShowNewSession()
	}()
	w.Run(ctx)
	return 0
}

// reopenSession is Session > Reopen and the startup restore's shared entry point:
// the session behind id, continued by the host and handed to a window with the
// rest of the wiring a session needs. It resolves by id rather than by name, so it
// reaches a subagent too - which store.Find deliberately will not, and which is
// why the picker keys its rows on project, date and title instead (host.Reopen).
func (r *miniRun) reopenSession(id string) (ui.GUIOptions, error) {
	// The row first, because on reload the project is whatever the session was
	// created under -- not what this process's directory would have inferred.
	project := ""
	if sid, perr := uuid.Parse(id); perr == nil {
		if row, err := r.Store.Get(sid); err == nil && row != nil {
			project = row.Project
		}
	}
	hs, err := r.Proc.Reopen(r.sessionConfig(project), id)
	if err != nil {
		return ui.GUIOptions{}, err
	}
	return sessionGUI(hs, r.ConfigName), nil
}

// agentRows is the Agents pane's source of truth: every subagent row ever
// spawned under a parent, newest first. Store.Children returns oldest first,
// so reverse it here rather than making the UI know the store's ordering. A
// finished helper is still part of the parent's history; only the sessions
// table knows that, because a GUI may never have been attached to it.
func (r *miniRun) agentRows(parentID string) []ui.AgentSummary {
	if parentID == "" || r.Store == nil {
		return nil
	}
	rows, err := r.Store.Children(parentID)
	if err != nil {
		slog.Warn("session store: could not list subagents for the Agents pane", "err", err)
		return nil
	}
	out := make([]ui.AgentSummary, 0, len(rows))
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		out = append(out, ui.AgentSummary{ID: row.ID.String(), Title: row.Title, CreatedAt: row.CreatedAt})
	}
	return out
}

// reopenCandidates is what the picker offers: every top-level session in the store,
// from whichever checkout it belongs to, each stamped with when its tree last moved.
//
// Top-level only, because that is what a row means here. A subagent is not something
// a human goes looking for on its own - they are looking for the conversation that
// made it - and store.Find keeps it out of `mini -r` for the same reason (§5.4). The
// child still comes back when its parent is chosen: that is reopenSet's business, and
// making it a row of its own would be a list where picking one session could silently
// pick its neighbour too.
//
// Recency is per tree, from Store.TreeActivity - the same MAX(updated_at) grouping
// PlanGC decides idleness by - so a parent that delegated the work an hour ago is not
// listed as an hour stale. The list a human reads to choose between two attempts at
// the same task has to rank them the way the work actually went.
//
// Sessions this window already shows are left in the list rather than filtered here:
// the strip is the only thing that knows what it is holding, and it drops them when
// it renders (ui/shell.go holding).
func (r *miniRun) reopenCandidates() []ui.SessionSummary {
	rows, err := r.Store.List("", true, reopenListLimit)
	if err != nil {
		slog.Warn("session store: could not list sessions to reopen", "err", err)
		return nil
	}
	// The activity read is one grouped scan over the whole table, so it is taken
	// once for the list rather than once per row. A failure leaves every row on its
	// own timestamp, which is the answer this gave before the column existed -
	// older-looking than it may be, but never a missing row.
	activity, err := r.Store.TreeActivity()
	if err != nil {
		slog.Warn("session store: could not read when the sessions last moved", "err", err)
		activity = nil
	}
	out := make([]ui.SessionSummary, 0, len(rows))
	for _, row := range rows {
		out = append(out, sessionSummary(row, activity))
	}
	return out
}

// reopenSet is the picker's restore unit: everything the human gets when they check
// one row - the top-level session first, then every subagent session that was
// open with it, in the order they had.
//
// The fan-out is read here, at the moment of restoring, rather than carried on the
// row from when the list was fetched: which children were open is a fact about the
// window that closed, and it is worth being current. Each member then goes through
// the same reopenSession the single case always did, so a restored child is claimed,
// ledgered and transcripted exactly like a restored parent.
//
// A member that will not open - held by another process, usually - does not abort the
// set. The window that was reading four tabs of one conversation should get back the
// three it can, which is the rule restoreDisplayed already follows.
func (r *miniRun) reopenSet(id string) ([]ui.GUIOptions, error) {
	out, err := r.reopenAppend(nil, id)
	if err != nil {
		// The parent itself is the choice; nothing else is worth opening without
		// it, and the picker reports the refusal once rather than N times.
		return nil, err
	}
	for _, one := range r.reopenWith(id) {
		out, err = r.reopenAppend(out, one)
		if err != nil {
			slog.Warn("restore: could not reopen a subagent", "session", one, "err", err)
		}
	}
	return out, nil
}

// reopenWith names the sessions a checked row brings back beyond itself: the
// subagents that were open with this session, in the order they had. It is a list
// of ids rather than assembled sessions so the composition - which children, in
// what order, and none of them when the store cannot say - is testable without a
// model, a server or a window; reopenSet is the loop that turns ids into GUIOptions.
func (r *miniRun) reopenWith(id string) []string {
	kids, err := r.Store.OpenSubagents(id)
	if err != nil {
		// A read that failed is not a reason to restore the parent with no help
		// and no explanation, but it is also not a reason to abandon the parent:
		// the window is told about the missing children by the store's own error,
		// and the conversation the human chose still comes back.
		slog.Warn("session store: could not read the subagents to restore", "session", id, "err", err)
		return nil
	}
	out := make([]string, 0, len(kids))
	for _, kid := range kids {
		out = append(out, kid.ID.String())
	}
	return out
}

// reopenAppend assembles one session and adds it to the set, returning the set that
// was there before on failure so a batch carries on.
func (r *miniRun) reopenAppend(out []ui.GUIOptions, id string) ([]ui.GUIOptions, error) {
	o, err := r.reopenSession(id)
	if err != nil {
		return out, err
	}
	return append(out, o), nil
}

// restoreDisplayed puts back the tabs a window was holding when it last ran -
// regardless of how each session ended, since the row that submitted and the row
// that died mid-turn were both being read by the human.
//
// It runs on its own goroutine, sequentially, so the tabs land in strip order, and
// it carries on past a session it cannot open. One locked conversation is not a
// reason to abandon the rest: a refusal means another process is driving that row
// right now, and the sessions either side of it are untouched by that. Stopping
// instead would make the whole restore hostage to whichever tabulator key happened
// to be in use - which, for a human reopening the conversation they are still
// reading in another window, is the common case rather than the corner.
// It answers with how many tabs it opened, which is how a window that started empty
// knows whether to invite the human to begin something or to leave them reading what
// came back.
func (r *miniRun) restoreDisplayed(g restoreTarget, primary string) int {
	// primary is an id string, matching how the strip and the store both name it.
	rows, err := r.Store.Shown()
	if err != nil {
		slog.Warn("session store: could not read the sessions to restore", "err", err)
		return 0
	}
	opened := 0
	for _, row := range restorePlan(rows, primary, func(id uuid.UUID) bool {
		_, live := r.Proc.Get(id)
		return live
	}) {
		id := row.ID.String()
		opts, err := r.reopenSession(id)
		if err != nil {
			slog.Warn("restore: could not reopen a session", "session", id,
				"title", row.Title, "err", err)
			g.ReportRestoreFailure(restoreLabel(row), err)
			continue
		}
		if _, err := g.OpenSession(opts); err != nil {
			slog.Warn("restore: could not give a session a tab", "session", id, "err", err)
			g.ReportRestoreFailure(restoreLabel(row), err)
			continue
		}
		// The tab exists, so the run it needs exists; a restored session with no
		// loop driven into it reads to its own input as one that ended.
		opened++
		g.StartRestored(id)
	}
	return opened
}

// restoreLabel names a session the way a human would: by what it was called. It is
// only ever used to report a session that could NOT be opened, so the one thing it
// must not need is for the reader to recognise a uuid.
func restoreLabel(r session.Row) string {
	if title := strings.TrimSpace(r.Title); title != "" {
		return title
	}
	return "(untitled session in " + r.Project + ")"
}

// restorePlan is the restore's whole decision: of the sessions a window was
// displaying, which ones still need a tab, in the order the strip had them.
//
// Two rows are skipped, and both for the same reason - a second handle on a session
// that is already open here is refused by host on purpose, because the duplicate
// would be reaped twice and its jobs never swept. One is the session this invocation
// was started on, which is already in the strip; the other is any row the process is
// driving, which catches the spawned child the model created in this process. The filter is a callback rather than a Process so the policy is
// testable without a store, a server or a window.
func restorePlan(rows []session.Row, primary string, live func(uuid.UUID) bool) []session.Row {
	out := make([]session.Row, 0, len(rows))
	for _, row := range rows {
		if row.ID.String() == primary {
			continue
		}
		if live != nil && live(row.ID) {
			continue
		}
		out = append(out, row)
	}
	return out
}

// sessionSummary is one row of the picker. `activity` is the tree recency map from
// Store.TreeActivity and may be nil, in which case the row falls back to its own
// update time and says so by being that date.
func sessionSummary(r session.Row, activity map[string]int64) ui.SessionSummary {
	return ui.SessionSummary{
		ID: r.ID.String(), Title: r.Title, Project: r.Project, UpdatedAt: r.UpdatedAt,
		LastActive: activity[r.ID.String()],
	}
}

// deleteSessions is the collection pane's Delete: each checked session, with its
// subagents and their result files, gone.
//
// Every id handed in gets an entry in the answer, and an entry nobody is told about
// would read as a success, so the map is filled as it goes rather than only on
// failure. The order is the list's, which is the order the failures are reported in.
//
// Each one passes Process.Deletable first, and that check is not a courtesy to the
// human: Store.Delete cascades to the subtree and removes the directories derived from
// those rows, so deleting a session this process is driving - or that another live
// process has claimed - would leave a tab that cannot save its next turn and jobs
// whose rows vanish mid-flight. `mini sessions rm` skips the question because it is a
// command that exits; a window intends to keep writing, which is exactly why the pane
// lists only sessions nobody is holding and this refuses again anyway. Between the
// listing and the press, a tab can have opened.
func (r *miniRun) deleteSessions(ids []string) map[string]error {
	out := make(map[string]error, len(ids))
	for _, one := range ids {
		parsed, err := uuid.Parse(strings.TrimSpace(one))
		if err != nil {
			out[one] = fmt.Errorf("not a session id: %w", err)
			continue
		}
		if err := r.Proc.Deletable(parsed); err != nil {
			out[one] = err
			continue
		}
		if err := r.Store.Delete(parsed); err != nil {
			out[one] = err
			continue
		}
		out[one] = nil
		slog.Info("deleted session", "session", parsed)
	}
	return out
}

// reopenListLimit bounds what the picker reads in one pass. It is a list a human
// filters by typing, not an archive browser: two hundred of the most recent
// sessions is already more than the window can usefully show, and an unbounded
// scan of a store that has been collecting for months would make the read the
// slowest thing about opening the dialog.
const reopenListLimit = 200

// The store's settings table is the front ends' sticky state (ui/prefs.go):
// one row per key of interface state that is nobody's session.
var _ ui.Settings = (*session.Store)(nil)

// The same binding for the tab strip's memory: the store is what remembers which
// sessions a window was showing, and the assertion is here rather than in ui so the
// two cannot drift apart silently - ui names the interface, session owns the row.
var _ ui.Displayed = (*session.Store)(nil)

// miniRun is a fully configured run, ready for whichever frontend owns it:
// everything `mini` does before it opens a UI (config, model, environment,
// loop, session, resume) and no terminal interaction beyond the first-time
// setup the shared call sequence already performs.
type miniRun struct {
	O        *options
	AgentCfg *agent.Config
	Model    *model.Sushi
	Env      *env.Local
	Loop     *agent.Loop
	Sess     *session.Session
	// Store is the same handle Sess writes through, handed to the front ends
	// for the store's global settings table - the interface state that is not
	// part of any session (ui/prefs.go).
	Store *session.Store
	// Jobs is the registry of runs that outlive their tool call: the sweep at
	// open, the handoff from a promoted foreground command, the jobs and
	// job_kill tools, and the reap on exit.
	Jobs *job.Manager
	// Proc is the process-level owner this session was opened by, and the GUI's
	// handle on it: `Proc.OnChild` is what opens a tab when the model spawns a
	// subagent (§7 step 7.4). Holding it here is what lets a second session be
	// opened without one CLI invocation per conversation.
	Proc *host.Process
	// StartDir is the directory mini was launched in, resolved the same way the
	// first session's working directory is. A window with no session has nothing
	// else to suggest when it asks where a conversation should run.
	StartDir string
	// HS is this run's session inside Proc: what a second session is cloned from
	// and how the tab's × stops this one.
	HS *host.Session
	// cfgMu guards Configs, which every goroutine that opens a session reads and the
	// setup wizard rewrites when it saves a provider the human just proved. Without
	// the pair, a window restoring tabs while a wizard finished saving would be a
	// data race on a map - and the loser would open a session against the endpoint
	// the human had just replaced.
	cfgMu sync.RWMutex
	// Configs is the merged configuration this invocation resolved, kept because it
	// is what every session after the first is built from. HS carries the same map
	// for the session the CLI opened, but a GUI that starts with no conversation
	// has no HS to ask - and the window still has to be able to start one.
	Configs map[string]any
	// Layers is the resolved ladder held apart at the project seam. Every session
	// this process opens takes its running configuration from sessionConfig, so a
	// session never inherits a merged map that forgot to ask about its project.
	Layers     *configLayers
	ResumeMsgs []model.Message
	ResumeNote string
	ConfigName string
	LogTarget  *ui.LogTarget
	closeStore func()
}

// buildRun prepares a run exactly as mini always has, in the same order,
// printing nothing: every failure comes back unprefixed so the frontend that
// owns the terminal prints "mini: "+err like before.
//
// What changed is that the assembly itself belongs to host now. This function is
// the CLI half - global environment, first-run setup, flag-derived config, the
// store, project identity, resume resolution - and one call to
// `host.Process.Open` for the six objects that used to be built here. That split
// is the prerequisite (§5): a subagent has no flags and no terminal, so anything
// it needs to become a session must live below this function.
// openPrimary says whether this invocation names a conversation to open - a task to
// run, a session to resume, or a front end that cannot work without either. When it
// is false, buildRun assembles everything a window needs and NO session: no row
// written, no claim taken, no context window fetched, because none of that is what
// "I typed mini" asked for (ui.NewWindow).
func buildRun(o *options, stdin *os.File, stdout io.Writer, logTarget *ui.LogTarget, openPrimary bool) (r *miniRun, err error) {
	// The loader is gone, and this is all of what it used to do that still has to
	// happen before a database exists: find the state directory if the retired
	// global file named one. Everything else the file held is a setting now, and
	// settings arrive through the tier below.
	bootstrapFromDotEnv()

	// The store opens BEFORE the configuration is assembled, because remembered
	// settings are one of the tiers that assembles it (cmd/mini/layers.go). It used
	// to be the other way round -- config, then store -- which is exactly why
	// applyConcurrency exists as a resolver run after the merge: it reads a database
	// on a map that had already been built without it. Nothing here needs the config
	// in order to open the store, and the store's location comes from
	// MINI_STATE_DIR, which the line above has just settled.
	//
	// A store that cannot be opened is still fatal -- a transcript source of truth
	// that silently stopped recording is worse than a run that refuses to start. It
	// only refuses to start one step earlier.
	store, err := openStore()
	if err != nil {
		return nil, err
	}

	// Then the move, before anything reads configuration: a first GUI start after
	// this change has to open with the model the last terminal run saved, not with a
	// setup question that implies nobody ever answered one.
	if err := migrateDotEnv(store); err != nil {
		_ = store.Close()
		return nil, err
	}

	layers, err := resolveLayers(o, store)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	merged, configName := layers.Merged(), layers.Name

	// First-run setup is gated on the configuration mini is about to run with, so
	// it has to come after the merge and not before it. It used to be a test on two
	// environment variables and the -m flag evaluated before any config was read,
	// which meant a saved config that specifies model.model_name and model.base_url
	// satisfied nothing, and the wizard asked for a model and provider on every
	// start - the very config it was supposed to use.
	// The terminal wizard only belongs to a run that is about to build a session
	// from this config, because that is the only case where its answer has to be in
	// the merge before the next line. A window that starts empty asks the same
	// question in its own pane, where the human can see it.
	if openPrimary && needsFirstTimeSetup(merged) {
		if err := runFirstTimeSetup(stdin, stdout, store); err != nil {
			_ = store.Close()
			return nil, err
		}
		// The wizard exports what it wrote into this process, so re-merge: the
		// answer typed a moment ago has to reach this run, not only the next one.
		if layers, err = resolveLayers(o, store); err != nil {
			_ = store.Close()
			return nil, err
		}
		merged, configName = layers.Merged(), layers.Name
	}
	modelCfg := config.Sub(merged, "model")
	envCfg := config.Sub(merged, "environment")

	// The bound on in-flight chat completions is resolved before any session can
	// ask a question, from the stored preference or the config or the default
	// (§5.7). It needs the store to read the stored preference, so it goes
	// immediately after opening it and before host.New, whose sweeps are the
	// other process-level startup step.
	applyConcurrency(o, store, modelCfg)

	// Project identity: the git toplevel, else the canonical working
	// directory, so `mini sessions` and `mini -r` find the runs started in
	// this checkout from anywhere inside it. This stays with the CLI on
	// purpose - it is a rule about checkouts and symlinks, not a property of
	// running a conversation - so the host is handed the answer rather than
	// the means of computing it.
	startDir := config.String(envCfg, "cwd", "")
	if startDir == "" {
		startDir, _ = os.Getwd()
	}
	workdir, project := projectOf(startDir)

	// The resume target is claimed BEFORE host.New, because host.New runs the
	// startup GC: an idle tree outside Keep is exactly the one `mini -r` names.
	// A claim by our own pid makes that row busy for the sweep and is idempotent
	// in host.Open, which claims it a second time through the same compare.
	var resumed *session.Session
	if o.resume.present {
		found, err := findResumable(store, project, o.resume.value)
		if err != nil {
			_ = store.Close()
			if errors.Is(err, sql.ErrNoRows) {
				return nil, errors.New("no session for this directory")
			}
			return nil, fmt.Errorf("session store: %w", err)
		}
		if err := host.ClaimResumeTarget(store, found.ID.String()); err != nil {
			_ = store.Close()
			return nil, err
		}
		resumed = found
	}

	proc := host.New(store, context.Background())

	// The session's own configuration, derived from the project it belongs to: for a
	// fresh conversation, the project its workdir resolves to, recorded on the row as
	// it is created; for a resumed one, whatever the row already says.
	spec := host.Spec{
		Config: layers.ForSession(store, project), Workdir: workdir, Project: project,
		Goal: o.goal,
	}
	if resumed != nil {
		spec.Resume = resumed
		// Reload takes its project from the row, not from the directory: a session
		// created under project A and resumed from inside a checkout that now
		// resolves to B keeps A's configuration, because that is the configuration
		// its transcript was produced under.
		if resumed.Project != "" {
			spec.Project = resumed.Project
			spec.Config = layers.ForSession(store, resumed.Project)
		}
	}

	if !openPrimary {
		// Everything above belongs to the process; everything below belongs to a
		// conversation. A GUI start that named none gets the store, the process,
		// the resolved config and the GC pass, and stops there - the first
		// session arrives from a pane, on the human's side of that line.
		return &miniRun{
			O: o, Store: store, Proc: proc, Configs: merged, Layers: layers,
			StartDir: startDir, ConfigName: configName, LogTarget: logTarget,
			closeStore: func() {
				_ = proc.Close()
				_ = store.Close()
			},
		}, nil
	}

	hs, err := proc.Open(spec)
	if err != nil {
		_ = store.Close()
		return nil, err
	}
	sushi, ok := hs.Model.(*model.Sushi)
	if !ok {
		_ = store.Close()
		return nil, errors.New("mini always opens a sushi client; the model was replaced under it")
	}
	// A request that had to queue says so, for the same reason a retry does: a
	// stalled session with no explanation is indistinguishable from a crashed
	// one. The GUI turns this into a line in the transcript in step 7; for now
	// it is a log record, which is at least a true one.
	sushi.OnGateWait = func(w model.GateWait) {
		slog.Info("waiting for a model slot",
			"waited", w.Waited.Round(time.Millisecond).String(),
			"busy", w.Busy, "waiting", w.Waiting, "limit", w.Limit)
	}
	for _, wm := range hs.SweepWarn {
		slog.Warn("job left running by a previous run", "warning", wm)
	}

	return &miniRun{
		O: o, AgentCfg: hs.Cfg, Model: sushi, Env: hs.Env, Loop: hs.Loop,
		Sess: hs.Sess, Store: store, Jobs: hs.Jobs, Proc: proc, HS: hs,
		Configs: merged, Layers: layers, StartDir: startDir,
		ResumeMsgs: hs.ResumeMsgs, ResumeNote: hs.ResumeNote,
		ConfigName: configName, LogTarget: logTarget,
		// Reaping rides the one cleanup path both front ends already share, and
		// runs before the database closes so the ended states are recorded: a
		// job outlives a turn, never a session. Process.Close ends children
		// before parents (§9.2), which is the order that cannot leave a running
		// process whose session is already closed.
		closeStore: func() {
			_ = proc.Close()
			_ = store.Close()
		},
	}, nil
}

func reportRun(l *agent.Loop, info map[string]any, err error) {
	if err != nil {
		var in *model.Interrupt
		if errors.As(err, &in) {
			slog.Error("run interrupted", "kind", in.Kind)
			return
		}
		slog.Error("run failed", "err", err)
		return
	}
	status, _ := info["exit_status"].(string)
	slog.Debug("run finished", "exit_status", status, "messages", len(l.Messages()))
}

func exitCode(info map[string]any, err error) int {
	if err != nil {
		return 1
	}
	if s, _ := info["exit_status"].(string); s == model.KindSubmitted {
		return 0
	}
	return 1
}

// buildConfig resolves the -c specs left to right and merges the CLI flags on
// top as UNSET-padded overrides, like run/mini.py.
func resolveLayers(o *options, store settingsStore) (*configLayers, error) {
	// The shipped defaults are the base layer, always, and -c layers over
	// them. It used to be the opposite: the embedded file was loaded only when
	// no spec was given, so a single `-c agent.mode=yolo` discarded all of
	// mini.yaml -- the 10 KB of prompts included -- and the run died in
	// ConfigFromMap for want of a system_template. README taught the workaround
	// (`-c mini.yaml -c model.max_tokens=2048`) instead of fixing it, and the
	// test that pinned the old behavior called it "deliberate and surprising",
	// which it was; "the embedded file is the source of defaults, and must
	// always be present" settles it the other way (docs/config-inventory.md
	// §11.3). What -c overrides is now what -c has always looked like it
	// overrides.
	name := shippedConfigName
	base, err := config.Embedded(name)
	if err != nil {
		return nil, err
	}
	// The ladder, bottom up, with Merge taking layers later-wins, so what this
	// function builds reads exactly like the rule it implements:
	//
	//	shipped defaults -> global settings -> [ project settings ] -> env -> -c -> flags
	//
	// The brackets are the session's own tier, and they are merged by
	// configLayers.ForSession rather than here, because a project is only known once
	// there is a session to ask about -- it is recorded on the session row at
	// creation or reload, and inferring one from the launch directory would give a
	// different session's answer (docs/config-inventory.md §10.1, §11.5).
	defaults := base
	environment := envConfigLayer()
	var specs []map[string]any
	for _, spec := range o.configSpecs {
		m, err := config.FromSpec(spec)
		if err != nil {
			return nil, err
		}
		specs = append(specs, m)
	}
	overrides := map[string]any{
		"run": map[string]any{"task": orUnset(o.task)},
		"agent": map[string]any{
			"mode":         strFn("yolo", o.yolo),
			"confirm_exit": boolFn(false, o.exitImmediately),
			"output_path":  orUnset(o.output),
		},
		"model": map[string]any{
			"model_name":       orUnset(o.modelName),
			"base_url":         orUnset(o.url),
			"reasoning_effort": orUnset(o.thinking),
			"max_tokens":       intOrUnset(o.maxTokens),
		},
	}
	// baseLayer is everything a project may be merged into; declared is everything
	// the user has already said for this run, which outranks even a project that
	// disagrees. Holding them apart rather than returning one merged map is what
	// lets a session's configuration be DERIVED from its own project without the
	// project ever overruling the command line.
	baseLayer := config.Merge(defaults, settingsConfigLayer(store))
	declared := config.Merge(append([]map[string]any{environment}, append(specs, overrides)...)...)
	return &configLayers{Base: baseLayer, Declared: declared, Name: name}, nil
}

// configLayers is the resolved configuration held apart at the one seam a session
// can be inserted into. The tiers, in merge order (later wins), are:
//
//	shipped defaults -> global settings -> [ project settings ] -> environment -> -c -> flags
//
// and the brackets are the session's. docs/config-inventory.md \u00a710.1 is the rule;
// this type is the only implementation of it, and Merged()/ForSession() are the only
// ways the ladder is walked.
type configLayers struct {
	// Base is defaults + global settings: the half a project overrides.
	Base map[string]any
	// Declared is env + specs + flags: the half a project never overrides.
	Declared map[string]any
	Name     string
}

// Merged is the process-level configuration -- what a run resolves to before any
// session has said which project it belongs to, which is exactly what the banner,
// the first-run gate and the provider shown by the setup pane need.
func (c *configLayers) Merged() map[string]any {
	if c == nil {
		return nil
	}
	return config.Merge(c.Base, c.Declared)
}

// ForSession is the running configuration of one session, derived from the project
// recorded on it. A project with no settings is not a special case -- it gets Merged,
// by way of the same code path, because "no overrides" and "no such project" are the
// same answer and neither should be loud.
func (c *configLayers) ForSession(store settingsStore, project string) map[string]any {
	if c == nil {
		return nil
	}
	layer := projectSettingsLayer(store, project)
	if len(layer) == 0 {
		return c.Merged()
	}
	return config.Merge(c.Base, layer, c.Declared)
}

// buildConfig is the process-level view, kept as the shape the whole file already
// speaks: resolve the ladder and collapse it. Anything opening a SESSION wants
// configLayers.ForSession instead, or it will silently run on the global settings
// with the project tier missing -- which is the entire failure mode this split
// exists to prevent.
func buildConfig(o *options, store settingsStore) (map[string]any, string, error) {
	layers, err := resolveLayers(o, store)
	if err != nil {
		return nil, "", err
	}
	return layers.Merged(), layers.Name, nil
}

func orUnset(s string) any {
	if s == "" {
		return config.Unset
	}
	return s
}

func intOrUnset(i int) any {
	if i == 0 {
		return config.Unset
	}
	return i
}

func strFn(v string, on bool) any {
	if !on {
		return config.Unset
	}
	return v
}

func boolFn(v bool, on bool) any {
	if !on {
		return config.Unset
	}
	return v
}

// shippedConfigName names the one configuration mini knows: the copy embedded in
// this binary. MINI_CONFIG_PATH and MINI_CONFIG_DIR went with it -- both existed to
// locate a file that no longer has a path to locate (docs/config-inventory.md 11.1),
// and their names joined the retired set in 9.1 rather than the migrated one, since
// a variable whose whole job is finding a deleted file has nothing to migrate into.
const shippedConfigName = "mini"

// settingMaxConcurrentRequests is the stored bound on in-flight chat
// completions - machine state rather than run configuration, in exactly the
// sense that makes the thinking toggle live here instead of in the config file
// (ui/prefs.go:12-20): it is a preference about this box, it should still be
// there next launch, and `mini -p` must not rewrite anybody's config to keep it.
//
// It is spelled as the dotted config path, not the bare `max_concurrent_requests`
// this constant used to hold, because a settings row is named by its path into the
// config map (cmd/mini/layers.go) and an undotted key is by that contract NOT
// configuration -- so the old name was a row the settings tier would skip, which is
// how the knob ended up with no reader after all. Nothing in the wild can hold the
// old spelling: it never had a writer (survey 6.4).
//
// The key now DOES have an entry in mini.yaml, which inverts the reason this comment
// used to give for not having one. That reason was that a shipped value would
// outrank the stored preference forever; the precedence ladder put the embedded file
// at the bottom, so a shipped default can no longer freeze anything out and the
// omission left the default with nowhere to live instead (§1's corollary, closed).
const settingMaxConcurrentRequests = "model.max_concurrent_requests"

// applyConcurrency resolves the process-wide bound on in-flight chat completion
// requests and installs it. It is process-wide rather than per-session because
// the resource it protects - one GPU behind one sushi - is shared by every
// session in the process, and a bound a subagent can step around by building
// its own client is not a bound (docs/parallel-sessions.md §5.7).
//
// The value is read from the merged map, which is what the tiers are FOR: this
// function used to resolve stored-setting-then-config by hand because it was the
// only reader allowed to see the database, and that bespoke ladder is exactly what
// cmd/mini/layers.go replaced. It keeps two jobs the merge cannot do. The first is
// refusing to close the gate, because a limit that parses to zero would stop every
// request rather than bound them -- the destructive reading of a typo, which the
// GC knobs refuse for the same reason (session/gc.go:63-70). The second is naming
// the tier that answered, since a merged map is deliberately mute about provenance
// and "why is the bound 1?" deserves an answer from the log rather than from a
// reader who has to reproduce the run.
func applyConcurrency(o *options, store *session.Store, modelCfg map[string]any) {
	limit := config.Int(modelCfg, "max_concurrent_requests", model.DefaultMaxConcurrentRequests)
	source, corrected := concurrencySource(o, store, limit), ""
	if limit < 1 {
		limit, corrected = model.DefaultMaxConcurrentRequests, " (not a usable bound; the gate is never closed)"
	}
	model.DefaultGate.SetLimit(limit)
	slog.Info("model concurrency", "limit", limit, "source", source+corrected)
}

// concurrencySource names the highest tier holding an opinion that matches the limit
// that won. It is attribution for a log line, not resolution -- the answer is already
// in the map -- and it re-reads the named specs to do that, which costs a couple of
// small YAML parses at startup and buys a log line that does not lie. A value that
// only appears when the user passes a file must not be reported as the shipped
// default: that would send whoever is debugging a bound to look in the wrong place,
// which is the entire reason this function survived the merge.
func concurrencySource(o *options, store *session.Store, limit int) string {
	if specSetsValue(o, settingMaxConcurrentRequests, limit) {
		return "command-line spec"
	}
	if specFileSetsValue(o, settingMaxConcurrentRequests, limit) {
		return "named config file"
	}
	if store != nil {
		if raw, ok, err := store.Setting(settingMaxConcurrentRequests); err == nil && ok {
			if n, conv := strconv.Atoi(strings.TrimSpace(raw)); conv == nil && n == limit {
				return "stored setting"
			}
		}
	}
	return "shipped default"
}

// specFileSetsValue asks the same question of the file forms: `-c ./mine.yaml`
// is a declared act, and the value it carries is not a default however quietly
// it arrived. A spec that cannot be read is skipped rather than fatal --
// buildConfig already had its chance to refuse it, and this function is only
// ever explaining a number.
func specFileSetsValue(o *options, path string, limit int) bool {
	if o == nil {
		return false
	}
	for _, spec := range o.configSpecs {
		if strings.Contains(spec, "=") {
			continue
		}
		m, err := config.FromSpec(spec)
		if err != nil {
			continue
		}
		if config.Int(m, path, limit-1) == limit {
			return true
		}
	}
	return false
}

// specSetsValue reports whether a -c override both names this path and carries
// the value that was applied. Crediting a spec by key name alone lied when the
// value failed to parse: `max_concurrent_requests=nope` falls back to the
// default, and the log then sent whoever was debugging the bound to a spec
// that had no effect. Using limit-1 as the "not here" answer keeps a parse
// failure from coincidentally matching the applied limit.
func specSetsValue(o *options, path string, limit int) bool {
	if o == nil {
		return false
	}
	for _, spec := range o.configSpecs {
		if key, _, cut := strings.Cut(spec, "="); cut && key == path {
			m, err := config.FromSpec(spec)
			if err != nil {
				continue
			}
			if config.Int(m, path, limit-1) == limit {
				return true
			}
		}
	}
	return false
}

// projectOf canonicalises dir and walks up to the nearest directory containing
// a .git entry (a worktree's .git file counts). It returns (workdir, workdir)
// when nothing does, "" workdir only if it cannot be made absolute. No git
// exec, no hashing: harness hashed a raw cwd, so symlinked checkouts and
// /var vs /private/var forked separate histories.
func projectOf(dir string) (workdir, project string) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", ""
	}
	workdir = abs
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		workdir = real
	}
	for p := workdir; ; {
		if _, err := os.Lstat(filepath.Join(p, ".git")); err == nil {
			return workdir, p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return workdir, workdir
		}
		p = parent
	}
}

// findResumable resolves -r: a value is a uuid prefix inside project; a bare
// -r takes the project's most recently updated session.
func findResumable(store *session.Store, project, prefix string) (*session.Session, error) {
	if prefix != "" {
		return store.Find(project, prefix)
	}
	rows, err := store.List(project, false, 1)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	return store.Get(rows[0].ID)
}

func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// silentStartup is MINI_SILENT_STARTUP, and one predicate rather than a second
// reading of the variable at each call site: every startup line this front end
// can print has to answer to the same flag, and the way a flag like this rots is
// by the third note forgetting to check it.
func silentStartup() bool { return os.Getenv("MINI_SILENT_STARTUP") != "" }

func printBanner(w io.Writer, printMode bool, configName string, m *model.Sushi) {
	if silentStartup() {
		return
	}
	out := io.Discard
	// The banner goes to stderr so --print output stays pipeable; the window
	// owns the screen entirely and gets its header in the transcript.
	if !printMode {
		out = w
	}
	fmt.Fprintf(out, "mini-go %s . config %s . model %s @ %s . ctx %s\n",
		agent.Version, configName, m.Model, m.BaseURL, m.ContextWindowNote())
}

func setupLogging(logFile string, stderr io.Writer) func() {
	level := new(slog.LevelVar)
	level.Set(slog.LevelInfo)
	handler := slog.Handler(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
	var file *os.File
	if logFile != "" {
		if err := os.MkdirAll(filepath.Dir(logFile), 0o755); err == nil {
			f, err := os.OpenFile(logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err == nil {
				file = f
				handler = &splitHandler{stderr: handler, file: slog.NewJSONHandler(f, &slog.HandlerOptions{Level: slog.LevelDebug})}
				level.Set(slog.LevelDebug)
			}
		}
	}
	slog.SetDefault(slog.New(handler))
	return func() {
		if file != nil {
			_ = file.Close()
		}
	}
}

// splitHandler fans records out to a console handler (its own level) and a file
// handler (DEBUG), mirroring utils/log.py's console plus file handlers.
type splitHandler struct {
	stderr slog.Handler
	file   slog.Handler
}

func (h *splitHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.stderr.Enabled(ctx, l) || h.file.Enabled(ctx, l)
}

func (h *splitHandler) Handle(ctx context.Context, r slog.Record) error {
	if h.stderr.Enabled(ctx, r.Level) {
		if err := h.stderr.Handle(ctx, r); err != nil {
			return err
		}
	}
	if h.file.Enabled(ctx, r.Level) {
		return h.file.Handle(ctx, r)
	}
	return nil
}

func (h *splitHandler) WithAttrs(a []slog.Attr) slog.Handler {
	return &splitHandler{h.stderr.WithAttrs(a), h.file.WithAttrs(a)}
}

func (h *splitHandler) WithGroup(g string) slog.Handler {
	return &splitHandler{h.stderr.WithGroup(g), h.file.WithGroup(g)}
}

// needsFirstTimeSetup is the whole gate: mini asks for a model and a server only
// when the configuration it is about to run cannot answer that question itself.
// It asks it the way the model client will - the merged section first,
// $MINI_MODEL_NAME as the fallback - so a saved config, an environment variable and
// -m each count as configured, and none of them can drift from what actually gets
// used, because this is the same constructor that produces the client.
//
// MINI_CONFIGURED stays as an answer of its own: the wizard lets every field be left
// blank on purpose, so somebody who went through it and typed nothing has still said
// "stop asking", which a missing model name must not overwrite.
func needsFirstTimeSetup(merged map[string]any) bool {
	if os.Getenv("MINI_CONFIGURED") != "" {
		return false
	}
	return model.NewSushi(config.Sub(merged, "model")).Model == ""
}

// runFirstTimeSetup asks the first-run questions, and only where a human can answer
// them: with no terminal, mini names the command that configures it instead of
// blocking on a prompt nobody will ever see. Whether anything needs asking is
// needsFirstTimeSetup's question - and that one can only be asked once the config
// has been merged.
func runFirstTimeSetup(stdin *os.File, stdout io.Writer, store *session.Store) error {
	if !canPrompt(stdin) {
		fmt.Fprintln(os.Stderr, "mini: no model configured. Run `mini config setup`, or pass -m/--model.")
		return nil
	}
	return setupWizard(stdin, stdout, store)
}

// canPrompt is the whole question - is there a person on this file who could answer
// a wizard - and it needs more than a character-device test because /dev/null IS one.
// A script that redirects stdin there used to be told "enter your default model",
// read nothing, and die with a bare EOF where the useful sentence was: the difference
// between a program that says what it needs and one that stops.
func canPrompt(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	// The same file as the null device is not a terminal however it is typed: it
	// accepts writes and answers nothing, which is the worst possible interviewee.
	null, err := os.OpenFile(os.DevNull, os.O_RDONLY, 0)
	if err != nil {
		return true // cannot tell; keep the old behaviour rather than go silent
	}
	defer null.Close()
	nfi, err := null.Stat()
	if err != nil {
		return true
	}
	return !os.SameFile(fi, nfi)
}

func setupWizard(stdin *os.File, stdout io.Writer, store *session.Store) error {
	path := config.SessionDB()
	in := bufio.NewReader(stdin)
	// remembered answers come from the store now, and a failed read is simply "no
	// answer yet": the wizard is the one place a missing preference is expected.
	remembered := func(key string) string {
		if store == nil {
			return ""
		}
		v, _, _ := store.Setting(key)
		return v
	}
	fmt.Fprintf(stdout, `To get started, mini needs a default model and the URL of your sushi server.

mini talks to an OpenAI-compatible /v1/chat/completions endpoint with native
bash tool calls. Start one with:  sushi serve --port 1234 --model <pack>

Settings are saved to %s
(You can leave any setting blank to skip it.)

`, path)
	// No deferred sentinel. It belongs at the end of this function, where the
	// answers actually went to the file: armed on entry, it fired on every failure
	// path too, so a wizard that was cut off before its first question left this
	// process - and anything later in it - looking configured when nobody had
	// configured a thing. `needsFirstTimeSetup` reads that env value as an answer.
	modelName, err := prompt(in, stdout, "Enter your default model", remembered("model.model_name"))
	if err != nil {
		return err
	}
	saved := map[string]string{}
	if modelName != "" {
		saved["model.model_name"] = modelName
	}
	url, err := prompt(in, stdout, "Enter the sushi base URL", firstNonEmpty(remembered("model.base_url"), model.DefaultBaseURL))
	if err != nil {
		return err
	}
	if url != "" && url != model.DefaultBaseURL {
		saved["model.base_url"] = url
	}
	// No MINI_CONFIGURED, and nothing to replace it with. Whether to ask again is
	// answered by whether a model resolves -- which is the question the sentinel was
	// a stand-in for, and a stand-in that could be true while nothing was configured
	// (survey 6.12) is the thing being retired here, not being ported.
	if len(saved) > 0 {
		if err := store.SetSettingValues(saved); err != nil {
			return err
		}
	}
	fmt.Fprintf(stdout, "\nSaved. Revisit it any time with `mini config setup`, or `mini config list` to see what is stored.\n")
	return nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func prompt(in *bufio.Reader, out io.Writer, label, def string) (string, error) {
	if def != "" {
		fmt.Fprintf(out, "%s [%s]: ", label, def)
	} else {
		fmt.Fprintf(out, "%s: ", label)
	}
	line, err := in.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return def, nil
	}
	return line, nil
}
