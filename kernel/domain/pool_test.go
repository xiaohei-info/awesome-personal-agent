package domain

import (
	"encoding/json"
	"testing"
)

// A role mapping written before pools (a single executor id) reads as a pool of one and is written back byte for byte;
// a list keeps its order; anything else is refused.
func TestExecutorPoolJSON(t *testing.T) {
	for in, want := range map[string]string{
		`{"impl":"exe-a"}`:           `{"impl":"exe-a"}`,
		`{"impl":["exe-a"]}`:         `{"impl":"exe-a"}`,
		`{"impl":["exe-b","exe-a"]}`: `{"impl":["exe-b","exe-a"]}`,
		`{"impl":[]}`:                `{"impl":[]}`,
	} {
		var m map[string]ExecutorPool
		if err := json.Unmarshal([]byte(in), &m); err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		if out, _ := json.Marshal(m); string(out) != want {
			t.Errorf("%s: written as %s, want %s", in, out, want)
		}
	}
	var m map[string]ExecutorPool
	if err := json.Unmarshal([]byte(`{"impl":3}`), &m); err == nil {
		t.Error("a number read as a pool")
	}
}

// A pool needs 1 to 16 executor ids, none empty (after trimming) and none twice.
func TestExecutorPoolCheck(t *testing.T) {
	for _, c := range []struct {
		pool ExecutorPool
		ok   bool
	}{{ExecutorPool{"a"}, true}, {ExecutorPool{" a ", "b"}, true}, {nil, false}, {ExecutorPool{"a", " "}, false}, {ExecutorPool{"a", "b", " a"}, false},
		{make(ExecutorPool, MaxExecutorPool+1), false}} {
		if got := c.pool.Normalized().Check() == ""; got != c.ok {
			t.Errorf("%q: accepted %v, want %v", c.pool, got, c.ok)
		}
	}
}
