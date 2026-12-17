package tui

import (
	"strings"
	"testing"

	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/exec"
	"github.com/haacked/docket/internal/tui/msg"
)

// The screen's override reaches the command the review would run, and an empty
// one leaves the level to config.toml.
func TestTheNewReviewScreensEffortReachesTheDryRun(t *testing.T) {
	for _, tc := range []struct{ override, want string }{
		{"low", "--effort low"},
		{"", "--effort xhigh"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			svc, runner := batchService(t)
			svc.Cfg.GitHubUser = "haacked"
			svc.Cfg.Effort = config.Effort{Review: "xhigh"}
			runner.Results["/reviews"] = exec.Result{Stdout: "[]"}
			a := New(svc, svc.Cfg, "", true)

			_, cmd := a.Update(msg.StartReview{Input: "haacked/docket#7", Engine: "claude", Background: true, Effort: tc.override})

			status := only[statusMsg](t, cmd)
			if !strings.Contains(status.text, tc.want) {
				t.Errorf("the dry run reports %q, want %s", status.text, tc.want)
			}
		})
	}
}

// Outside a dry run, the screen's override is the level the prepared record
// stores, and an empty one leaves the level to config.toml.
func TestTheNewReviewScreensEffortReachesThePreparedRecord(t *testing.T) {
	for _, tc := range []struct{ override, want string }{
		{"low", "low"},
		{"", "xhigh"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			svc, _ := cloningService(t)
			svc.Cfg.Effort = config.Effort{Review: "xhigh"}
			a := New(svc, svc.Cfg, "", false)

			_, cmd := a.Update(msg.StartReview{Input: "haacked/docket#7", Engine: "claude", Background: true, Effort: tc.override})

			prepared := only[preparedMsg](t, cmd)
			if prepared.record.Effort != tc.want {
				t.Errorf("the prepared record's effort = %q, want %q", prepared.record.Effort, tc.want)
			}
		})
	}
}
