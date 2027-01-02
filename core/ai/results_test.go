package ai

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestResults(t *testing.T) {
	report := "Login selesai. Catatan:\n- commit dan push sudah.\n- file yang diubah: dua\n\n**Results:**\n" +
		"- commit: `3f2c1ab` Tambah form login\r\n" +
		"- commit: belum ada\n" +
		"- **PR:** [#12](https://github.com/a/b/pull/12).\n" +
		"- pr: belum dibuat\n" +
		"* file: /srv/toko/docs/login.md cara kerjanya\n" +
		"- test: `npm test` passed, 42 tests\n"
	want := []Result{{"commit", "3f2c1ab Tambah form login"}, {"pr", "https://github.com/a/b/pull/12"}, {"file", "/srv/toko/docs/login.md cara kerjanya"}, {"test", "npm test passed, 42 tests"}}
	if got := listed(report); !reflect.DeepEqual(got, want) {
		t.Errorf("listed = %q", got)
	}
	if got := listed(strings.Repeat("- test: "+strings.Repeat("é", 400)+"\n", 40)); len(got) != maxResults || len([]rune(got[0].Text)) != maxResult {
		t.Errorf("a long list has %d results, the first with %d characters", len(got), len([]rune(got[0].Text)))
	}

	// An answer without a list leaves the results of the turn before.
	r, now := &RunRecord{}, time.Now()
	for _, message := range []string{report, "Ya, benar."} {
		r.apply(&event{Name: "Stop", LastMessage: message}, &follower{}, now)
	}
	if !reflect.DeepEqual(r.Results, want) {
		t.Errorf("results after the next turn = %q", r.Results)
	}
	if got := Results([]RunRecord{{}, *r, {Results: want[:1]}}); !reflect.DeepEqual(got, want) {
		t.Errorf("results of the runs = %q", got)
	}
}

// TestInterrupted has the events of Codex in the order that a Windows computer once wrote them.
func TestInterrupted(t *testing.T) {
	r, now := &RunRecord{Provider: Codex, State: Working}, time.Now()
	for _, e := range []event{{Name: "Interrupt"}, {Name: "PostModelRequest", Status: "cancelled"}} {
		r.apply(&e, &follower{}, now)
	}
	if r.State != Idle || r.Turns != 1 || r.Problem == nil || *r.Problem != Interrupted {
		t.Errorf("%s after %d turns, %v", r.State, r.Turns, r.Problem)
	}
}
