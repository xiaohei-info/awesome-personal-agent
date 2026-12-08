// Package model 是外呼调用器的模型 HTTP 部分（设计 §7.7、§8.8）：按本人选定的判断协议（probability-judgment/1、
// system-one、chat-logprobs，见 judge.go）调用本人配置的判断端点，取回每题的 p_yes；另有取模型列表（models.go）。
// 内核不内置生成型端点。不起子进程、不占额度；失败如实返回，由调用模块决定降级语义。
package model

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

var (
	// ErrNotConfigured 表示策略里没有配置判断端点。
	ErrNotConfigured = errors.New("model: endpoint not configured")
	// ErrTimeout 表示调用超过时限。
	ErrTimeout = errors.New("model: timeout")
	// ErrBadResponse 表示端点返回了非预期的响应体（不是所选协议的合法响应）。
	ErrBadResponse = errors.New("model: bad response")
)

// StatusError 是端点返回的非 2xx 响应。
type StatusError struct {
	Code    int
	Message string // 端点错误体里的 message（截断），可能为空
	Region  bool   // 服务在当前网络位置不可用（见 RegionBlocked）
}

func (e *StatusError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("model: endpoint returned status %d", e.Code)
	}
	return fmt.Sprintf("model: endpoint returned status %d: %s", e.Code, e.Message)
}

const (
	maxBody    = 4 << 20
	maxMessage = 200
)

// Usage 是端点回报的 token 用量；端点未回报时各字段为零。InputTokens 含缓存读写的部分（CacheReadTokens、CacheWriteTokens）。
type Usage struct {
	InputTokens      int `json:"input_tokens,omitempty"`
	OutputTokens     int `json:"output_tokens,omitempty"`
	ThoughtsTokens   int `json:"thoughts_tokens,omitempty"`
	TotalTokens      int `json:"total_tokens,omitempty"`
	CacheReadTokens  int `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens int `json:"cache_write_tokens,omitempty"`
}

// IsZero 报告端点是否未回报任何 token 用量。
func (u Usage) IsZero() bool {
	return u == Usage{}
}

// Client 向配置的判断端点发起调用。HTTP 为空时用独立的 http.Client（不走全局 DefaultClient）。
type Client struct {
	HTTP *http.Client
	// Sleep 是 Judge 退避与等待 Retry-After 用的等待函数；为空用真实计时。测试注入以免真等。
	Sleep func(ctx context.Context, d time.Duration) error
}

func transportErr(ctx context.Context, err error, key string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ErrTimeout
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("model: request failed: %w", scrub(err, key))
}

// scrub 去掉错误文本里可能出现的 api_key（url.Error 会带请求 URL）。
func scrub(err error, key string) error {
	if key == "" || !strings.Contains(err.Error(), key) {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), key, "***"))
}

func errorMessage(raw []byte, key string) string {
	type errWrap struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	var e errWrap
	_ = json.Unmarshal(raw, &e)
	m := e.Error.Message
	if m == "" {
		var list []errWrap
		if json.Unmarshal(raw, &list) == nil && len(list) > 0 {
			m = list[0].Error.Message
		}
	}
	if key != "" {
		m = strings.ReplaceAll(m, key, "***")
	}
	if r := []rune(m); len(r) > maxMessage {
		m = string(r[:maxMessage])
	}
	return m
}
