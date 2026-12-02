package core

import (
	"net/http"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
)

// GET /whoami 回显认证结果（附录 B.2）：本次请求用的是哪把钥匙、属于哪个 Agent、会话是什么、是否按后台口径判。
// `apa whoami` 用它核对 CLI 选中的钥匙；读取照常属"查看"组。
func init() {
	Register("whoami", func(r *Router) {
		r.Handle(Route{Method: "GET", Path: "/whoami", Handler: whoami})
	})
}

// Whoami 是 GET /whoami 的响应。ChainDepth 只在按后台口径判时给出：这段时间发出的命令从它加一。
type Whoami struct {
	Principal  string `json:"principal"`
	Credential string `json:"credential,omitempty"`
	Kind       string `json:"kind"`
	Agent      string `json:"agent,omitempty"`
	Harness    string `json:"harness,omitempty"`
	Session    string `json:"session,omitempty"`
	Unattended bool   `json:"unattended"`
	ChainDepth *int   `json:"chain_depth,omitempty"`
}

func whoami(w http.ResponseWriter, _ *http.Request, p *Principal) error {
	c := p.Caller
	out := Whoami{Principal: c.Actor.Principal, Credential: c.Credential, Kind: string(c.Kind), Agent: policy.AgentKey(c.Agent()),
		Harness: c.CredentialHarness, Session: c.Actor.Session, Unattended: c.Unattended}
	if p.Web {
		out.Kind = "web"
	}
	if c.Unattended {
		d := c.RunDepth
		out.ChainDepth = &d
	}
	return WriteJSON(w, http.StatusOK, out)
}
