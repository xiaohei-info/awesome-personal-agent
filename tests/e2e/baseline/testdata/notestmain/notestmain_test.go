// Package notestmain 是缺 TestMain 的反例包，只由 baseline 的 TestMissingTestMainNoRecursion 编译运行（testdata 不进 ./...）。
package notestmain

import (
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline"
)

func TestUsesEnv(t *testing.T) { baseline.New(t) }
