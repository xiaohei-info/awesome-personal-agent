package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/agentsmd"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/proactive/flow"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// agentsMDChanged 是 GitHub 拉取程序在默认分支 AGENTS.md 变化时产出的事件类型（设计 §12.5）。
const agentsMDChanged = "repo.agents_md_changed"

// agentsTarget 与 branchTarget 标记 Fetch 与 Branch 入队的 reader Run：结果交给等待者，不交托管文档（它的 Target 是材料 id）。
const (
	agentsTarget = "agents-md:"
	branchTarget = "branch:"
)

const (
	agentsFetchTimeout = 30 // 秒，与托管文档读取同一默认值
	// 秒。查分支只是一次 ls-remote；内网仓在这台机器上常是连接挂住，多仓逐个查，要落在命令行 60 秒的请求时限内。
	branchLookupTimeout = 10
)

// repoReader 经外呼调用器拉起只读读取器，同步等结果：读仓库默认分支根目录的 AGENTS.md（Fetch），查一条分支（Branch）。
type repoReader struct {
	st     *store.Store
	disp   *proc.Dispatcher
	reader []string

	one  sync.Mutex // 一次只读一个仓库：事件稀少，省掉按 Run 匹配的表
	mu   sync.Mutex
	want string
	got  chan proc.Result
}

// deliver 在 Run 终态交给等待者；是本读取的 Run 就返回 true，调用方不再把它交给其他模块。
func (f *repoReader) deliver(res proc.Result) bool {
	if res.Run.Category != domain.RunReader || !strings.HasPrefix(res.Run.Target, agentsTarget) && !strings.HasPrefix(res.Run.Target, branchTarget) {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.got != nil && res.Run.Target == f.want {
		f.got <- res // 缓冲 1，且 want 同时只有一个 Run
	}
	return true
}

func (f *repoReader) Fetch(ctx context.Context, repo string) (string, bool, error) {
	res, err := f.read(ctx, agentsTarget+repo, map[string]string{"repo": repo, "path": agentsmd.FileName}, agentsFetchTimeout)
	if err != nil {
		return "", false, err
	}
	return readerContent(res)
}

// Branch 查仓库的远程有没有 branch，以及它是不是默认分支（流程的基线分支，§7.3）。本机读不到远程（读取器退出码 1：网络、
// 鉴权；或超时）时错误带 flow.ErrRemoteUnreadable：有没有这条分支并不知道。
func (f *repoReader) Branch(ctx context.Context, repo, branch string) (exists, isDefault bool, err error) {
	res, err := f.read(ctx, branchTarget+repo, map[string]string{"repo": repo, "branch": branch}, branchLookupTimeout)
	if err != nil {
		return false, false, err
	}
	out, exists, err := readerOutput(res)
	if code := res.Run.ExitCode; err != nil && (res.Run.State == domain.RunTimeout || code != nil && *code == 1) {
		err = fmt.Errorf("%w: %w", flow.ErrRemoteUnreadable, err)
	}
	return exists, out.Default, err
}

func (f *repoReader) read(ctx context.Context, target string, config map[string]string, timeoutSec int) (proc.Result, error) {
	f.one.Lock()
	defer f.one.Unlock()
	ch := make(chan proc.Result, 1)
	f.mu.Lock()
	f.want, f.got = target, ch
	f.mu.Unlock()
	defer func() { f.mu.Lock(); f.got = nil; f.mu.Unlock() }()

	stdin, _ := json.Marshal(map[string]any{"source_id": target, "config": config})
	err := f.st.Update(ctx, func(tx *store.Tx) error {
		_, err := proc.Enqueue(tx, proc.Request{
			Run:  domain.Run{Category: domain.RunReader, Target: target, TimeoutSec: timeoutSec},
			Spec: proc.Spec{Command: f.reader, Stdin: stdin},
		}, clock.Now())
		return err
	})
	if err != nil {
		return proc.Result{}, err
	}
	if err := f.disp.Dispatch(ctx); err != nil {
		return proc.Result{}, err
	}
	select {
	case res := <-ch:
		return res, nil
	case <-ctx.Done():
		return proc.Result{}, ctx.Err()
	}
}

func readerContent(res proc.Result) (string, bool, error) {
	out, found, err := readerOutput(res)
	return out.Content, found, err
}

type readerOut struct {
	Commit  string `json:"commit"`
	Content string `json:"content"`
	Default bool   `json:"default"`
	Error   *struct{ Message string }
}

// readerOutput 解读读取器结果：退出码 3 是没有所读的文件或分支（正常结论），其余失败原样报错。
func readerOutput(res proc.Result) (out readerOut, found bool, err error) {
	lines := bytes.Split(bytes.TrimSpace(res.Stdout), []byte("\n"))
	parsed := json.Unmarshal(lines[len(lines)-1], &out) == nil
	switch {
	case res.Run.State == domain.RunSucceeded && parsed && out.Commit != "":
		return out, true, nil
	case res.Run.ExitCode != nil && *res.Run.ExitCode == 3:
		return out, false, nil
	case parsed && out.Error != nil:
		return out, false, fmt.Errorf("reader: %s", out.Error.Message)
	}
	return out, false, fmt.Errorf("reader %s: %s", res.Run.State, res.Reason)
}

// triggerAgentsMD 把来源落账的 repo.agents_md_changed 事件路由到 agentsmd.Trigger（§12.5）。
// 读取要等外呼进程，所以放到后台做，不占提交后的回调；失败只能记录，下次文件再变化会重新触发。
// 仓库没绑到任何项目不算故障：来源照常报变化，只是没有项目要检查，按进程只提醒一次（方案 B）。
func triggerAgentsMD(svc *agentsmd.Service, wg *sync.WaitGroup) func(command.Commit) {
	var unboundOnce sync.Once
	return func(c command.Commit) {
		if c.Command != runner.CmdRunResult && c.Command != runner.CmdIngest {
			return
		}
		var in struct {
			Events []struct {
				Type            string   `json:"type"`
				CorrelationKeys []string `json:"correlation_keys"`
			} `json:"events"`
		}
		if json.Unmarshal(c.Input, &in) != nil {
			return
		}
		for _, ev := range in.Events {
			if ev.Type != agentsMDChanged || len(ev.CorrelationKeys) == 0 {
				continue
			}
			repo := ev.CorrelationKeys[0]
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := svc.Trigger(context.Background(), repo, []string{agentsmd.FileName})
				var de *domain.Error
				switch {
				case err == nil:
				case errors.As(err, &de) && de.Code == domain.CodeNotFound:
					unboundOnce.Do(func() { slog.Warn("agents-md trigger skipped: repo is not bound to any project", "repo", repo) })
				default:
					slog.Error("agents-md trigger", "repo", repo, "err", err)
				}
			}()
		}
	}
}
