//go:build e2e

package deliveryflow

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

var (
	verifyOnce sync.Once
	verifyBin  string
	verifyErr  error
)

// VerifyBin builds plugins/apa-verify once per test process (removed with the temporary directory by the OS).
func VerifyBin(t testing.TB) string {
	t.Helper()
	verifyOnce.Do(func() {
		dir, err := os.MkdirTemp("", "apa-e2e-verify-")
		if err != nil {
			verifyErr = err
			return
		}
		_, f, _, _ := runtime.Caller(0)
		cmd := exec.Command("go", "build", "-o", filepath.Join(dir, "apa-verify"), "./plugins/apa-verify")
		cmd.Dir = filepath.Join(filepath.Dir(f), "..", "..", "..")
		if out, err := cmd.CombinedOutput(); err != nil {
			verifyErr = &buildError{string(out), err}
			return
		}
		verifyBin = filepath.Join(dir, "apa-verify")
	})
	if verifyErr != nil {
		t.Fatal(verifyErr)
	}
	return verifyBin
}

type buildError struct {
	out string
	err error
}

func (b *buildError) Error() string {
	return "go build ./plugins/apa-verify: " + b.err.Error() + "\n" + b.out
}

// Profile is one apa-verify declaration profile (plugins/apa-verify declare).
type Profile struct {
	Harness  string   `json:"harness"`
	Executor string   `json:"executor"`
	Label    string   `json:"label"`
	Args     []string `json:"args"`
}

// DeclareVerify declares the profiles with `apa-verify declare` (the declarations the plugin prints), confirms each on
// the Web and opens "Decide for me" on their cards, as the owner does for unattended integration.
func (r *Rig) DeclareVerify(profiles ...Profile) {
	r.T.Helper()
	cfg := filepath.Join(r.Dir, "apa-verify.json")
	b, _ := json.Marshal(map[string]any{"profiles": profiles})
	if err := os.WriteFile(cfg, b, 0o644); err != nil {
		r.T.Fatal(err)
	}
	bin := VerifyBin(r.T)
	out, err := exec.Command(bin, "declare", "--config", cfg, "--bin", bin).Output()
	if err != nil {
		r.T.Fatalf("apa-verify declare: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var d map[string]any
		if err := dec.Decode(&d); err == io.EOF {
			break
		} else if err != nil {
			r.T.Fatalf("apa-verify declare output: %v\n%s", err, out)
		}
		r.Declare(d)
		r.SetTier(d["harness"].(string), "decide")
	}
}

// Git runs git in dir and returns its trimmed output; it fails the test on an error.
func Git(t testing.TB, dir string, args ...string) string {
	t.Helper()
	out, err := GitTry(dir, args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// GitTry runs git in dir with a fixed identity, returning its trimmed output and error.
func GitTry(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-c", "user.name=acc", "-c", "user.email=acc@example.invalid", "-c", "init.defaultBranch=main"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// BareRepo creates a bare repository whose main branch has one commit (README.md) and returns its file:// address
// and its directory.
func (r *Rig) BareRepo(name string) (remote, dir string) {
	r.T.Helper()
	dir = filepath.Join(r.T.TempDir(), name+".git")
	Git(r.T, filepath.Dir(dir), "init", "-q", "--bare", "-b", "main", dir)
	seed := r.T.TempDir()
	Git(r.T, seed, "clone", "-q", dir, ".")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("# "+name+"\n"), 0o644); err != nil {
		r.T.Fatal(err)
	}
	Git(r.T, seed, "add", "-A")
	Git(r.T, seed, "commit", "-q", "-m", "init")
	Git(r.T, seed, "push", "-q", "origin", "HEAD:main")
	return "file://" + dir, dir
}

// Commit checks branch out of remote (from the branch from when it does not exist yet, or always when rebase: the
// branch is rebuilt on from and force-pushed), writes files, commits and pushes it, returning the new head. Safe from
// the player's goroutines.
func Commit(remote, branch, from string, files map[string]string, rebase bool) (string, error) {
	dir, err := os.MkdirTemp("", "apa-e2e-work-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	if out, err := GitTry(dir, "clone", "-q", remote, "."); err != nil {
		return out, err
	}
	if _, err := GitTry(dir, "checkout", "-q", "-B", branch, "origin/"+branch); rebase || err != nil {
		if out, err := GitTry(dir, "checkout", "-q", "-B", branch, "origin/"+from); err != nil {
			return out, err
		}
	}
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			return "", err
		}
	}
	if out, err := GitTry(dir, "add", "-A"); err != nil {
		return out, err
	}
	if out, err := GitTry(dir, "commit", "-q", "--allow-empty", "-m", "work on "+branch); err != nil {
		return out, err
	}
	push := []string{"push", "-q", "origin", "HEAD:refs/heads/" + branch}
	if rebase {
		push = append(push, "--force")
	}
	if out, err := GitTry(dir, push...); err != nil {
		return out, err
	}
	return GitTry(dir, "rev-parse", "HEAD")
}

// Head is the head of branch in remote ("" when it does not exist).
func Head(remote, branch string) string {
	out, err := GitTry(os.TempDir(), "ls-remote", remote, "refs/heads/"+branch)
	if err != nil || out == "" {
		return ""
	}
	return strings.Fields(out)[0]
}

// Branch points branch of remote at the head of from (a branch with nothing of its own).
func Branch(remote, branch, from string) error {
	h := Head(remote, from)
	dir, err := os.MkdirTemp("", "apa-e2e-work-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	if _, err := GitTry(dir, "clone", "-q", remote, "."); err != nil {
		return err
	}
	_, err = GitTry(dir, "push", "-q", "origin", h+":refs/heads/"+branch)
	return err
}
