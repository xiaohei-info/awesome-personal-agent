package doctor

import (
	"context"
	"fmt"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/model"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
)

// 探测用的内置固定文本：不取账本里的任何内容（设计 §15.5）。
const (
	sampleQuestion = "Is 7 greater than 3?"
	sampleCriteria = "Answer yes only if the statement is arithmetically true."
	sampleMaterial = "The statement to judge is: seven is greater than three."

	probeTimeout = 30 * time.Second
)

const (
	regionWhy  = "the service is not available from this network location (HTTP 451, or a 403 that cites the region)"
	regionNext = "use a reachable compatible gateway URL or a proxy"
)

// ProbeJudge 用内置示例题探测判断端点 ep（nil 表示未配置）。`apa doctor`、GET /doctor 与 Web 的"测试连接"共用。
func ProbeJudge(ctx context.Context, ep *policy.JudgeEndpoint, e Env) Detail {
	d := Detail{Subject: "judge_endpoint", Status: OK, Code: CodeOK}
	if ep == nil || ep.URL == "" {
		d.Code, d.Why = CodeNotConfigured, "not configured (optional); not an error"
		return d
	}
	d.Data = map[string]any{"locality": policy.EffectiveLocality(ep.Locality), "protocol": protocolOf(ep.Protocol)}
	if e.Model == nil {
		d.Status, d.Code, d.Why = Warning, CodeNoClient, "the model client is not available here, so the endpoint was not probed"
		return d
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	start := e.now()
	res, err := e.Model.Judge(ctx, *ep, []model.Question{{ID: "doctor-sample", Question: sampleQuestion, Criteria: sampleCriteria, Material: sampleMaterial}},
		model.JudgeOptions{SingleShot: true})
	ms := e.now().Sub(start).Milliseconds()
	d.Data["elapsed_ms"] = ms
	fail := func(code, why, next string) Detail {
		d.Status, d.Code, d.Why, d.Next = Error, code, why, next
		return d
	}
	if err != nil {
		return fail(CodeUnreachable, "the probe could not be sent: "+err.Error(), "check the judge endpoint settings")
	}
	for _, code := range res.Faults {
		switch code {
		case model.CodeSelfReported:
			return fail(CodeSelfReported, "the endpoint reports probability_source self_reported; it does not count as a classification endpoint (appendix B.2 / §8.8)",
				"use an endpoint whose probabilities are native or computed from logprobs")
		case model.CodeProtocolError:
			return fail(CodeProtocolError, fmt.Sprintf("the endpoint's response does not match protocol %s (protocol identifier or response shape is wrong)", protocolOf(ep.Protocol)),
				"check the endpoint's protocol and the protocol setting")
		case model.CodeRegionUnavailable:
			return fail(CodeRegionUnavailable, regionWhy, regionNext)
		case model.CodeUnauthorized:
			return fail(CodeUnauthorized, "the endpoint rejected the credentials (unauthorized)", "check the API key of the judge endpoint")
		case model.CodeInvalidRequest:
			return fail(CodeInvalidRequest, "the endpoint rejected the sample request as invalid", "check the endpoint's protocol and the model name")
		}
	}
	a := res.Answers[0]
	if a.ErrCode != "" || !res.Healthy {
		code := CodeNoAnswer
		if a.ErrCode == model.CodeTimeout {
			code = CodeTimeout
		}
		return fail(code, "the endpoint did not answer the sample question ("+orDefault(a.ErrCode, "no healthy response")+")", "check that the endpoint is reachable and within timeout_ms")
	}
	d.Data["probability_source"] = a.Source
	if a.Model != "" {
		d.Data["model"] = a.Model
	}
	d.Why = fmt.Sprintf("answered the built-in sample question in %d ms (protocol %s, probability_source %s)", ms, protocolOf(ep.Protocol), a.Source)
	return d
}

func protocolOf(p string) string { return orDefault(p, policy.ProtocolProbability) }

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}
