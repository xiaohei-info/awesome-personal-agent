package policy

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/xiaohei-info/awesome-personal-agent/api/core"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	kdoctor "github.com/xiaohei-info/awesome-personal-agent/kernel/doctor"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	khealth "github.com/xiaohei-info/awesome-personal-agent/kernel/health"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/model"
	kpolicy "github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// ProbeRoutes 返回"设置 › 模型"对判断端点的两条探测路由（附录 B.2；设计 §4.1、§15.5）：
// POST /settings/model-endpoints/models 取模型列表，POST /settings/model-endpoints/test 测试连接。
//
// 只放行 Web 会话；不改策略（保存仍走 PUT）。只有测试的正是已保存的端点、测试通过、且该端点有未恢复的失败时，
// 才记下一次探测通过（经 kernel/health.RecordProbe），健康视图据此清除此前的失败（§15.2）；其余情况不写 Event。探测只经外呼调用器发出，
// 测试用 doctor 的内置示例题，不带任何账本内容，所以不受来源外发范围约束（§14.14）。
// 同一时刻只跑一个探测，其余返回 409。
func ProbeRoutes(st *store.Store, env kdoctor.Env) core.RouteGroup {
	if env.Model == nil {
		env.Model = &model.Client{}
	}
	pr := &prober{st: st, env: env}
	return func(r *core.Router) {
		r.Handle(core.Route{Method: "POST", Path: "/settings/model-endpoints/models", MaxBody: 64 << 10, Handler: pr.models})
		r.Handle(core.Route{Method: "POST", Path: "/settings/model-endpoints/test", MaxBody: 64 << 10, Handler: pr.test})
	}
}

type prober struct {
	st  *store.Store
	env kdoctor.Env
	mu  sync.Mutex
	// shortcut: 进程内互斥只防连点与并发；需要按会话限速时再接限速器。
	busy bool
}

func (pr *prober) acquire() (func(), error) {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if pr.busy {
		return nil, domain.NewError(domain.CodeConflict, "a probe of the judge endpoint is already running", "wait for it to finish, then try again")
	}
	pr.busy = true
	return func() { pr.mu.Lock(); pr.busy = false; pr.mu.Unlock() }, nil
}

// apiKey 决定探测用的密钥：显式给出的照用（"" 表示不带）；省略或为占位 *** 时沿用已存的密钥，
// 但只在请求的 URL 与已存 URL 同源时沿用，免得把已存密钥发到另一台主机。
func (pr *prober) apiKey(ctx context.Context, target string, in *string) (string, error) {
	if in != nil && *in != maskedKey {
		return *in, nil
	}
	var pol kpolicy.Policy
	if err := pr.st.View(ctx, func(tx *store.Tx) (err error) { _, pol, err = kpolicy.Stored(tx); return }); err != nil {
		return "", err
	}
	saved, key := "", ""
	if j := pol.JudgeEndpoint; j != nil {
		saved, key = j.URL, j.APIKey
	}
	if key == "" {
		return "", nil
	}
	if !sameOrigin(target, saved) {
		return "", domain.NewError(domain.CodeInvalidRequest, "the stored API key is only reused for the saved endpoint's origin", "enter the API key again for the new URL")
	}
	return key, nil
}

func sameOrigin(a, b string) bool {
	ua, ea := url.Parse(a)
	ub, eb := url.Parse(b)
	return ea == nil && eb == nil && ua.Host != "" && strings.EqualFold(ua.Scheme, ub.Scheme) && strings.EqualFold(ua.Host, ub.Host)
}

func invalidDraft(err error) error {
	if errors.Is(err, kpolicy.ErrInvalid) {
		return domain.NewError(domain.CodeInvalidRequest, err.Error(), "fix the endpoint settings and try again")
	}
	return err
}

// models：取判断端点的模型列表（chat-logprobs 与 system-one 有；probability-judgment/1 没有）。
// 探测本身的成败是数据（200 + ok:false + reason），不是 HTTP 错误。
func (pr *prober) models(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if _, err := Authorize(pr.st, r, p, authz.GroupOutbound, "/settings/models", "settings:"+r.URL.Path); err != nil {
		return err
	}
	var in struct {
		URL      string  `json:"url"`
		APIKey   *string `json:"api_key"`
		Protocol string  `json:"protocol"`
	}
	if err := core.DecodeJSON(r, &in); err != nil {
		return err
	}
	if in.URL == "" {
		return domain.NewError(domain.CodeInvalidRequest, "url is required", "enter the endpoint URL")
	}
	base := in.URL
	switch in.Protocol {
	case kpolicy.ProtocolChatLogprobs:
	case kpolicy.ProtocolSystemOne:
		base = model.SystemOneBase(in.URL)
	default:
		return domain.NewError(domain.CodeInvalidRequest, "protocol "+kpolicy.ProtocolProbability+" has no model list",
			"type the model name, or leave it empty for the endpoint to report")
	}
	if err := kpolicy.CheckEndpointURL("judge_endpoint", in.URL); err != nil {
		return invalidDraft(err)
	}
	key, err := pr.apiKey(r.Context(), in.URL, in.APIKey)
	if err != nil {
		return err
	}
	release, err := pr.acquire()
	if err != nil {
		return err
	}
	defer release()
	start := clock.Now()
	ids, truncated, err := pr.env.Model.ListModels(r.Context(), base, key)
	out := map[string]any{"ok": err == nil, "elapsed_ms": clock.Now().Sub(start).Milliseconds()}
	if err == nil {
		out["models"], out["truncated"] = ids, truncated
		return core.WriteJSON(w, http.StatusOK, out)
	}
	if r.Context().Err() != nil { // 本人取消了：不再回应
		return r.Context().Err()
	}
	var se *model.StatusError
	switch {
	case errors.As(err, &se):
		out["reason"], out["status"] = "http_status", se.Code
		switch se.Code {
		case http.StatusUnauthorized, http.StatusForbidden:
			out["reason"] = "unauthorized"
		case http.StatusNotFound:
			out["reason"] = "not_found"
		}
		if se.Region {
			out["reason"] = "region_unavailable"
		}
	case errors.Is(err, model.ErrTimeout):
		out["reason"] = "timeout"
	case errors.Is(err, model.ErrBadResponse):
		out["reason"] = "bad_response"
	default:
		out["reason"] = "unreachable"
	}
	return core.WriteJSON(w, http.StatusOK, out)
}

// test：用 doctor 的内置示例题探测草稿端点（与 `apa doctor` 同一份代码），返回同形的明细。
func (pr *prober) test(w http.ResponseWriter, r *http.Request, p *core.Principal) error {
	if _, err := Authorize(pr.st, r, p, authz.GroupOutbound, "/settings/models", "settings:"+r.URL.Path); err != nil {
		return err
	}
	var in struct {
		Config json.RawMessage `json:"config"`
	}
	if err := core.DecodeJSON(r, &in); err != nil {
		return err
	}
	var c endpointReq
	if err := strictDecode(in.Config, &c); err != nil {
		return err
	}
	draft := kpolicy.Policy{JudgeEndpoint: &kpolicy.JudgeEndpoint{URL: c.URL, Protocol: c.Protocol, Model: c.Model, Locality: c.Locality,
		TimeoutMs: c.TimeoutMs, MaxBatch: c.MaxBatch, MaxMaterialChars: c.MaxMaterialChars}}
	if err := kpolicy.NormalizeEndpoints(&draft); err != nil {
		return invalidDraft(err)
	}
	k, err := pr.apiKey(r.Context(), c.URL, c.APIKey)
	if err != nil {
		return err
	}
	release, err := pr.acquire()
	if err != nil {
		return err
	}
	defer release()
	draft.JudgeEndpoint.APIKey = k
	d := kdoctor.ProbeJudge(r.Context(), draft.JudgeEndpoint, pr.env)
	if r.Context().Err() != nil {
		return r.Context().Err()
	}
	if d.Status == kdoctor.OK && d.Code == kdoctor.CodeOK {
		if err := pr.recordIfSaved(r.Context(), draft, p.Caller.Actor); err != nil {
			return err
		}
	}
	return core.WriteJSON(w, http.StatusOK, d)
}

// recordIfSaved：测通的草稿与已保存的判断端点相同（地址、模型、协议、密钥）时，它证明的是正在用的端点能用，记下探测通过；
// 测的是还没保存的另一份配置时什么也不写。
func (pr *prober) recordIfSaved(ctx context.Context, draft kpolicy.Policy, actor domain.Actor) error {
	return pr.st.Update(ctx, func(tx *store.Tx) error {
		_, saved, err := kpolicy.Stored(tx)
		if err != nil {
			return err
		}
		s, d := saved.JudgeEndpoint, draft.JudgeEndpoint
		if s == nil || s.URL != d.URL || s.Model != d.Model || s.Protocol != d.Protocol || s.APIKey != d.APIKey {
			return nil
		}
		return khealth.RecordProbe(tx, actor, clock.Now())
	})
}
