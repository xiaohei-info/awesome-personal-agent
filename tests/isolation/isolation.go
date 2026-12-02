// Package isolation keeps test processes away from a live APA on this machine. Tests often run inside an Agent's
// session, so the process may inherit APA_* variables or a real APA_HOME; the CLI reads its key only from files under
// APA_HOME (§17.4), so the one thing to guard is that every APA_HOME a test uses is a temporary directory.
// Packages that start apa call Main (or Scrub) in TestMain; the shared entry points that start kernels and CLIs then use
// Env, which runs Check. Test-only: never imported by the apa binary or kernel code.
package isolation

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
)

// knob are the tests' own switches, not variables read by the CLI or the kernel; Scrub keeps them.
var knob = regexp.MustCompile(`^APA_(E2E_|TEST_|CONFORMANCE_|V[0-9]+_(BIN|PLUGIN)$)`)

// Main scrubs the environment, runs the tests and removes the temporary APA_HOME prepared for this process.
func Main(m *testing.M) int {
	home, err := Scrub()
	if err != nil {
		fmt.Fprintln(os.Stderr, "isolation:", err)
		return 2
	}
	defer os.RemoveAll(home)
	return m.Run()
}

// Scrub unsets the APA_* variables this process inherited (test switches excepted) and points APA_HOME at a new temporary
// directory, so child processes that only inherit os.Environ() cannot land in ~/.apa. It returns that directory.
func Scrub() (string, error) {
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "APA_") && !knob.MatchString(k) {
			os.Unsetenv(k)
		}
	}
	home, err := os.MkdirTemp("", "apa-test-home-")
	if err != nil {
		return "", err
	}
	os.Setenv(config.EnvHome, home)
	return home, nil
}

// Env returns os.Environ() without APA_* variables (test switches excepted), followed by extra ("K=V"). The result is
// checked first; on error the caller must not start the process.
func Env(extra ...string) ([]string, error) {
	var env []string
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "APA_") && !knob.MatchString(k) {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, extra...)
	return env, Check(env)
}

// Check refuses an environment that could reach a live deployment: APA_HOME missing or outside the system temp directory,
// or the retired APA_URL / APA_TOKEN (the CLI refuses them anyway; failing here names the test that still sets them).
// The last value of a repeated variable wins, as with exec.
func Check(env []string) error {
	last := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		last[k] = v
	}
	for _, k := range []string{"APA_URL", "APA_TOKEN"} {
		if last[k] != "" {
			return fmt.Errorf("测试环境带 %s：CLI 已不读它（见到即退出码 2）；改用 isolation.As 写钥匙文件", k)
		}
	}
	return tempHome(last[config.EnvHome])
}

func tempHome(home string) error {
	if home == "" {
		return fmt.Errorf("测试环境没有 APA_HOME，CLI 会落到 ~/.apa；先设成临时目录")
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return err
	}
	// APA_HOME may not exist yet (before init): resolve symlinks on the nearest existing parent (macOS /var -> /private/var).
	p, rest := filepath.Clean(home), ""
	for {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = filepath.Join(r, rest)
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		rest, p = filepath.Join(filepath.Base(p), rest), parent
	}
	if rel, err := filepath.Rel(tmp, p); err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("测试环境的 APA_HOME=%s 不在系统临时目录 %s 下，拒绝运行", home, tmp)
	}
	return nil
}

// As saves url + token as a named key under home, the way `apa login --as` would, and returns the global flags that
// select it (["--as", name]). Tests hand the CLI a key only through files (§17.4). The name is derived from the token,
// so repeated calls with the same token reuse one file.
func As(home, url, token string) ([]string, error) {
	if err := tempHome(home); err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte(url + "\x00" + token))
	name := "t-" + hex.EncodeToString(sum[:6])
	if err := client.WriteKeyFile(client.KeyPath(home, name), client.Credentials{URL: url, Token: token}); err != nil {
		return nil, err
	}
	return []string{"--as", name}, nil
}

// Agent saves url + token as the key of Agent name under home (keys/<name>.json): processes that run with APA_AGENT=name
// and APA_HOME=home use it, as an Agent's terminal does after `apa login --as <name>` (§17.4).
func Agent(home, name, url, token string) error {
	if err := tempHome(home); err != nil {
		return err
	}
	return client.WriteKeyFile(client.KeyPath(home, name), client.Credentials{URL: url, Token: token})
}

// CLI returns the environment and the leading global flags for running a current apa binary against url with token:
// the environment comes from Env with APA_HOME=home; the token is saved as a key under home and selected with --as.
// extra entries written the way host plugins used to ("APA_SESSION=<id>") become the global --session flag; the retired
// self-reported variables (APA_SESSION_KIND, APA_HARNESS) are dropped because nothing reads them; anything else is
// appended to the environment. token "" means no key (the CLI then uses the default login under home, if any).
func CLI(home, url, token string, extra ...string) (env, lead []string, err error) {
	var more []string
	for _, kv := range extra {
		k, v, _ := strings.Cut(kv, "=")
		switch k {
		case "APA_SESSION":
			lead = append(lead, "--session", v)
		case "APA_SESSION_KIND", "APA_HARNESS":
		default:
			more = append(more, kv)
		}
	}
	if env, err = Env(append([]string{"APA_HOME=" + home}, more...)...); err != nil {
		return nil, nil, err
	}
	if token != "" {
		as, err := As(home, url, token)
		if err != nil {
			return nil, nil, err
		}
		lead = append(as, lead...)
	}
	return env, lead, nil
}
