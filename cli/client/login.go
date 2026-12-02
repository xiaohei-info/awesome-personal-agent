package client

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"strings"
)

const loginUsage = "usage: apa login --url <url> --token <token|-> [--as <name>]"

func init() { Register("login", loginUsage, login) }

// login 经 GET /whoami 校验地址与 token 后保存，连同内核认出的所属 Agent（附录 B.1：任意 token 即可，失败码 3）：不带 --as 写默认登录 <APA_HOME>/credentials.json，
// 带 --as <name> 写 <APA_HOME>/keys/<name>.json（每个 Agent 一份，0600）。地址与 token 只取命令行，不读环境变量；
// `--token -` 从 stdin 读，避免出现在进程列表里。全局的 `apa --as <name> login ...` 与子命令的 --as 同义。
func login(c *Ctx, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	u := fs.String("url", "", "")
	tok := fs.String("token", "", "")
	as := fs.String("as", "", "")
	if err := fs.Parse(args); err != nil || fs.NArg() != 0 {
		return usage("invalid arguments for login", loginUsage)
	}
	name := *as
	if c.as != "" {
		if name != "" && name != c.as {
			return usage("--as is given twice with different names", loginUsage)
		}
		name = c.as
	}
	if *tok == "-" {
		b, err := io.ReadAll(io.LimitReader(c.Env.Stdin, 4096))
		if err != nil {
			return usage("cannot read the token from stdin", "pipe the token to `apa login --token -`")
		}
		*tok = strings.TrimSpace(string(b))
	}
	if pu, err := url.Parse(*u); err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
		return usage("--url must be an http(s) URL", "usage: apa login --url http://127.0.0.1:7777 --token <token>")
	}
	if *tok == "" {
		return usage("no token given", loginUsage)
	}
	if _, err := c.keyFile(name); err != nil { // 名字不合法时先拒绝，不发请求
		return err
	}
	cr := Credentials{URL: *u, Token: *tok}
	var who struct {
		Agent string `json:"agent"`
	}
	if err := c.doWith(context.Background(), cr, nil, "GET", "/whoami", nil, &who); err != nil {
		return err
	}
	cr.Agent = &who.Agent // 记下所属 Agent：默认登录被落到时据它点名，apa doctor 据它核对钥匙文件放对了没有
	if _, err := c.saveKey(name, cr); err != nil {
		return err
	}
	out := map[string]any{"ok": true, "url": cr.URL, "agent": who.Agent}
	if name != "" {
		out["as"] = name
		// 名字与钥匙所属 Agent 不一致多半是把别的 Agent 的钥匙存到了这个名字下：照常保存（名字由本人定），但明说。
		if who.Agent != "" && who.Agent != name {
			fmt.Fprintf(c.Env.Stderr, "apa: warning: the key saved as %q belongs to Agent %q; writes made with --as %s or APA_AGENT=%s are recorded as %q. If that is not intended, issue a key for the right Agent in Web (Settings › Agents) and log in again\n",
				name, who.Agent, name, name, who.Agent)
		}
	}
	return c.Print(out)
}
