package model

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// tree makes a workspace with a couple of real paths in it, so the policy is
// exercised on the strings it will actually see rather than on made-up ones.
func tree(t *testing.T) (root, outside string) {
	t.Helper()
	tmp := t.TempDir()
	root = filepath.Join(tmp, "work")
	outside = filepath.Join(tmp, "elsewhere")
	for _, d := range []string{root, outside, filepath.Join(root, "secrets")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{
		filepath.Join(root, "main.go"),
		filepath.Join(root, "secrets", "token"),
		filepath.Join(outside, "notes.txt"),
	} {
		if err := os.WriteFile(f, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root, outside
}

func TestPathPolicyCheck(t *testing.T) {
	root, outside := tree(t)
	secret := filepath.Join(root, "secrets", "token")

	tests := []struct {
		name       string
		allow, den []string
		outside    string // "" means the default, ask
		path       string
		want       PathVerdict
		wantWhy    string
	}{
		{name: "inside the workspace is free", path: filepath.Join(root, "main.go"), want: PathAllow},
		{name: "outside it asks", path: filepath.Join(outside, "notes.txt"), want: PathAsk, wantWhy: "outside the working directory"},
		{name: "outside can be allowed outright", outside: "allow", path: filepath.Join(outside, "notes.txt"), want: PathAllow},
		{name: "outside can be refused", outside: "deny", path: filepath.Join(outside, "notes.txt"), want: PathDeny},
		{
			name: "a deny entry covers the whole subtree",
			den:  []string{filepath.Join(root, "secrets")},
			path: secret, want: PathDeny, wantWhy: "deny list",
		},
		{
			name: "a deny does not reach a sibling that shares its prefix",
			den:  []string{filepath.Join(root, "sec")},
			path: secret, want: PathAllow,
		},
		{
			// The nested-allow rule (zero types.go:180-183): an allow re-opens
			// a carve-out inside a deny, and nothing else does.
			name:    "a more specific allow re-opens a carve-out",
			den:     []string{filepath.Join(root, "secrets")},
			allow:   []string{secret},
			path:    secret,
			want:    PathAllow,
			wantWhy: "allow list",
		},
		{
			name:    "an allow elsewhere does not rescue a denied path",
			den:     []string{secret},
			allow:   []string{filepath.Join(root, "main.go")},
			path:    secret,
			want:    PathDeny,
			wantWhy: "deny list",
		},
		{
			name:  "an allow whitelists outside the workspace",
			allow: []string{outside},
			path:  filepath.Join(outside, "notes.txt"), want: PathAllow,
		},
		{
			name: "a trailing separator in the config is not a different path",
			den:  []string{filepath.Join(root, "secrets") + string(filepath.Separator)},
			path: secret, want: PathDeny,
		},
		{
			name: "a relative pattern is relative to the workspace",
			den:  []string{"secrets"},
			path: secret, want: PathDeny,
		},
		{
			// Deny is matched canonically, so a symlink inside the workspace
			// cannot smuggle in a file the workspace does not cover.
			name:    "a symlink out of the workspace is judged as the file it points at",
			outside: "deny",
			path:    "symlink-out",
			want:    PathDeny,
			wantWhy: "outside the working directory",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outside := tt.outside
			if outside == "" {
				outside = "ask"
			}
			p, err := NewPathPolicy(root, tt.allow, tt.den, nil, outside)
			if err != nil {
				t.Fatalf("NewPathPolicy: %v", err)
			}
			path := tt.path
			if path == "symlink-out" {
				path = filepath.Join(root, "link")
				if err := os.Symlink(filepath.Join(filepath.Dir(root), "elsewhere", "notes.txt"), path); err != nil {
					t.Skipf("symlinks unavailable: %v", err)
				}
			}
			got, why := p.Check(path)
			if got != tt.want {
				t.Errorf("Check(%s) = %s (%s), want %s", path, got, why, tt.want)
			}
			if tt.wantWhy != "" && !strings.Contains(why, tt.wantWhy) {
				t.Errorf("reason = %q, want it to mention %q", why, tt.wantWhy)
			}
			// Every denial names why, whoever the victim is: the model paging
			// with a reason re-asks something else, and the human reading a
			// transcript can tell a policy from a missing file.
			if tt.want == PathDeny && why == "" {
				t.Errorf("a denial came back with no reason")
			}
		})
	}
}

func TestPathPolicyNilAllows(t *testing.T) {
	var p *PathPolicy
	if v, _ := p.Check("/anything/at/all"); v != PathAllow {
		t.Errorf("a nil policy = %s, want allow: no policy means no gate", v)
	}
}

// Home expansion is the one thing in the config a human will write by hand, so
// the failure mode of getting it wrong is a deny list that silently denies
// nothing.
func TestPathPolicyHomeExpansion(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	p, err := NewPathPolicy("", nil, []string{"~/.ssh"}, nil, "ask")
	if err != nil {
		t.Fatal(err)
	}
	v, why := p.Check(filepath.Join(home, ".ssh", "id_ed25519"))
	if v != PathDeny {
		t.Errorf("~/ does not expand: %s = %s (%s)", filepath.Join(home, ".ssh", "id_ed25519"), v, why)
	}
	if !strings.HasPrefix(why, home) {
		t.Errorf("reason should name the expanded path, got %q", why)
	}
}

func TestNewPathPolicyRejectsNonsense(t *testing.T) {
	if _, err := NewPathPolicy("/w", nil, nil, nil, "maybe"); err == nil {
		t.Error("an unreadable mode was accepted; a typo here would silently disable the gate")
	}
	if _, err := NewPathPolicy("/w", []string{"   "}, nil, nil, "ask"); err == nil {
		t.Error("a blank allow entry was accepted")
	}
}

// covers is segment-aware: the naive prefix version denies /tmp/source when
// configured with /tmp/src, which is the bug every path ACL has had once.
func TestCoversIsSegmentAware(t *testing.T) {
	tests := []struct {
		root, path string
		want       bool
	}{
		{"/tmp/src", "/tmp/src", true},
		{"/tmp/src", "/tmp/src/a/b", true},
		{"/tmp/src", "/tmp/source", false},
		{"/tmp/src", "/tmp", false},
		{"/tmp/src/**", "/tmp/src/a", true},
		{"", "/tmp", false},
	}
	for _, tt := range tests {
		if got := covers(tt.root, tt.path); got != tt.want {
			t.Errorf("covers(%q, %q) = %v, want %v", tt.root, tt.path, got, tt.want)
		}
	}
}

// Grant is what the confirmation prompt does when the human answers /a or /f, so it
// has to be safe while reads are being checked: a batch runs its calls concurrently
// and a human can answer a prompt while one of them is in flight. That is the whole
// reason PathPolicy carries a lock, and -race only sees it if something drives both
// sides at once.
func TestPathPolicyGrantIsSafeUnderReads(t *testing.T) {
	root, outside := tree(t)
	p, err := NewPathPolicy(root, nil, nil, nil, "ask")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := p.Check(outside); v != PathAsk {
		t.Fatalf("precondition: %v, want ask", v)
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				p.Check(outside)
			}
		}()
	}
	for i := 0; i < 50; i++ {
		p.Grant(outside)
	}
	wg.Wait()
	if v, _ := p.Check(outside); v != PathAllow {
		t.Errorf("after Grant, verdict = %v, want allow", v)
	}
}

func TestPathPolicyGrantDetails(t *testing.T) {
	root, outside := tree(t)
	p, err := NewPathPolicy(root, nil, nil, nil, "deny")
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := p.Check(outside); v != PathDeny {
		t.Fatalf("precondition: %v, want deny", v)
	}
	// Grant returns the canonical form, so the prompt can tell the human what
	// they agreed to instead of echoing their keystroke back. A trailing
	// separator is not a different answer.
	got := p.Grant(outside + "/")
	if strings.HasSuffix(got, string(filepath.Separator)) {
		t.Errorf("Grant returned %q with a trailing separator", got)
	}
	// The returned form is the canonical one the matcher stores, so on macOS it
	// is /private/var/... where the caller wrote /var/... - comparing against the
	// caller's spelling would assert the bug away. What must hold is that the
	// returned value is a fixed point: granting what was returned changes nothing.
	if again := p.Grant(got); again != got || len(p.Allow) != 1 {
		t.Errorf("Grant is not a fixed point: %q then %q, %d entries", got, again, len(p.Allow))
	}
	if v, why := p.Check(outside); v != PathAllow {
		t.Errorf("after Grant, verdict = %v (%s), want allow", v, why)
	}
	// And it does not accumulate: the reason is not tidiness but the dump, where
	// one entry repeated 200 times would outlive whatever it was explaining.
	before := len(p.Allow)
	p.Grant(got)
	if len(p.Allow) != before {
		t.Errorf("Grant duplicated an entry: %d -> %d", before, len(p.Allow))
	}
	var nilPolicy *PathPolicy
	if nilPolicy.Grant("/x") != "" {
		t.Error("Grant on a nil policy should be a no-op, not a panic")
	}
	if p.Grant("   ") != "" {
		t.Error("a blank grant was accepted")
	}
}
