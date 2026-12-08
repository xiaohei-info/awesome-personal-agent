package policy

import (
	"encoding/json"
	"fmt"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/agents/direct"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
)

const (
	modelsPath = "/v1/settings/model-endpoints/models"
	testPath   = "/v1/settings/model-endpoints/test"
	storedKey  = "sk-stored-key-0001"
)

// fakeEndpoint 是判断端点（system-one、probability-judgment/1）的替身：记下收到的路径与鉴权头。
type fakeEndpoint struct {
	srv  *httptest.Server
	mu   sync.Mutex
	seen []string // "METHOD path auth"
	h    http.HandlerFunc
}

func newFake(t *testing.T, h http.HandlerFunc) *fakeEndpoint {
	f := &fakeEndpoint{h: h}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.seen = append(f.seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		f.mu.Unlock()
		f.h(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeEndpoint) requests() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.seen...)
}

func okModels(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/v1/models":
		fmt.Fprint(w, `{"data":[{"id":"model-b"},{"id":"model-a"}]}`)
	case "/v1/systemone":
		var req struct {
			Model     string                     `json:"model"`
			Questions map[string]json.RawMessage `json:"questions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		for id := range req.Questions {
			fmt.Fprintf(w, `{"model":"so-model-1","answers":{%q:{"type":"noul","noul":0.96}},"usage":{"input_tokens":1,"output_tokens":0}}`, id)
		}
	case "/judge":
		var req struct {
			Questions []struct{ ID string } `json:"questions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		fmt.Fprintf(w, `{"protocol":"probability-judgment/1","model":"judge-model","probability_source":"native","results":[{"id":%q,"p_yes":0.97}]}`, req.Questions[0].ID)
	default:
		http.NotFound(w, r)
	}
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return out
}

// so 是一份 system-one 判断端点配置的 JSON（url 是接口根）。
func so(url, model, extra string) string {
	return `{"url":"` + url + `/v1","protocol":"system-one","model":"` + model + `"` + extra + `}`
}

// 获取模型：沿用已存密钥（同源）、结果排序、响应与事件里都没有密钥；GET 只给末 4 位。
// 测试连接：已存端点有故障标记时测通清掉它并留一条探测通过；测未保存的另一份配置什么也不写。
func TestProbeModelsReusesStoredKeyForSameOrigin(t *testing.T) {
	e := setup(t)
	f := newFake(t, okModels)
	if rec := e.do("PUT", routes[2], `{"judge_endpoint":`+so(f.srv.URL, "model-a", `,"api_key":"`+storedKey+`","locality":"local"`)+`}`, e.web); rec.Code != 200 {
		t.Fatalf("PUT %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("GET", routes[2], "", e.web); !strings.Contains(rec.Body.String(), `"api_key_hint":"0001"`) || strings.Contains(rec.Body.String(), storedKey) {
		t.Fatalf("GET %s", rec.Body)
	}
	before := len(e.eventTypes())

	rec := e.do("POST", modelsPath, `{"url":"`+f.srv.URL+`/v1","protocol":"system-one","api_key":"***"}`, e.web)
	out := decode(t, rec)
	if rec.Code != 200 || out["ok"] != true || fmt.Sprint(out["models"]) != "[model-a model-b]" || strings.Contains(rec.Body.String(), storedKey) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := f.requests(); len(got) != 1 || got[0] != "GET /v1/models Bearer "+storedKey {
		t.Fatalf("endpoint saw %v", got)
	}

	rec = e.do("POST", testPath, `{"config":`+so(f.srv.URL, "model-a", `,"locality":"local"`)+`}`, e.web)
	out = decode(t, rec)
	if rec.Code != 200 || out["status"] != "ok" || out["code"] != "ok" {
		t.Fatalf("test %d %s", rec.Code, rec.Body)
	}
	// 没有要清除的失败：不写 Event，不产生策略版本。
	if after := len(e.eventTypes()); after != before {
		t.Fatalf("events %d → %d", before, after)
	}
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO direct_judge_health (id, since, last_error) VALUES (1, 1, 'protocol_error')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if rec = e.do("POST", testPath, `{"config":`+so(f.srv.URL, "model-b", `,"locality":"local"`)+`}`, e.web); rec.Code != 200 || len(e.eventTypes()) != before {
		t.Fatalf("unsaved draft recorded a probe: %d %v", rec.Code, e.eventTypes())
	}
	if rec = e.do("POST", testPath, `{"config":`+so(f.srv.URL, "model-a", `,"locality":"local"`)+`}`, e.web); rec.Code != 200 {
		t.Fatalf("test %d %s", rec.Code, rec.Body)
	}
	if got := e.eventTypes(); len(got) != before+1 || got[len(got)-1] != "run.finished" {
		t.Fatalf("saved endpoint probe not recorded: %v", got)
	}
	var h direct.Health
	if err := e.st.View(bg, func(tx *store.Tx) (err error) { h, err = direct.JudgeHealthIn(tx); return }); err != nil || h.Unavailable {
		t.Fatalf("fault not cleared: %+v %v", h, err)
	}
}

// URL 换到另一个源时不沿用已存密钥：返回 400，端点收不到任何请求。
func TestProbeRefusesStoredKeyForOtherOrigin(t *testing.T) {
	e := setup(t)
	saved := newFake(t, okModels)
	other := newFake(t, okModels)
	e.do("PUT", routes[2], `{"judge_endpoint":`+so(saved.srv.URL, "m", `,"api_key":"`+storedKey+`"`)+`}`, e.web)
	for _, c := range []struct{ path, body string }{
		{modelsPath, `{"url":"` + other.srv.URL + `/v1","protocol":"system-one"}`},
		{testPath, `{"config":` + so(other.srv.URL, "m", `,"api_key":"***"`) + `}`},
	} {
		rec := e.do("POST", c.path, c.body, e.web)
		if rec.Code != 400 || errCode(t, rec) != "invalid_request" || !strings.Contains(rec.Body.String(), "enter the API key again") {
			t.Fatalf("%s: %d %s", c.path, rec.Code, rec.Body)
		}
	}
	if got := other.requests(); len(got) != 0 {
		t.Fatalf("other origin saw %v", got)
	}
	// 显式给出新密钥则照用。
	if rec := e.do("POST", modelsPath, `{"url":"`+other.srv.URL+`/v1","protocol":"system-one","api_key":"sk-new"}`, e.web); decode(t, rec)["ok"] != true {
		t.Fatalf("%s", rec.Body)
	}
}

// 探测失败是数据（200 + reason），各类原因可区分。
func TestProbeModelsFailureReasons(t *testing.T) {
	e := setup(t)
	for status, reason := range map[int]string{401: "unauthorized", 404: "not_found", 503: "http_status", 451: "region_unavailable"} {
		f := newFake(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status) })
		out := decode(t, e.do("POST", modelsPath, `{"url":"`+f.srv.URL+`","protocol":"chat-logprobs","api_key":"k"}`, e.web))
		if out["ok"] != false || out["reason"] != reason {
			t.Fatalf("%d: %v", status, out)
		}
	}
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "<html>") })
	if out := decode(t, e.do("POST", modelsPath, `{"url":"`+f.srv.URL+`","protocol":"chat-logprobs","api_key":""}`, e.web)); out["reason"] != "bad_response" {
		t.Fatalf("%v", out)
	}
}

// 判断端点：概率判断协议没有模型列表；测试连接回答示例题并报告概率来源与端点自报的模型。
func TestProbeJudgeEndpoint(t *testing.T) {
	e := setup(t)
	f := newFake(t, okModels)
	rec := e.do("POST", modelsPath, `{"url":"`+f.srv.URL+`/judge","protocol":"probability-judgment/1"}`, e.web)
	if rec.Code != 400 || errCode(t, rec) != "invalid_request" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec = e.do("POST", testPath, `{"config":{"url":"`+f.srv.URL+`/judge","protocol":"probability-judgment/1","locality":"local"}}`, e.web)
	out := decode(t, rec)
	data, _ := out["data"].(map[string]any)
	if rec.Code != 200 || out["code"] != "ok" || data["probability_source"] != "native" || data["model"] != "judge-model" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	// 草稿不合规按保存时的同一套规则拒绝。
	for _, bad := range []string{`{"config":{"url":"ftp://x","protocol":"probability-judgment/1"}}`, `{"config":{"url":"http://x","bogus":1}}`} {
		if rec := e.do("POST", testPath, bad, e.web); rec.Code != 400 {
			t.Fatalf("%s: %d %s", bad, rec.Code, rec.Body)
		}
	}
	if rec := e.do("POST", modelsPath, `{"url":"ftp://x","protocol":"system-one"}`, e.web); rec.Code != 400 {
		t.Fatalf("models with a bad url: %d %s", rec.Code, rec.Body)
	}
}

// system-one 判断接口：获取模型走接口根下的 /models（URL 多填 /systemone 也一样），测试连接回答示例题。
func TestProbeJudgeSystemOne(t *testing.T) {
	e := setup(t)
	f := newFake(t, okModels)
	out := decode(t, e.do("POST", modelsPath, `{"url":"`+f.srv.URL+`/v1/systemone","api_key":"k","protocol":"system-one"}`, e.web))
	if out["ok"] != true || fmt.Sprint(out["models"]) != "[model-a model-b]" {
		t.Fatalf("%v", out)
	}
	rec := e.do("POST", testPath, `{"config":`+so(f.srv.URL, "so-latest", `,"api_key":"k","locality":"external"`)+`}`, e.web)
	out = decode(t, rec)
	data, _ := out["data"].(map[string]any)
	if out["code"] != "ok" || data["probability_source"] != "native" || data["model"] != "so-model-1" || data["protocol"] != "system-one" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	got := f.requests()
	if got[0] != "GET /v1/models Bearer k" || got[1] != "POST /v1/systemone Bearer k" {
		t.Fatalf("%v", got)
	}
	// 缺模型名按保存时的规则拒绝。
	if rec := e.do("POST", testPath, `{"config":{"url":"`+f.srv.URL+`/v1","protocol":"system-one"}}`, e.web); rec.Code != 400 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// 同一时刻只跑一个探测。
func TestProbeConflictWhileRunning(t *testing.T) {
	e := setup(t)
	entered, release := make(chan struct{}), make(chan struct{})
	f := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-release
		fmt.Fprint(w, `{"data":[]}`)
	})
	done := make(chan *httptest.ResponseRecorder)
	body := `{"url":"` + f.srv.URL + `","protocol":"chat-logprobs","api_key":"k"}`
	go func() { done <- e.do("POST", modelsPath, body, e.web) }()
	<-entered
	rec := e.do("POST", modelsPath, body, e.web)
	close(release)
	if rec.Code != 409 || errCode(t, rec) != "conflict" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if first := <-done; first.Code != 200 {
		t.Fatalf("first %d %s", first.Code, first.Body)
	}
}

// 只有本人的 Web 会话能用；Bearer 凭据一律 web_only。
func TestProbeWebOnly(t *testing.T) {
	e := setup(t)
	rec := e.do("POST", modelsPath, `{"url":"https://x.example","protocol":"chat-logprobs","api_key":"k"}`, e.bearer(auth.Delegate))
	if rec.Code != 403 || errCode(t, rec) != "tier_closed" {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// 照 GET 的形状回传（含只读的 api_key_hint）时 PUT 忽略它，密钥不变。
func TestPutIgnoresKeyHint(t *testing.T) {
	e := setup(t)
	e.do("PUT", routes[2], `{"judge_endpoint":{"url":"https://m.example/v1","model":"m","api_key":"`+storedKey+`"}}`, e.web)
	rec := e.do("PUT", routes[2], `{"judge_endpoint":{"url":"https://m.example/v1","model":"m2","api_key_hint":"0001","locality":"local"}}`, e.web)
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if _, p := e.current(); p.JudgeEndpoint.APIKey != storedKey || p.JudgeEndpoint.Model != "m2" {
		t.Fatalf("%+v", p.JudgeEndpoint)
	}
}

// 暂停模型（§8.7）：PUT models_paused 是一次策略变更；暂停时 GET 照样给出判断端点与已设置的密钥，
// 内核生效中的策略里没有端点；本人手动的获取模型与测试连接照常可用、沿用已存密钥；恢复后内核立即看到原配置。
func TestModelsPausedKeepsSettingsAndManualProbes(t *testing.T) {
	e := setup(t)
	f := newFake(t, okModels)
	e.endpoints(`{"judge_endpoint":` + so(f.srv.URL, "model-a", `,"api_key":"`+storedKey+`","locality":"local"`) + `}`)
	out := e.endpoints(`{"models_paused":true}`)
	if string(out["models_paused"]) != "true" || !strings.Contains(string(out["judge_endpoint"]), `"api_key_set":true`) {
		t.Fatalf("PUT while paused %s", out)
	}
	if rec := e.do("GET", routes[2], "", e.web); !strings.Contains(rec.Body.String(), `"models_paused":true`) || !strings.Contains(rec.Body.String(), `"model":"model-a"`) {
		t.Fatalf("GET while paused %s", rec.Body)
	}
	if _, p := e.current(); p.JudgeEndpoint != nil || !p.ModelsPaused {
		t.Fatalf("kernel must see no endpoint while paused: %+v", p.JudgeEndpoint)
	}
	if rec := e.do("POST", modelsPath, `{"url":"`+f.srv.URL+`/v1","protocol":"system-one","api_key":"***"}`, e.web); decode(t, rec)["ok"] != true {
		t.Fatalf("models while paused %d %s", rec.Code, rec.Body)
	}
	if rec := e.do("POST", testPath, `{"config":`+so(f.srv.URL, "model-a", `,"locality":"local"`)+`}`, e.web); decode(t, rec)["code"] != "ok" {
		t.Fatalf("test while paused %d %s", rec.Code, rec.Body)
	}
	if got := f.requests(); len(got) != 2 || !strings.HasSuffix(got[1], "Bearer "+storedKey) {
		t.Fatalf("manual probes must reuse the stored key: %v", got)
	}
	e.endpoints(`{"models_paused":false}`)
	if _, p := e.current(); p.JudgeEndpoint == nil || p.JudgeEndpoint.APIKey != storedKey || p.ModelsPaused {
		t.Fatalf("resumed: %+v", p)
	}
}
