package proc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

func TestProbeLivenessParsesActivityAndClipsAction(t *testing.T) {
	st := openStore(t, t.TempDir())
	d := New(st, config.Default(), Options{})
	t.Cleanup(d.Close)

	dir := t.TempDir()
	writeScript := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		return p
	}
	enqueueWith := func(id string, in *domain.RunInspect) {
		t.Helper()
		if err := st.Update(context.Background(), func(tx *store.Tx) error {
			_, err := Enqueue(tx, Request{
				Run:  domain.Run{ID: id, Category: domain.RunBackground, Target: "itm_" + id, TimeoutSec: 60},
				Spec: Spec{Command: []string{"true"}, Dir: dir, Inspect: in},
			}, time.Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Valid RFC3339Nano timestamp + control-character stripping + 120-rune clipping (UTF-8 safe).
	longAction := "bash (running):\tgo test\n\x07 " + strings.Repeat("测", 150)
	escaped := strings.NewReplacer("\t", `\t`, "\n", `\n`, "\x07", `\u0007`).Replace(longAction)
	sOK := writeScript("ok.sh", `printf '%s' '{"UpdatedAt":"2026-12-14T09:58:20.678Z","LastAction":"`+escaped+`"}'`)
	enqueueWith("run_ok", &domain.RunInspect{
		Command:        []string{"sh", sOK},
		LastActivityAt: "$.UpdatedAt",
		LastAction:     "$.LastAction",
	})
	res, err := d.ProbeLiveness(context.Background(), "run_ok")
	if err != nil {
		t.Fatalf("ProbeLiveness ok: %v", err)
	}
	wantAt := time.Date(2026, 12, 14, 9, 58, 20, 678000000, time.UTC)
	if res.ActivityAt == nil || !res.ActivityAt.Equal(wantAt) {
		t.Fatalf("ActivityAt = %v, want %v", res.ActivityAt, wantAt)
	}
	if len([]rune(res.Action)) != maxActionRunes {
		t.Fatalf("Action rune len = %d, want %d (%q)", len([]rune(res.Action)), maxActionRunes, res.Action)
	}
	if strings.ContainsAny(res.Action, "\n\r\t\x07") {
		t.Fatalf("Action still has control chars: %q", res.Action)
	}
	// Model readback on a liveness-only inspect declaration must return ErrNoInspect without running the command.
	if _, _, err := d.Inspect(context.Background(), "run_ok"); !errors.Is(err, ErrNoInspect) {
		t.Fatalf("Inspect on liveness-only run = %v, want ErrNoInspect", err)
	}

	// 2. Unparseable timestamp is treated as not reported (no error).
	sBadTS := writeScript("badts.sh", `printf '{"UpdatedAt":"not-a-date","LastAction":"edit (running): a.go"}'`)
	enqueueWith("run_badts", &domain.RunInspect{
		Command:        []string{"sh", sBadTS},
		LastActivityAt: "$.UpdatedAt",
		LastAction:     "$.LastAction",
	})
	res, err = d.ProbeLiveness(context.Background(), "run_badts")
	if err != nil {
		t.Fatalf("ProbeLiveness badts: %v", err)
	}
	if res.ActivityAt != nil || res.Action != "edit (running): a.go" {
		t.Fatalf("got %+v", res)
	}

	// 3. Declaration without last_activity_at returns ErrNoProbe.
	enqueueWith("run_noprobe", &domain.RunInspect{
		Command: []string{"sh", sOK},
		Model:   "$.Model",
	})
	if _, err := d.ProbeLiveness(context.Background(), "run_noprobe"); !errors.Is(err, ErrNoProbe) {
		t.Fatalf("ProbeLiveness noprobe = %v, want ErrNoProbe", err)
	}

	// 4. Non-zero exit returns error.
	sFail := writeScript("fail.sh", `echo "daemon down" >&2; exit 75`)
	enqueueWith("run_fail", &domain.RunInspect{
		Command:        []string{"sh", sFail},
		LastActivityAt: "$.UpdatedAt",
	})
	if _, err := d.ProbeLiveness(context.Background(), "run_fail"); err == nil {
		t.Fatal("expected error on non-zero exit")
	}
}
