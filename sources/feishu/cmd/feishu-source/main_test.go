package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/sources/feishu"
)

func TestBadArgumentsExitWithConfigFailure(t *testing.T) {
	for _, args := range [][]string{{"auth"}, {"auth", "relative/feishu"}, {"auth", "/a", "b"}, {"nope"}} {
		var errb bytes.Buffer
		if code := run(context.Background(), args, nil, &bytes.Buffer{}, &errb); code != feishu.ExitAuth || !strings.Contains(errb.String(), "usage") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errb.String())
		}
	}
}

// `auth` runs lark-cli's app setup inside the given directory, never in the caller's own configuration.
func TestAuthRunsConfigInitInGivenDirectory(t *testing.T) {
	dir := t.TempDir()
	rec := filepath.Join(dir, "rec")
	script := "#!/bin/sh\necho \"$* $LARKSUITE_CLI_CONFIG_DIR\" >> " + rec + "\n"
	if err := os.WriteFile(filepath.Join(dir, "lark-cli"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	creds := filepath.Join(t.TempDir(), "feishu")
	if code := run(context.Background(), []string{"auth", creds}, strings.NewReader(""), &bytes.Buffer{}, &bytes.Buffer{}); code != feishu.ExitOK {
		t.Fatalf("exit %d", code)
	}
	got, _ := os.ReadFile(rec)
	if strings.TrimSpace(string(got)) != "config init --new "+creds {
		t.Fatalf("recorded %q", got)
	}
}
