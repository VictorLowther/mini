package ui

import (
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/VictorLowther/mini/model"
)

// JobCard is what a tool card needs to know about the job its call handed off
// to. The front end deliberately does not know about the registry, the store, or
// pids: it asks one question per card and renders the answer, which is what lets
// the same card work in the GUI, in print mode, and in a test with a stub.
//
// Running is carried separately from State because the distinction the card
// makes is "still going" versus "over", and a front end that compared strings
// against a spelling owned by another package would be a rename away from
// claiming every job had finished.
type JobCard struct {
	ID         string
	State      string
	Running    bool
	ExitCode   *int
	Label      string
	Command    string
	OutputPath string
	Reason     string
	Elapsed    time.Duration
	// Kind tells a card what it is tracking. A subagent's card answers a
	// different question from a command's: not what it printed (that is in the
	// child's transcript, behind the Agents tree) but how far it has got - steps
	// taken and tokens spent.
	Kind   string
	Steps  int
	Tokens int
	Cost   float64
	// Notified reports that the run ended and nothing has told the model yet,
	// which is the difference between a card that says "completed" and one that
	// says "completed - waiting to be reported".
	Notified bool
}

// JobReader answers for one job id. found is false when the registry has no such
// job, which the card renders as "no longer tracked" rather than as a completed
// run - the honest reading of a row that was swept at a restart.
type JobReader interface {
	JobCard(id string) (card JobCard, found bool)
}

// JobLister answers the question a transcript card never has to ask, because a
// card only ever knows its own call: what is running right now, as a set. The rail
// is the first caller, and the answer costs a store read, so it is fetched off the
// canvas on the same tick that refreshes the live count and never on the paint path
// (see GUI.liveJobs for why that distinction exists).
//
// It is a separate capability rather than a method on JobReader for the same reason
// jobCounter is: a front end built against no registry - print mode, a test with a
// stub - answers the per-card question and must not be asked the set one.
type JobLister interface {
	JobCards() []JobCard
}

// jobCardLines renders a handed-off call's card. The call never completed, so
// nothing here may read like an exit status until the job has one: the first
// line is the job's state and age, the body is the live tail of the log it is
// still appending to, and the tail is bounded by the same window the model is
// given so the card cannot grow without limit while a training run writes.
func jobCardLines(c JobCard, found bool) []string {
	return jobCardBody(c, found, tailText(c.OutputPath))
}

// jobCardBody renders a job card from a tail that has already been read. It is the
// same render either way; what the split buys is that the refresh loop can read the
// log off the canvas thread and hand the bytes back to be painted, instead of the
// paint path touching the disk at all.
func jobCardBody(c JobCard, found bool, body string) []string {
	out := jobCardHead(c, found)
	out = append(out, "  output: "+c.OutputPath)
	if body != "" {
		return append(out, strings.Split(strings.TrimRight(body, "\n"), "\n")...)
	}
	if c.Running {
		return append(out, "  (no output yet)")
	}
	return out
}

// jobCardHead is the part of the card that comes from the row rather than the log.
func jobCardHead(c JobCard, found bool) []string {
	var out []string
	if !found {
		// The row is gone or was swept at a restart. Say that rather than
		// leaving a card that looks like a command which never ended.
		return []string{fmt.Sprintf("job %s: no longer tracked by this session", c.ID)}
	}
	if c.Running {
		out = append(out, fmt.Sprintf("job %s is still running (%s)", c.ID, c.Elapsed.Truncate(time.Second)))
		if c.Kind == "subagent" {
			// Progress, not prose: the parent needs to know whether the child is
			// thinking, spinning, or stuck - and its transcript is one click away
			// in its own tab.
			out = append(out, fmt.Sprintf("  %d steps \u00b7 %d tokens \u00b7 $%.2f so far",
				c.Steps, c.Tokens, c.Cost))
		}
	} else {
		head := fmt.Sprintf("job %s %s after %s", c.ID, c.State, c.Elapsed.Truncate(time.Second))
		switch {
		case c.ExitCode != nil && *c.ExitCode != 0:
			head += fmt.Sprintf(" (exit %d)", *c.ExitCode)
		case c.ExitCode != nil:
			head += " (exit 0)"
		}
		out = append(out, head)
		if c.Notified {
			out = append(out, "  ending the job has not been reported to the model yet")
		}
	}
	if c.Label != "" {
		out = append(out, "  "+c.Label)
	}
	if c.Reason != "" && c.Running {
		out = append(out, "  why: "+c.Reason)
	}
	return out
}

// pendingCardLines renders a handed-off call for a front end that may or may
// not have the registry attached. With one, the card is live: it reads the
// job's state and the tail of the log it is still writing, on every rebuild.
// Without one (print mode, a replay of a saved session), it says the same thing
// from the observation alone and stops short of pretending to be current - the
// failure mode this whole path exists to avoid is a card that reads "exit 0"
// while the job is still holding memory.
func pendingCardLines(obs observation, jobs JobReader) []string {
	if jobs != nil {
		card, found := jobs.JobCard(obs.JobID)
		if card.ID == "" {
			card.ID = obs.JobID
		}
		if card.OutputPath == "" {
			card.OutputPath = obs.Path
		}
		return jobCardLines(card, found)
	}
	out := []string{fmt.Sprintf("job %s: started from this call and still running when it returned", obs.JobID)}
	if obs.Path != "" {
		out = append(out, "  output: "+obs.Path)
	}
	return out
}

// tailText returns the tail of a file that may still be being written: the same
// window the model would be given for the same path, through the same arithmetic,
// and read once.
func tailText(path string) string {
	if path == "" {
		return ""
	}
	body, err := model.LiveView(path)
	if err != nil {
		return ""
	}
	return body
}

// logTail is one card's memory of the log it follows: the identity of the bytes it
// rendered last time, plus the text itself. It exists because the refresh loop runs
// once a second for every live card in every session of the window, and a job that
// prints nothing for a minute should cost a stat per refresh rather than a read of
// whatever it has written so far - which for a training run is a lot.
type logTail struct {
	path string
	size int64
	mod  time.Time
	text string
}

// refresh re-reads the tail only when the file says it has moved, and reports
// whether the text the card shows changed with it. Both answers matter: the second
// is what lets a card that is simply still sit there unpainted, and a repaint of the
// transcript is what makes a window feel busy when nothing is happening.
//
// Size and mtime together are as close to "these bytes are those bytes" as an
// appending log gets; a rewrite that kept both would be caught by the next tick
// anyway, since the card is re-read every second regardless.
func (t logTail) refresh() (logTail, bool) {
	if t.path == "" {
		return t, false
	}
	info, err := os.Stat(t.path)
	if err != nil {
		// Gone - swept, or never created. Only say so if the card had text.
		if t.text == "" && t.size == 0 {
			return t, false
		}
		return logTail{path: t.path}, true
	}
	if t.size == info.Size() && t.mod.Equal(info.ModTime()) {
		return t, false
	}
	body := tailText(t.path)
	return logTail{path: t.path, size: info.Size(), mod: info.ModTime(), text: body}, body != t.text
}
