package model

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
)

// 用量解析：判断端点按请求累计，没带 usage 的不算回报。
func TestUsageReported(t *testing.T) {
	body := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.Write([]byte(body)) }))
	defer srv.Close()
	c := &Client{}
	ep := policy.JudgeEndpoint{URL: srv.URL, Model: "m", Protocol: policy.ProtocolSystemOne, MaxBatch: 1}
	for _, tc := range []struct {
		body     string
		reported int
	}{
		{`{"model":"m","answers":{},"usage":{"input_tokens":5,"output_tokens":1,"prompt_tokens":5,"completion_tokens":1}}`, 2},
		{`{"model":"m","answers":{}}`, 0},
	} {
		body = tc.body
		res, err := c.Judge(context.Background(), ep, []Question{{Question: "a"}, {Question: "b"}}, JudgeOptions{})
		if err != nil || res.Requests != 2 || res.Reported != tc.reported || res.Usage.InputTokens != 5*tc.reported || res.Usage.OutputTokens != tc.reported {
			t.Fatalf("judge: %+v %v", res, err)
		}
	}
}
