package registry

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/authz"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/command"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// CmdEnableExport 开启一个已生效声明带的对话导出器：登记成自定义脚本来源，处理方式为每日回看（§9.3、附录 A.2）。
// 与 source.register_script 同组同动作，另外只接受 Web 上的本人：它登记可执行命令，又定了处理方式；
// 别的调用者按"只有本人"归组，在授权一步就以硬线拒绝并留痕。
const CmdEnableExport = "source.enable_conversation_export"

// ExportTimeout 是导出器来源的运行超时（秒）。
const ExportTimeout = 300

// Exporter 是一个已生效声明带的对话导出器，给 Web 来源页的一键开启（GET /sources 的 conversation_exporters）。
type Exporter struct {
	Harness     string           `json:"harness"`
	Agent       executors.Label  `json:"agent"` // 声明的名字；没有时两份都是 harness
	Name        *executors.Label `json:"name,omitempty"`
	Description *executors.Label `json:"description,omitempty"`
	SourceID    string           `json:"source_id"`
	Command     string           `json:"command"`
	Schedule    string           `json:"schedule"`
	// Source 是已经在跑这个导出器的来源 id（开启过，或本人以前手工登记过同一个程序）；空表示还没开启。
	Source string `json:"source,omitempty"`
}

// Exporters 列出所有已生效、带对话导出器的声明，按 harness 排序；确认声明本身不登记任何来源。
func Exporters(tx *store.Tx) ([]Exporter, error) {
	recs, err := executors.Records(tx, executors.StateActive)
	if err != nil {
		return nil, err
	}
	var srcs []domain.Source
	out := []Exporter{}
	for _, rec := range recs {
		d := rec.Declaration
		c := d.ConversationExport
		if c == nil || d.Base != "" { // 隔离另写的声明不带导出器：一个程序只导一份对话
			continue
		}
		if srcs == nil {
			if srcs, err = List(tx); err != nil {
				return nil, err
			}
		}
		agent := executors.Label{Zh: d.Harness, En: d.Harness}
		if d.Name != nil {
			agent = *d.Name
		}
		e := Exporter{Harness: d.Harness, Agent: agent, Name: c.Name, Description: c.Description,
			SourceID: executors.ExportSourceID(d.Harness), Command: c.Command, Schedule: c.Every()}
		e.Source = runningExport(srcs, e)
		out = append(out, e)
	}
	return out, nil
}

// runningExport 找已经在跑这个导出器的来源：先找开启时用的 id；再找命令跑的是同一个程序的脚本来源，免得同一份对话被导两遍。
// 导出器命令只有一个词时，按旧说明手工登记的 `python3 <插件目录>/export/<程序>` 里任一参数同名即算；
// 多个词时（如带解释器）要整条命令逐词一致，不因共用解释器误配无关脚本。
func runningExport(srcs []domain.Source, e Exporter) string {
	for _, s := range srcs {
		if s.ID == e.SourceID {
			return s.ID
		}
	}
	want := strings.Fields(e.Command)
	for _, s := range srcs {
		if s.Type != domain.SourceScript {
			continue
		}
		got := strings.Fields(s.Command)
		if len(want) > 1 {
			if slices.Equal(got, want) {
				return s.ID
			}
			continue
		}
		for _, a := range got {
			if filepath.Base(a) == filepath.Base(want[0]) {
				return s.ID
			}
		}
	}
	return ""
}

type exportInput struct {
	Harness string `json:"harness"`
}

func exportObject(_ *store.Tx, in json.RawMessage) (authz.Object, error) {
	var r exportInput
	if err := strict(in, &r); err != nil {
		return authz.Object{}, err
	}
	if r.Harness == "" {
		return authz.Object{}, invalid("harness is required", "name the Agent whose conversation exporter to turn on")
	}
	return authz.Object{ID: executors.ExportSourceID(r.Harness)}, nil
}

func (m *mod) exportSpec() command.Spec {
	return command.Spec{Name: CmdEnableExport, Action: authz.ActionChangeSettings, Group: authz.GroupConnect, Page: "/sources", Object: exportObject,
		GroupFor: func(_ *store.Tx, c command.Caller, _ authz.Object, _ json.RawMessage) (authz.Group, error) {
			if c.Level != authz.LevelWeb {
				return authz.GroupOwner, nil
			}
			return authz.GroupConnect, nil
		},
		Validate: func(tx *store.Tx, _ authz.Object, in json.RawMessage) error {
			_, err := m.planExport(tx, in)
			return err
		},
		Apply: func(c *command.Ctx) (any, error) {
			s, err := m.planExport(c.Tx, c.Input)
			if err != nil {
				return nil, err
			}
			if err := save(c.Tx, s, true); err != nil {
				return nil, err
			}
			if _, err := c.Emit(domain.Event{Type: EvRegistered, Object: s.ID, Payload: snapshot(s)}); err != nil {
				return nil, err
			}
			return s, nil
		}}
}

// planExport 按 harness 当前生效的声明组出要登记的来源：命令与周期只取声明（调用方给不了命令），
// 其余与 source.register_script 同一套校验。
func (m *mod) planExport(tx *store.Tx, in json.RawMessage) (domain.Source, error) {
	var r exportInput
	if err := strict(in, &r); err != nil {
		return domain.Source{}, err
	}
	es, err := Exporters(tx)
	if err != nil {
		return domain.Source{}, err
	}
	for _, e := range es {
		if e.Harness != r.Harness {
			continue
		}
		if e.Source != "" {
			return domain.Source{}, domain.NewError(domain.CodeConflict, "source "+e.Source+" already runs this conversation exporter", "manage it in the source list")
		}
		label := e.Agent
		if e.Name != nil {
			label = *e.Name
		}
		name, err := cleanName(domain.T(label.Zh, label.En))
		if err != nil {
			return domain.Source{}, err
		}
		if name, err = numbered(tx, name, e.SourceID); err != nil {
			return domain.Source{}, err
		}
		s := domain.Source{ID: e.SourceID, Name: name, Type: domain.SourceScript, Command: e.Command, Schedule: e.Schedule, Timeout: ExportTimeout,
			Outbound: domain.Outbound{Local: ScopeFull}, Enabled: true, HandlingMode: domain.HandlingDailyReview}
		return s, m.check(s, true)
	}
	return domain.Source{}, domain.NewError(domain.CodeNotFound, "no confirmed declaration of "+r.Harness+" declares a conversation exporter",
		"confirm the Agent's declaration in Settings › Agents first")
}
