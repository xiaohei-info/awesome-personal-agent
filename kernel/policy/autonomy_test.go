package policy

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

var defaultsActor = domain.Actor{Type: domain.ActorSystem, Principal: "kernel:defaults", Via: domain.ViaClock}

// 代办约定转自治约定（§16.5，D1）：升级前的部署（最新一版文档没有 autonomy）写一版新策略：预设「常规自动」、没有逐行覆盖，
// 补充说明与原 injection.standing_rules 逐字相同，记 policy.changed；第二次不再写；新安装（没有存过任何一版）保持「先问我」。
func TestMigrateToAutonomy(t *testing.T) {
	const rules = "团队 A：他人 PR 评审请求直接接下派审\n- 周报草稿直接发给我看（含「引号」与 <tag>）"
	s := open(t)
	if err := s.Update(ctx, func(tx *store.Tx) error {
		_, done, err := MigrateToAutonomy(tx, defaultsActor)
		if done {
			t.Fatal("a new install has nothing to migrate")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.View(ctx, func(tx *store.Tx) error {
		v, p, err := Current(tx)
		if v != 0 || p.Autonomy.Preset != PresetAskMe {
			t.Fatalf("new install: v%d %+v", v, p.Autonomy)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	old := `{"disturb":{"routes":{"decision":"inject"}},"injection":{"standing_rules":` + string(jsonOf(rules)) + `,"due_window_hours":12}}`
	if err := s.Update(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec("INSERT INTO policy_version (version, doc, at) VALUES (1, ?, 1)", old)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		if err := s.Update(ctx, func(tx *store.Tx) error {
			v, done, err := MigrateToAutonomy(tx, defaultsActor)
			if done != (round == 0) || err != nil || (round == 0 && v != 2) {
				t.Fatalf("round %d: v%d done=%v err=%v", round, v, done, err)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.View(ctx, func(tx *store.Tx) error {
		v, p, err := Current(tx)
		if err != nil {
			return err
		}
		if v != 2 || p.Autonomy.Preset != PresetRoutine || p.Autonomy.Rows != nil || p.Autonomy.Supplement != rules || p.Injection.DueWindowHours != 12 {
			t.Fatalf("migrated: v%d %+v %+v", v, p.Autonomy, p.Injection)
		}
		first, err := At(tx, 1)
		if err != nil || first.Autonomy.Preset != PresetAskMe {
			t.Fatalf("the old version is not rewritten: %+v %v", first.Autonomy, err)
		}
		raw, err := StoredRaw(tx, "injection")
		if err != nil || string(raw["injection"]) == "" || strings.Contains(string(raw["injection"]), "standing_rules") {
			t.Fatalf("the retired key is no longer written: %s %v", raw["injection"], err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// 规整：旧文档没有预设读作「先问我」；未知预设、未知行键、行值不是 auto/owner、补充说明超长都拒收。
func TestNormalizeAutonomy(t *testing.T) {
	for _, bad := range []Autonomy{{Preset: "wild"}, {Rows: map[string]string{"merge": "auto"}}, {Rows: map[string]string{"work.fix": "auto"}},
		{Rows: map[string]string{"merge_own": "yes"}}, {Supplement: string(make([]rune, MaxSupplementRunes+1))}} {
		a := bad
		if err := normalizeAutonomy(&a); err == nil {
			t.Fatalf("%+v accepted", bad)
		}
	}
	a := Autonomy{Supplement: "  x \n"}
	if err := normalizeAutonomy(&a); err != nil || a.Preset != PresetAskMe || a.Supplement != "x" {
		t.Fatalf("%+v %v", a, err)
	}
}

func jsonOf(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
