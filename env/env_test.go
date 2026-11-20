package env

import (
	"testing"
)

func TestResultAsMap(t *testing.T) {
	m := Result{View: "o", OutputBytes: 2, OutputPath: "/p", ViewOffset: 1, ElidedLines: 7, Truncated: true, ViewError: "ve", ReturnCode: 2, ExceptionInfo: "e"}.AsMap()
	// The view is the text under the "output" key, so the template's
	// non-truncated branch never noticed the output moved to disk.
	if m["output"] != "o" || m["returncode"] != 2 || m["exception_info"] != "e" ||
		m["elided_lines"] != 7 || m["bytes"] != int64(2) || m["path"] != "/p" ||
		m["truncated"] != true || m["output_error"] != "ve" || m["pending"] != false {
		t.Errorf("AsMap = %#v", m)
	}
	if len(m) != 9 {
		t.Errorf("AsMap keys = %#v", m)
	}
	if _, ok := m["extra"]; ok {
		t.Error("extra must be absent unless set: the observation template branches on its presence, so an empty map is not the same as none")
	}
	// A handed-off call reports pending with no measured outcome. The template
	// reads this to leave returncode out of the observation entirely, because
	// "exit 0" for a job that is still running is a claim about work that has
	// not happened.
	pend := Result{Pending: true, View: "handed off"}.AsMap()
	if pend["pending"] != true || pend["output"] != "handed off" {
		t.Errorf("pending AsMap = %#v", pend)
	}
	withExtra := Result{Extra: map[string]any{"exception_type": "TimeoutExpired"}}.AsMap()
	if withExtra["extra"] == nil {
		t.Error("extra dropped")
	}
}

// TestTemplateVarsWithholdCredentials is the other half of adding an API key to
// mini's configuration. The whole process environment is handed to the prompt
// template engine so a user's config can reference it - which means the credential
// the setup wizard just saved is one `{{.MINI_API_KEY}}` away from being rendered
// into a prompt, sent to the server, and archived in a trajectory. Names that read as
// credentials are withheld from that map; everything else arrives unchanged, because
// a template branching on {{system}} or a user's own PATH is the reason the map
// exists.
func TestTemplateVarsWithholdCredentials(t *testing.T) {
	t.Setenv("MINI_API_KEY", "sk-should-never-be-prompted")
	t.Setenv("aws_secret_access_key", "lowercase-too")
	t.Setenv("GITLAB_TOKEN", "and-this-one")
	t.Setenv("MINI_MODEL_NAME", "qwen3:32b")
	t.Setenv("PATH_TO_SOMETHING", "/usr/bin")

	l := &Local{CWD: t.TempDir()}
	vars := l.TemplateVars()

	for _, secret := range []string{"MINI_API_KEY", "aws_secret_access_key", "GITLAB_TOKEN"} {
		if _, ok := vars[secret]; ok {
			t.Errorf("%s reached the prompt context", secret)
		}
	}
	// The non-credentials still arrive, including one whose NAME contains a
	// redacted substring in an innocent place only where it is the whole word:
	// PATH_TO_SOMETHING is kept because "KEY" is not in it.
	if got, ok := vars["MINI_MODEL_NAME"]; !ok || got != "qwen3:32b" {
		t.Errorf("an ordinary config variable was withheld: %v", vars["MINI_MODEL_NAME"])
	}
	if _, ok := vars["PATH_TO_SOMETHING"]; !ok {
		t.Error("a non-credential was withheld")
	}
	if _, ok := vars["system"]; !ok {
		t.Error("platform.uname() stopped reaching the template context")
	}
}
