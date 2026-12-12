package domain

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// ExecutorPool is the ordered executors that may play one playbook role (role_executor, §6.5, §6.17): the first is the
// most preferred. JSON reads a single executor id ("exec") as well as a list (["exec_1", "exec_2"]); a pool of one is
// written back as the single id, so a mapping set before pools existed reads and writes exactly as it did.
type ExecutorPool []string

// UnmarshalJSON reads a string or a list of strings.
func (p *ExecutorPool) UnmarshalJSON(b []byte) error {
	var one string
	if err := json.Unmarshal(b, &one); err == nil {
		*p = ExecutorPool{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("an executor pool is an executor id or a list of executor ids")
	}
	*p = many
	return nil
}

// MarshalJSON writes a pool of one as the executor id, any other pool as a list.
func (p ExecutorPool) MarshalJSON() ([]byte, error) {
	if len(p) == 1 {
		return json.Marshal(p[0])
	}
	return json.Marshal([]string(p))
}

// MaxExecutorPool bounds the executors of one role.
const MaxExecutorPool = 16

// Normalized trims every executor id.
func (p ExecutorPool) Normalized() ExecutorPool {
	out := make(ExecutorPool, len(p))
	for i, e := range p {
		out[i] = strings.TrimSpace(e)
	}
	return out
}

// Check reports why the (normalized) pool cannot be used, empty when it can: 1 to 16 executor ids, none empty, none twice.
func (p ExecutorPool) Check() string {
	switch {
	case len(p) == 0:
		return "needs at least one executor id"
	case len(p) > MaxExecutorPool:
		return "takes at most 16 executors"
	}
	for i, e := range p {
		if e == "" {
			return "has an empty executor id"
		}
		if slices.Contains(p[:i], e) {
			return "lists executor " + e + " twice"
		}
	}
	return ""
}
