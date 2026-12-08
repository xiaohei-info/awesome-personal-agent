package model

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

const (
	// ModelsTimeout 是取模型列表的时限。
	ModelsTimeout = 10 * time.Second
	// MaxModels 是返回的模型 id 上限；超出时截断并报告。
	MaxModels   = 500
	maxListBody = 1 << 20
)

// ListModels 取判断端点的模型列表：GET <base>/models，读 data[].id 或 models[].name（设计 §4.1 "设置 › 模型"）。
// base 是接口根（chat-logprobs 是端点 URL，system-one 是 SystemOneBase）；路径为空时补 /v1。
// 请求只带 Bearer 鉴权头，不带任何账本内容。返回去重排序后的 id，至多 MaxModels 个，超出时 truncated 为真。
// 非 2xx 返回 *StatusError；超时返回 ErrTimeout；响应不是模型列表返回 ErrBadResponse。
func (c *Client) ListModels(ctx context.Context, base, key string) (ids []string, truncated bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, ModelsTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, listBase(base)+"/models", nil)
	if err != nil {
		return nil, false, fmt.Errorf("model: bad endpoint url: %w", scrub(err, key))
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, false, transportErr(ctx, err, key)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxListBody+1))
	if err != nil {
		return nil, false, transportErr(ctx, err, key)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, false, &StatusError{Code: resp.StatusCode, Message: errorMessage(raw, key), Region: RegionBlocked(resp.StatusCode, raw)}
	}
	if len(raw) > maxListBody {
		return nil, false, fmt.Errorf("%w: body exceeds %d bytes", ErrBadResponse, maxListBody)
	}
	// 兼容接口给 data[].id；system-one 判断接口给 models[].name。
	var out struct {
		Data *[]struct {
			ID string `json:"id"`
		} `json:"data"`
		Models *[]struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || (out.Data == nil && out.Models == nil) {
		return nil, false, fmt.Errorf("%w: no data[] or models[] in model list", ErrBadResponse)
	}
	var names []string
	if out.Data != nil {
		for _, m := range *out.Data {
			names = append(names, m.ID)
		}
	} else {
		for _, m := range *out.Models {
			names = append(names, m.Name)
		}
	}
	seen := map[string]bool{}
	for _, n := range names {
		if n != "" && !seen[n] {
			seen[n] = true
			ids = append(ids, n)
		}
	}
	sort.Strings(ids)
	if len(ids) > MaxModels {
		return ids[:MaxModels], true, nil
	}
	if ids == nil {
		ids = []string{}
	}
	return ids, false, nil
}

// listBase 规范化接口根：去掉末尾斜杠与误粘贴的 /models；路径为空时补上默认版本前缀 /v1，已带前缀时原样保留。
func listBase(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return strings.TrimRight(raw, "/")
	}
	p := strings.TrimRight(strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/models"), "/")
	if p == "" {
		p = "/v1"
	}
	u.Path, u.RawPath = p, ""
	return strings.TrimRight(u.String(), "/")
}
