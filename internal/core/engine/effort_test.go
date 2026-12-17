package engine

import (
	"slices"
	"testing"
	"time"

	"github.com/haacked/docket/internal/core/exec"
	"github.com/haacked/docket/internal/core/review"
)

// claude does not keep --effort across --resume, so every launch of a session
// passes the record's level again. attach joins a session that is already
// running at its level, so it carries none. An empty level passes no flag, so
// claude reads the user's settings.
func TestEveryClaudeLaunchPassesTheRecordsEffort(t *testing.T) {
	for _, level := range []string{"xhigh", ""} {
		rec := record()
		rec.Effort = level
		resume, _ := Claude{}.Resume(rec, Paths{})
		reopen, _ := Claude{}.OpenSpec(rec, BGStatus{}, Paths{})
		for name, spec := range map[string]exec.CommandSpec{
			"start":      Claude{}.Start(rec, Paths{}),
			"ask":        Claude{}.Ask(rec, Paths{}),
			"resume":     resume,
			"background": Claude{}.StartBackground(rec, Paths{}),
			"reopen":     reopen,
		} {
			if got := flagValue(spec, "--effort"); got != level || (level == "" && slices.Contains(spec.Args, "--effort")) {
				t.Errorf("%s command %s passes --effort %q, want %q", name, spec, got, level)
			}
		}
	}
}

func TestAttachingToALiveBackgroundSessionPassesNoEffort(t *testing.T) {
	rec := record()
	rec.Effort = "xhigh"
	rec.BGID = "6d681a76"

	spec, _ := Claude{}.OpenSpec(rec, BGStatus{Live: true}, Paths{})

	if !slices.Contains(spec.Args, "attach") || slices.Contains(spec.Args, "--effort") {
		t.Errorf("args = %q, want an attach with no --effort", spec.Args)
	}
}

// The prompt is the last argument of an interactive start, so a flag after it
// would be read as part of the session's first message.
func TestEffortComesBeforeThePrompt(t *testing.T) {
	rec := record()
	rec.Effort = "high"
	for name, spec := range map[string]exec.CommandSpec{
		"start": Claude{}.Start(rec, Paths{}),
		"ask":   Claude{}.Ask(rec, Paths{}),
	} {
		if i := slices.Index(spec.Args, "--effort"); i < 0 || i > len(spec.Args)-3 {
			t.Errorf("%s args = %q, want --effort and its level before the prompt", name, spec.Args)
		}
	}
}

// --disallowedTools takes every argument after it, so an --effort after it
// would become a tool name and the session would run at the user's level.
func TestABackgroundReviewPassesEffortBeforeTheToolDeny(t *testing.T) {
	rec := record()
	rec.Effort = "max"
	args := Claude{}.StartBackground(rec, Paths{}).Args

	effort, deny := slices.Index(args, "--effort"), slices.Index(args, "--disallowedTools")
	if effort < 0 || deny < 0 || effort > deny {
		t.Errorf("args = %q, want --effort before --disallowedTools", args)
	}
	if !slices.Equal(args[len(args)-2:], []string{"--disallowedTools", "mcp__docket"}) {
		t.Errorf("args = %q, want --disallowedTools mcp__docket at the end", args)
	}
}

// review-code under codex runs each reviewer as its own codex exec at the
// effort in that reviewer's own config, so docket passes codex nothing.
func TestCodexIgnoresTheRecordsEffort(t *testing.T) {
	specs := func(rec review.Record) map[string]string {
		resume, _ := Codex{}.Resume(rec, Paths{Grant: grants})
		return map[string]string{
			"start":  Codex{}.Start(rec, Paths{Grant: grants}).String(),
			"ask":    Codex{}.Ask(rec, Paths{Grant: grants}).String(),
			"resume": resume.String(),
		}
	}
	rec := codexRecord("/tmp/clone", time.Now())
	rec.SessionID = "01998e2c-0000-7000-8000-000000000001"
	without := specs(rec)

	rec.Effort = "xhigh"
	for name, line := range specs(rec) {
		if line != without[name] {
			t.Errorf("%s command = %s, want it unchanged from %s", name, line, without[name])
		}
	}
}

func TestOnlyClaudeTakesEffort(t *testing.T) {
	if got := EffortNames(); !slices.Equal(got, []string{"claude"}) {
		t.Errorf("EffortNames() = %v, want [claude]", got)
	}
}
