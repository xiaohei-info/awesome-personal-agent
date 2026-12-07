package agentsmd

import (
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/projects"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// 项目规范给 agent 的唯一入口是 `apa context`（远程运行读不了账本，随启动提示词带，§12.5）。
// 宿主会自己加载工作目录的 AGENTS.md：文件就是当前应有的渲染时只给一句指向，免得同一份规范读两遍；
// 其余情况给正文（超过 GuideCap 的处理见 GuideCap），不自动 sync。

// GuideCap is the limit (UTF-8 bytes, roughly 20k CJK characters) for carrying the guideline body inline in context or a prompt.
// Above it, a session reading context gets only the `apa material show` entry, and a remote run gets the body as GuideFile
// in its run directory with the path in the prompt (§12.5).
const GuideCap = 64 << 10

// GuideFile is the file the kernel writes into a remote run's directory when the guideline body is over GuideCap.
const GuideFile = "guideline.md"

// 工作目录 AGENTS.md 与规范的关系（Guide.State）。
const (
	GuideCurrent   = "current"   // 文件就是当前应有的渲染
	GuideSame      = "same"      // 文件是手写的，内容与规范一字不差（导入前后的过渡期）
	GuideStale     = "stale"     // 文件是某次历史渲染
	GuideDrift     = "drift"     // 文件被手改，或手写文件还没导入
	GuideMissing   = "missing"   // 检出里没有 AGENTS.md
	GuideElsewhere = "elsewhere" // 当前目录不是本项目仓库的检出（或没有上报）
	GuideNoRepo    = "no_repo"   // 项目没有登记仓库
	GuideRemote    = "remote"    // 远程运行：读不了账本，随提示词带
)

// 给法（Guide.Mode）。
const (
	ModePointer = "pointer" // 只给一句指向工作目录的 AGENTS.md
	ModeBody    = "body"    // 带正文
	ModeLink    = "link"    // 正文超过 GuideCap，只给查看入口（会话读上下文）
	ModeFile    = "file"    // body over GuideCap for a remote run: written to GuideFile in the run directory, the prompt gives the path
)

// Guide 是给 agent 的项目规范：哪份材料、哪一版、怎么给。它是注入清单里的一处（时机：会话读上下文与远程运行启动），
// Version 与 Bytes 是这处注入的版本与长度。
type Guide struct {
	Material string `json:"material,omitempty"` // 项目规范；只有全局规范时为空
	Global   string `json:"global,omitempty"`   // 全局规范
	Rev      string `json:"rev"`                // 来源修订，逗号分隔（同 managed 头部的 rev）
	State    string `json:"state"`
	Mode     string `json:"mode"`
	Version  string `json:"version"` // 正文 sha256 前 8 位
	Bytes    int    `json:"bytes"`
	Content  string `json:"content,omitempty"` // only for body and file modes (for file, the caller writes it to disk instead of the prompt)
}

// Report 是 CLI 对工作目录 AGENTS.md 的上报：所在检出的 origin，以及文件 hash（FileHash）或文件不存在。
// Repo 为空表示没有上报（不在 git 检出里，或调用方不是 CLI）。读文件留在 CLI，内核不触达各机器的文件系统。
type Report struct {
	Repo    string
	Hash    string
	Missing bool
}

// guideText 是规范正文：全局规范（有时）加项目规范，空小节去掉。都没有生效的规范时 g 为 nil。
func guideText(tx *store.Tx, project string) (text string, g *Guide, err error) {
	gc, grev, gid, err := guidelineOf(tx, "")
	if err != nil {
		return "", nil, err
	}
	pc, prev, pid, err := guidelineOf(tx, project)
	if err != nil {
		return "", nil, err
	}
	global := dropEmptySections(gc)
	if global != "" {
		global = domain.T("## 全局规范\n\n", "## Global guideline\n\n") + global
	}
	text = normalize(global + "\n\n" + dropEmptySections(pc))
	if text == "" {
		return "", nil, nil
	}
	var revs []string
	for _, r := range []string{grev, prev} {
		if r != "" {
			revs = append(revs, r)
		}
	}
	return text, &Guide{Material: pid, Global: gid, Rev: strings.Join(revs, ","), Version: sum(text)[:8], Bytes: len(text)}, nil
}

func (g *Guide) give(text string) *Guide {
	switch {
	case g.State == GuideCurrent || g.State == GuideSame:
		g.Mode = ModePointer
	case len(text) > GuideCap:
		g.Mode = ModeLink
	default:
		g.Mode, g.Content = ModeBody, text
	}
	return g
}

// Guide 判定 project 的规范怎么给这次读取上下文的 agent；项目没有生效的规范时返回 nil。只读，不记检查。
func (s *Service) Guide(tx *store.Tx, project string, rep Report) (*Guide, error) {
	text, g, err := guideText(tx, project)
	if err != nil || g == nil {
		return nil, err
	}
	p, err := projects.Get(tx, project)
	if err != nil {
		return nil, err
	}
	rp, reg, ok, err := projects.RepoOf(tx, rep.Repo)
	if err != nil {
		return nil, err
	}
	switch {
	case len(p.Repos) == 0:
		g.State = GuideNoRepo
	case rep.Repo == "" || !ok || rp.ID != project:
		g.State = GuideElsewhere
	case rep.Missing:
		g.State = GuideMissing
	default:
		// 按当前账本即时渲染比对，不读 agentsmd_check：那张表按仓库只记最后一次上报，分不清是哪一份检出。
		r, err := compose(*s.tpl.Load(), tx, project, reg.Remote)
		if err != nil {
			return nil, err
		}
		_, known, err := renderByHash(tx, reg.Remote, rep.Hash)
		if err != nil {
			return nil, err
		}
		switch {
		case rep.Hash == r.Hash:
			g.State = GuideCurrent
		case rep.Hash == sum(text):
			g.State = GuideSame
		case known:
			g.State = GuideStale
		default:
			g.State = GuideDrift
		}
	}
	return g.give(text), nil
}

// RemoteGuide 是远程运行随启动提示词带的规范（读不了账本，也就没有指向可给）；没有生效的规范时返回 nil。
// Over GuideCap it is ModeFile with the body: the caller writes it to GuideFile in the run directory and the prompt gives only the path.
func RemoteGuide(tx *store.Tx, project string) (*Guide, error) {
	text, g, err := guideText(tx, project)
	if err != nil || g == nil {
		return nil, err
	}
	g.State = GuideRemote
	if g.give(text).Mode == ModeLink {
		g.Mode, g.Content = ModeFile, text
	}
	return g, nil
}
