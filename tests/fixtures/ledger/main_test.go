package ledgerfixture

import (
	"os"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/tests/isolation"
)

// TestMain 先清掉继承的 APA_ 变量：本包拉起旧版本 apa，在委派运行里跑时不能连到线上（tests/isolation）。
func TestMain(m *testing.M) { os.Exit(isolation.Main(m)) }
