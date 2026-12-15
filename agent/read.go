package agent

import (
	"context"
	"fmt"
	"hash/fnv"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/VictorLowther/mini/env"
	"github.com/VictorLowther/mini/model"
)

// readObservation answers a `read` call, and it is the first tool whose whole
// result is the string it returns rather than the tail of a file it wrote.
//
// That distinction is why there is no sink argument here. Every other observation -
// jobs, job_kill, the handoff note - writes its text into the call's result file and
// lets phase 3 read the window back off disk, because a command's output is unbounded
// and the file is the only place the whole of it can live. A read is bounded by
// construction: model.ReadResult always fits one observation (its body is capped at
// MaxViewBytes, docs/read-tool-survey.md §6.2), so re-reading it from disk would
// create an inode to store bytes the process is already holding - and, worse, would
// re-window it through ViewOf, which keeps the LAST 100 lines. The tail is right for
// `go test` output and wrong for a file the model asked to see from the top: the
// answer would arrive with its header stripped and its first lines elided.
func (l *Loop) readObservation(action model.Action) env.Result {
	req, err := action.ReadRequestOf()
	if err != nil {
		return readFailure(err)
	}
	path, err := l.ResolvePath(action.Command)
	if err != nil {
		return readFailure(err)
	}

	// Deny is enforced here, in the tool, and not only in the confirmation gate.
	// The gate is one front end's hook: print mode runs with Hooks == nil
	// (host/host.go), and a child session's prompts bubble up to its parent's
	// Interactive (host/spawn.go:96), so a policy that lives only in
	// BeforeExecute is a policy with holes depending on how the run was started.
	//
	// Ask is deliberately NOT handled here: by the time a call has been
	// dispatched the human has already been asked, and a session with no hooks to
	// ask through treats ask the way yolo mode does - as allowed. The gate in
	// ui decides; this function only ever refuses.
	if v, why := l.Paths.Check(path); v == model.PathDeny {
		return readFailure(fmt.Errorf("%s; do not try to reach the same file through bash, which is not covered by this rule yet", why))
	}

	// Images are a third outcome for read, beside text and refusal. They are
	// checked before model.ReadFile's binary sniff because that sniff would
	// refuse a JPEG as binary; byte ranges still reach it untouched, since a
	// byte read makes no claim about what the bytes decode to.
	if !req.ByteMode {
		// A probe failure is not the answer: model.ReadFile owns the canonical
		// "no file at"/"stat" wording the model has already learned, so let it
		// report any error the probe met.
		if mime, size, err := model.ProbeImage(path); err == nil && mime != "" {
			return l.imageObservation(path, mime, size)
		}
	}

	// A file in a skill location gets the relaxed window. The decision is made
	// here, on the resolved path, and not inside model: model does not know where
	// skills live, and the field must not be reachable from anything the model
	// types - a request argument would let a call ask for a bigger read of any
	// file it liked.
	req.SkillFile = l.SkillsSet().IsSkillPath(path)
	res, err := model.ReadFile(path, req)
	if err != nil {
		return readFailure(err)
	}
	l.noteSkillUse(path)
	// The model needs nothing beside the observation: the header line IS the
	// metadata (window, unit, total) and the ledger row already carries the path
	// under `command`. One key is recorded anyway, for the other reader - a
	// collapsed tool card says which file and which window without showing the
	// body, so it needs those numbers without the text they describe. Carrying the
	// formatted line (model.ReadResult.CardLine) rather than four integers is what
	// keeps this from being a second place the window is spelled, and it is derived
	// from the same res in the same statement that formats the header, so the card
	// and the observation cannot disagree. A read that failed gets no key and so
	// keeps its full card, which is the point: the summary exists to hide file
	// contents, not errors.
	view := res.Observation()
	return env.Result{
		ReturnCode: 0,
		View:       view + l.repeatsOf(path, view),
		Extra:      map[string]any{model.ReadCardKey: res.CardLine(action.Command)},
	}
}

// supportsImages is the optional capability seam: a model client that can say
// whether it takes pixels is asked, and one that cannot says no. The read tool
// and the request builder therefore read the same value off the same client.
func (l *Loop) supportsImages() bool {
	if c, ok := l.Model.(interface{ SupportsImages() bool }); ok {
		return c.SupportsImages()
	}
	return false
}

// imageObservation answers a read of an image. A text-only model gets a result
// that names the remedy rather than an error, because an error ends the turn
// and teaches the model nothing. A successful attach leaves the bytes under
// the session's tcr directory and puts only a reference in extra: the content
// stays a string, so the store cannot turn this turn into an empty row.
func (l *Loop) imageObservation(path, mime string, size int64) env.Result {
	header := fmt.Sprintf("image %s (%s, %d bytes)\n", path, mime, size)
	card := fmt.Sprintf("read %s, image %s", path, mime)
	if !l.supportsImages() {
		return env.Result{
			ReturnCode: 0,
			View:       header + model.MediaOmitted,
			Extra:      map[string]any{model.ReadCardKey: card},
		}
	}
	if size > model.MaxImageBytes {
		return env.Result{
			ReturnCode: 0,
			View:       header + fmt.Sprintf("[image is %d bytes; the attach limit is %d. Read it with byte_offset/byte_count if you need the bytes]\n", size, model.MaxImageBytes),
			Extra:      map[string]any{model.ReadCardKey: card},
		}
	}
	ref := model.Media{Path: path, Mime: mime, Bytes: size}
	if l.Sess != nil {
		var err error
		ref, err = l.Sess.StoreMedia(path, mime, size)
		if err != nil {
			return readFailure(err)
		}
	}
	return env.Result{
		ReturnCode: 0,
		View:       header + model.MediaObservation(path, ref) + "\n",
		Extra: map[string]any{
			model.ReadCardKey:  card,
			model.MediaRefsKey: []model.Media{ref},
		},
	}
}

// ResolvePath turns a path the model typed into the file it names. It is
// exported because the confirmation gate has to ask about the SAME file the tool
// will open: a gate that resolves relative paths one way and the tool another is
// the drift env.Decompose exists to remove on the command side (env/decompose.go),
// and a prompt about `main.go` that approves /srv/other/main.go is not a prompt.
func (l *Loop) ResolvePath(p string) (string, error) {
	if filepath.IsAbs(p) {
		return p, nil
	}
	base := l.workingDir()
	if base == "" {
		return "", fmt.Errorf("read cannot resolve %q: this session has no working directory", p)
	}
	return filepath.Join(base, p), nil
}

// workingDir is what a relative path means. The Environment owns the answer
// because the Environment owns where commands run; a nil Environment is a loop
// built without one, and the process directory is the only thing left to mean.
func (l *Loop) workingDir() string {
	if l.Env == nil {
		wd, err := filepath.Abs(".")
		if err != nil {
			return ""
		}
		return wd
	}
	return l.Env.WorkingDir()
}

// readFailure is a read that did not happen. ReturnCode -1 rather than 1: the
// shell's exit codes are not available here, and 0 would be indistinguishable
// from a successful read of an empty file. The text goes in ExceptionInfo
// because that is the field the observation template renders for "this call
// failed", and the model's next turn is written from it.
func readFailure(err error) env.Result {
	return env.Result{
		ReturnCode:    -1,
		ExceptionInfo: err.Error(),
		Extra:         map[string]any{"exception_type": "ReadRefused"},
	}
}

// The repeat-read breaker.
//
// oh-my-pi instrumented this on its own sessions and wrote the number into the
// comment: "Weak models re-issue an unchanged read dozens of times (observed: 29
// bare re-reads of one file, ~645k tokens); naming the repetition breaks the loop"
// (coding-agent/src/tools/read.ts:1023-1028). A windowed read is the ideal case for
// it - the file has not changed, so the second answer is byte-identical to the first
// and every one of them is a fresh copy of the same bytes in the context, each
// re-sent on every later turn until compaction takes it.
//
// It is keyed on the CONTENT and not just the path, which is what makes it safe: a
// file that was edited is a different key, so the counter cannot tell a model that
// its fresh read is a repeat. That is also why the hash is taken over the body the
// model was actually shown rather than the file's stats - qwen-code's
// (mtime, size) fingerprint is explicitly "best-effort, not a fingerprint"
// (services/fileReadCache.ts:311-312), and a stale-file bug here would tell the
// model to stop reading a file it genuinely needs to re-read.
const (
	// repeatReadHintAt is the third identical result, following omp's threshold:
	// twice is a model checking itself, three times is a loop.
	repeatReadHintAt = 3
	// repeatReadCap bounds the tracker. A session that has read 64 distinct
	// results is not the one this helps, and the map must not grow with history.
	repeatReadCap = 64
)

// repeatReads counts identical read results for one session.
type repeatReads struct {
	mu    sync.Mutex
	count map[uint64]int
	order []uint64
}

// note records one result and returns how many times this exact body has now been
// handed to the model.
func (r *repeatReads) note(sum uint64) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.count == nil {
		r.count = map[uint64]int{}
	}
	n := r.count[sum] + 1
	r.count[sum] = n
	if n == 1 {
		if len(r.order) >= repeatReadCap {
			// Drop the oldest rather than a random entry: the entries still in
			// the map are the ones being re-read, and the one about to be
			// evicted is the one the model touched longest ago.
			delete(r.count, r.order[0])
			r.order = r.order[1:]
		}
		r.order = append(r.order, sum)
	}
	return n
}

// repeatsOf folds a result body into the tracker and returns the hint to append,
// or "" when there is nothing to say. Only successful reads are counted: an error
// repeated three times is a different problem, and telling a model "re-reading will
// not change it" about a path it has never read would be false.
func (l *Loop) repeatsOf(path, body string) string {
	h := fnv.New64a()
	// The path is in the key so two files with identical content (empty files,
	// generated stubs) do not share a counter and accuse each other of repeats.
	fmt.Fprintf(h, "%s\x00%s", path, body)
	n := l.reads.note(h.Sum64())
	if n < repeatReadHintAt {
		return ""
	}
	return fmt.Sprintf("\n[You have been given this exact output %d times. Re-reading %q will not change it: move on with what it says, or ask for a different range with from=/byte_offset=.]", n, path)
}

// readCommand is how this session should be told to look at a file: the `read`
// tool when it was given one, and the bash idiom when it was not. Every job note
// and every truncated-output warning has to pick one, so the choice lives in one
// function - a prompt that recommends `tail -n` to a session holding a windowed
// reader is recommending the thing that costs a result file.
//
// The arguments are spelled the way the model passes them (path=..., tail:true)
// rather than as a CLI invocation, because these strings are copied straight into
// a tool call and a model that reads `read -n 100 /path` will try it.
func (l *Loop) readCommand(path string, tail bool) string {
	if !l.tools().Has(model.ToolRead) {
		if tail {
			return fmt.Sprintf("tail -n %d %s", model.MaxViewLines, path)
		}
		return fmt.Sprintf("sed -n '1,%dp' %s", model.MaxViewLines, path)
	}
	if tail {
		return fmt.Sprintf("read path=%s tail:true count:%d", path, model.MaxViewLines)
	}
	return fmt.Sprintf("read path=%s count:%d", path, l.skillWindow(path))
}

// skillWindow is the line count worth naming for one path in a suggestion. A
// hint that tells a model to ask for 100 lines of a 400-line skill is a hint to
// read it in quarters, which is the behaviour the relaxed default exists to end -
// so every suggestion routes through here rather than naming the ordinary window.
// Tail reads keep the ordinary number: they ask about job logs, not skills.
func (l *Loop) skillWindow(path string) int {
	if l.SkillsSet().IsSkillPath(path) {
		return model.SkillMaxViewLines
	}
	return model.MaxViewLines
}

// skillRecorder is the optional half of Recorder. The loop is not allowed to know what
// a store is - that is why Recorder, Hooks and Spawner are all seams - so use is
// reported through an interface the recorder may or may not satisfy, and a loop with
// nowhere to record simply does not record.
type skillRecorder interface {
	RecordSkillUse(dir, skill, origin string, at time.Time) error
}

// noteSkillUse records that this session opened a file inside a skill, which is the
// single event the skill lifecycle is driven from.
//
// It is recorded here, on the resolved path and at the moment the read succeeded, and
// not reconstructed later by scanning recorded command text for path-shaped substrings.
// That reconstruction is what the first version did, and it fails in both directions:
// `cat ~/.mini/skills-learned/foo/SKILL.md` through bash matches nothing because the
// stored text is the model's raw argument with the tilde unexpanded, while
// `cat > skills/builtin/x/SKILL.md` matches and records an authoring session as a read.
// A fact about behaviour belongs at the site that has the resolved path.
//
// Failure is logged rather than returned. Losing one usage row costs a skill its
// evidence for one session; failing a read the model asked for costs the session its
// work, and the read has already happened by the time this runs.
func (l *Loop) noteSkillUse(path string) {
	sk := l.SkillsSet().SkillForPath(path)
	if sk == nil {
		return
	}
	su, ok := l.Recorder.(skillRecorder)
	if !ok {
		return
	}
	if err := su.RecordSkillUse(sk.Dir, sk.Name, sk.Origin, time.Now()); err != nil {
		l.logger().Warn("could not record the use of a skill", "skill", sk.Name, "err", err)
	}
}

func runRead(l *Loop, _ context.Context, action model.Action, _ model.ToolCall, _ io.Writer) callRun {
	return callRun{res: l.readObservation(action)}
}
