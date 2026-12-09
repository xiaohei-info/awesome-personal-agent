package sources_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/cli/client"
	"github.com/xiaohei-info/awesome-personal-agent/cli/client/clienttest"
	_ "github.com/xiaohei-info/awesome-personal-agent/cli/sources"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// 假内核只回来源登记：路由本身在 api/sources 里测，这里测 CLI 拉起程序的契约。
func apa(t *testing.T, home string, sources map[string]string, args ...string) (int, string, string) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, ok := sources[strings.TrimPrefix(r.URL.Path, "/v1/sources/")]
		if !ok {
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"code":"not_found","why":"no such source","next":"list sources"}`))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer ts.Close()
	clienttest.Key(t, home, "", ts.URL, "t")
	vars := map[string]string{"APA_HOME": home}
	var out, errb bytes.Buffer
	code := client.Main(append([]string{"source"}, args...), client.Env{Getenv: func(k string) string { return vars[k] }, UserHome: home,
		Stdin: strings.NewReader("code-1\n"), Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient})
	return code, out.String(), errb.String()
}

// `apa source auth <id>`：附带拉取程序在登记的 credentials_path 里以 `auth <credentials_path>` 运行，继承标准输入输出；不是 pull 类型的不启动（附录 B.1）。
func TestSourceAuthRunsBundledProgram(t *testing.T) {
	home := t.TempDir()
	prog := filepath.Join(t.TempDir(), "fake-source")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nread line\necho \"$1 $line\" > /dev/stdout; echo \"$2\" > arg\npwd > cwd\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	failing := filepath.Join(t.TempDir(), "failing-source")
	if err := os.WriteFile(failing, []byte("#!/bin/sh\necho denied >&2\nexit 2\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	creds := filepath.Join(home, "sources", "src_ok")
	reg := map[string]string{
		"src_ok":     `{"id":"src_ok","type":"pull","command":"` + prog + `","credentials_path":"` + creds + `","enabled":true}`,
		"src_nocred": `{"id":"src_nocred","type":"pull","command":"` + prog + `","enabled":true}`,
		"src_bad":    `{"id":"src_bad","type":"pull","command":"` + failing + `","credentials_path":"` + filepath.Join(home, "sources", "src_bad") + `","enabled":true}`,
		"src_tool":   `{"id":"src_tool","type":"script","command":"` + prog + `","enabled":true}`,
		"src_hook":   `{"id":"src_hook","type":"webhook","enabled":true}`,
	}

	code, out, errOut := apa(t, home, reg, "auth", "src_ok")
	if code != 0 || strings.TrimSpace(out) != "auth code-1" {
		t.Fatalf("auth: %d %q %q", code, out, errOut)
	}
	if b, err := os.ReadFile(filepath.Join(creds, "arg")); err != nil || strings.TrimSpace(string(b)) != creds {
		t.Fatalf("credentials_path arg: %q %v", b, err)
	}
	if b, err := os.ReadFile(filepath.Join(creds, "cwd")); err != nil || !strings.HasSuffix(strings.TrimSpace(string(b)), filepath.Join("sources", "src_ok")) {
		t.Fatalf("cwd: %q %v", b, err)
	}
	if code, _, errOut := apa(t, home, reg, "auth", "src_bad"); code != domain.ExitUnclassified || !strings.Contains(errOut, "denied") {
		t.Fatalf("failing program: %d %q", code, errOut)
	}
	for _, id := range []string{"src_tool", "src_hook", "src_nocred"} {
		if code, _, _ := apa(t, home, reg, "auth", id); code != domain.ExitUsage {
			t.Fatalf("%s: %d", id, code)
		}
	}
	if code, _, _ := apa(t, home, reg, "auth", "src_none"); code != domain.ExitNotFound {
		t.Fatalf("unknown: %d", code)
	}
	for _, args := range [][]string{{}, {"auth"}, {"auth", "a", "b"}, {"auth", "--x"}, {"bogus"}} {
		if code, _, _ := apa(t, home, reg, args...); code != domain.ExitUsage {
			t.Fatalf("%v: %d", args, code)
		}
	}
}

// `apa source propose <event> [--into P | --related I]`: each flag maps to its own field of the request body, and the two
// cannot be combined; a refused combination never reaches the kernel (appendix B.1).
func TestProposeMapsIntoAndRelatedToTheRequestBody(t *testing.T) {
	for _, c := range []struct {
		name string
		args []string
		code int
		body string
	}{
		{"plain", []string{"sev_1"}, 0, ""},
		{"into", []string{"sev_1", "--into", "itm_p"}, 0, `{"into":"itm_p"}`},
		{"related", []string{"sev_1", "--related", "itm_r"}, 0, `{"related":"itm_r"}`},
		{"both", []string{"sev_1", "--into", "itm_p", "--related", "itm_r"}, domain.ExitUsage, "-"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := "-"
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if r.Method != "POST" || r.URL.Path != "/v1/source-events/sev_1/propose" {
					t.Errorf("request: %s %s", r.Method, r.URL.Path)
				}
				got = strings.TrimSpace(string(b))
				_, _ = w.Write([]byte(`{"id":"sev_1","disposition":"proposed","item":"itm_new"}`))
			}))
			defer ts.Close()
			home := t.TempDir()
			clienttest.Key(t, home, "", ts.URL, "t")
			vars := map[string]string{"APA_HOME": home}
			var out, errb bytes.Buffer
			code := client.Main(append([]string{"source", "propose"}, c.args...), client.Env{Getenv: func(k string) string { return vars[k] }, UserHome: home,
				Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient})
			if code != c.code || got != c.body {
				t.Fatalf("exit %d body %q, want %d %q; stderr %s", code, got, c.code, c.body, errb.String())
			}
		})
	}
}

func TestDailyQueueMapsPaginationFlags(t *testing.T) {
	var gotPath, gotQuery string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.RawQuery
		_, _ = w.Write([]byte(`{"events":[],"remaining":0}`))
	}))
	defer ts.Close()
	home := t.TempDir()
	clienttest.Key(t, home, "", ts.URL, "t")
	vars := map[string]string{"APA_HOME": home}
	var out, errb bytes.Buffer
	code := client.Main([]string{"source", "daily-queue", "--after", "42", "--limit", "10", "--state", "queued", "--source", "src_alma"},
		client.Env{Getenv: func(k string) string { return vars[k] }, UserHome: home, Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient})
	if code != 0 || gotPath != "/v1/source-events/daily-queue" || gotQuery != "after=42&limit=10&source=src_alma&state=queued" {
		t.Fatalf("daily-queue: code=%d path=%q query=%q err=%s", code, gotPath, gotQuery, errb.String())
	}
	out.Reset()
	errb.Reset()
	if code := client.Main([]string{"source", "daily-queue", "extra"},
		client.Env{Getenv: func(k string) string { return vars[k] }, UserHome: home, Stdout: &out, Stderr: &errb, HTTP: http.DefaultClient}); code != domain.ExitUsage {
		t.Fatalf("extra arg must fail with usage: %d", code)
	}
}
