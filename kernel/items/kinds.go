package items

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/jsonschema"
)

// Kinds 登记 kind 专属 spec 的 JSON Schema（§6.3）：登记了就校验，未登记则 spec 原样存取。
// 能力包加载器在加载时调用 Register；本包不认识任何具体 kind。schema 子集与校验在 kernel/jsonschema。
type Kinds struct {
	mu      sync.RWMutex
	schemas map[domain.Kind]map[string]any
}

func NewKinds() *Kinds { return &Kinds{schemas: map[domain.Kind]map[string]any{}} }

// Register 登记或替换 kind 的 spec schema；不受支持的关键字报错。
func (k *Kinds) Register(kind domain.Kind, schema json.RawMessage) error {
	if strings.TrimSpace(string(kind)) == "" {
		return fmt.Errorf("items: kind is empty")
	}
	s, err := jsonschema.Parse(schema)
	if err != nil {
		return fmt.Errorf("items: kind %q: %w", kind, err)
	}
	k.mu.Lock()
	k.schemas[kind] = s
	k.mu.Unlock()
	return nil
}

// CheckSchema 只检查 schema 是否在受支持的子集内，不登记；能力包加载器用它在登记前整体预检。
func (k *Kinds) CheckSchema(schema json.RawMessage) error {
	if _, err := jsonschema.Parse(schema); err != nil {
		return fmt.Errorf("items: %w", err)
	}
	return nil
}

// check 按 kind 的 schema 校验 spec；未登记（或 k 为 nil）直接通过。省略 spec 按空对象校验，
// 所以带 required 的 kind 必须给 spec。
func (k *Kinds) check(kind domain.Kind, spec json.RawMessage) error {
	if k == nil {
		return nil
	}
	k.mu.RLock()
	s, ok := k.schemas[kind]
	k.mu.RUnlock()
	if !ok {
		return nil
	}
	if len(bytes.TrimSpace(spec)) == 0 {
		spec = json.RawMessage(`{}`)
	}
	var v any
	if err := json.Unmarshal(spec, &v); err != nil {
		return invalid("spec is not valid JSON")
	}
	if err := jsonschema.Validate(s, v, "spec"); err != nil {
		return invalid("spec does not match the schema of kind " + string(kind) + ": " + err.Error())
	}
	return nil
}
