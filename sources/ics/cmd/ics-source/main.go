// ics-source is the executable of the subscribed-calendar pull program: stdin JSON → exit code + stdout JSONL.
package main

import (
	"context"
	"os"

	"github.com/xiaohei-info/awesome-personal-agent/sources/ics"
)

func main() {
	os.Exit(ics.Run(context.Background(), os.Stdin, os.Stdout, os.Stderr))
}
