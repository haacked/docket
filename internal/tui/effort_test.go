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
