// feishu-source is the executable of the Feishu / Lark pull program.
// No arguments: the Source contract (stdin JSON → stdout event JSONL, exit codes in §9.2); credentials are the
// credentials_path from stdin. `auth <credentials_path>`: guided app setup (QR code) into that directory.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/sources/feishu"
)

func main() {
	os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 0:
		return feishu.RunStdin(ctx, stdin, stdout, stderr, func(dir, profile string) feishu.API {
			return feishu.Lark{ConfigDir: dir, Profile: profile}
		}, time.Now)
	case len(args) == 2 && args[0] == "auth" && filepath.IsAbs(args[1]):
		return feishu.Auth(ctx, feishu.Lark{ConfigDir: args[1]}, stdin, stdout, stderr)
	}
	fmt.Fprintln(stderr, "usage: feishu-source                            (Source contract on stdin)\n       feishu-source auth <absolute credentials_path>")
	return feishu.ExitAuth
}
