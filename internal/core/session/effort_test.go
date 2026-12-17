package session

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/exec"
	"github.com/haacked/docket/internal/core/review"
)

var effortTable = config.Effort{Review: "xhigh", OwnPR: "high", Ask: "medium"}

// effortService is a service whose config.toml sets every [effort] level, and
// whose signed-in user is haacked. author wrote the pull request.
func effortService(t *testing.T, author string) (*Service, *fakeGH) {
	t.Helper()
	return effortServiceOn(t, author, newFakeGit())
}

func effortServiceOn(t *testing.T, author string, gitc *fakeGit) (*Service, *fakeGH) {
	t.Helper()
	info := prInfo()
	info.Author.Login = author
	ghc := &fakeGH{login: "haacked", info: info}
	svc, _ := newService(t, ghc, gitc)
	svc.Cfg.Effort = effortTable
	return svc, ghc
}

func effortOf(spec exec.CommandSpec) string {
	i := slices.Index(spec.Args, "--effort")
	if i < 0 || i+1 >= len(spec.Args) {
		return ""
	}
	return spec.Args[i+1]
}

func TestPrepareSetsTheEffortByKind(t *testing.T) {
	for _, tc := range []struct {
		name, author, override, want string
	}{
		{"someone else's", "someone", "", "xhigh"},
		{"your own", "haacked", "", "high"},
		{"the override on someone else's", "someone", "low", "low"},
		{"the override on your own", "haacked", "max", "max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := effortService(t, tc.author)

			rec, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, tc.override)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}

			if rec.Effort != tc.want {
				t.Errorf("effort = %q, want %q", rec.Effort, tc.want)
			}
			if got := storedByID(t, svc, rec.ID).Effort; got != tc.want {
				t.Errorf("stored effort = %q, want %q", got, tc.want)
			}
			_, spec, err := svc.LaunchSpec(context.Background(), rec)
			if err != nil {
				t.Fatalf("LaunchSpec: %v", err)
			}
			if got := effortOf(spec); got != tc.want {
				t.Errorf("launch %s passes --effort %q, want %q", spec, got, tc.want)
			}
		})
	}
}

// resolve reads the cached login, which a fresh install does not have. Prepare
// learns the login afterwards, so it has to pick the level again.
func TestPrepareTakesTheOwnLevelOnceItLearnsTheLogin(t *testing.T) {
	svc, _ := effortService(t, "haacked")
	svc.Cfg.GitHubUser = ""

	rec, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeBackground, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}

	if !rec.OwnPR || rec.Effort != "high" {
		t.Errorf("own = %v with effort %q, want your own pull request at high", rec.OwnPR, rec.Effort)
	}
}

func TestExplainPassesTheEffortPrepareWould(t *testing.T) {
	for _, tc := range []struct {
		name, author, login, override, want string
		mode                                review.Mode
	}{
		{"someone else's in the background", "someone", "haacked", "", "xhigh", review.ModeBackground},
		{"your own in the terminal", "haacked", "haacked", "", "high", review.ModeInteractive},
		{"the override", "someone", "haacked", "low", "low", review.ModeBackground},
		// A dry run asks GitHub for no login, so it cannot tell the pull
		// request is your own.
		{"your own with no cached login", "haacked", "", "", "xhigh", review.ModeBackground},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := effortService(t, tc.author)
			svc.Cfg.GitHubUser = tc.login

			_, spec, err := svc.Explain(context.Background(), unlisted, "claude", tc.mode, review.IntentReview, tc.override)
			if err != nil {
				t.Fatalf("Explain: %v", err)
			}

			if got := effortOf(spec); got != tc.want {
				t.Errorf("dry run %s passes --effort %q, want %q", spec, got, tc.want)
			}
		})
	}
}

func TestExplainAndPrepareRefuseALevelClaudeDoesNotAccept(t *testing.T) {
	svc, _ := effortService(t, "someone")

	if _, _, err := svc.Explain(context.Background(), unlisted, "claude", review.ModeBackground, review.IntentReview, "huge"); err == nil {
		t.Error("Explain accepted --effort huge")
	}
	if _, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeBackground, review.IntentReview, "huge"); err == nil {
		t.Error("Prepare accepted --effort huge")
	}
	if records := stored(t, svc); len(records) != 0 {
		t.Errorf("a refused level left %d records, want none", len(records))
	}
}

func TestAnEmptyTablePassesNoEffort(t *testing.T) {
	svc, _ := effortService(t, "someone")
	svc.Cfg.Effort = config.Effort{}

	_, spec, err := svc.Explain(context.Background(), unlisted, "claude", review.ModeBackground, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}

	if strings.Contains(spec.String(), "--effort") {
		t.Errorf("spec = %s, want no --effort so claude reads the user's settings", spec)
	}
}

// codex launches with no effort, so its record stores none, whatever the table
// or the override says.
var engineEffortRows = []struct {
	name, engine, author, override, want string
}{
	{"claude on someone else's", "claude", "someone", "", "xhigh"},
	{"claude on your own", "claude", "haacked", "", "high"},
	{"claude with the override", "claude", "someone", "max", "max"},
	{"codex on someone else's", "codex", "someone", "", ""},
	{"codex on your own", "codex", "haacked", "", ""},
	{"codex with the override", "codex", "someone", "max", ""},
}

func TestTheRecordStoresTheEffortItsEngineRunsAt(t *testing.T) {
	for _, tc := range engineEffortRows {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := effortService(t, tc.author)

			rec, _, err := svc.Prepare(context.Background(), unlisted, tc.engine, review.ModeInteractive, review.IntentReview, tc.override)
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			if rec.Effort != tc.want || storedByID(t, svc, rec.ID).Effort != tc.want {
				t.Errorf("effort = %q, stored %q, want %q", rec.Effort, storedByID(t, svc, rec.ID).Effort, tc.want)
			}
			_, spec, err := svc.LaunchSpec(context.Background(), rec)
			if err != nil {
				t.Fatalf("LaunchSpec: %v", err)
			}
			if got := effortOf(spec); got != tc.want || (tc.want == "" && strings.Contains(spec.String(), "effort")) {
				t.Errorf("launch %s passes effort %q, want %q", spec, got, tc.want)
			}
		})
	}
}

// Prepare appends the record before it clones, and a failed clone leaves that
// record stored.
func TestTheRecordAFailedCloneLeavesStoresTheEffortItsEngineRunsAt(t *testing.T) {
	for _, tc := range engineEffortRows {
		t.Run(tc.name, func(t *testing.T) {
			gitc := newFakeGit()
			gitc.failAt = "fetch"
			svc, _ := effortServiceOn(t, tc.author, gitc)

			if _, _, err := svc.Prepare(context.Background(), unlisted, tc.engine, review.ModeInteractive, review.IntentReview, tc.override); err == nil {
				t.Fatal("Prepare succeeded, want the fetch failure")
			}

			records := stored(t, svc)
			if len(records) != 1 {
				t.Fatalf("records = %d, want 1", len(records))
			}
			if records[0].Effort != tc.want {
				t.Errorf("stored effort = %q, want %q", records[0].Effort, tc.want)
			}
		})
	}
}

// A re-review takes the config's level without an override.
func TestARereviewStoresTheEffortItsEngineRunsAt(t *testing.T) {
	for _, tc := range []struct {
		name, engine, author, want string
	}{
		{"claude on someone else's", "claude", "someone", "xhigh"},
		{"claude on your own", "claude", "haacked", "high"},
		{"codex on someone else's", "codex", "someone", ""},
		{"codex on your own", "codex", "haacked", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := effortService(t, tc.author)
			rec, _, err := svc.Prepare(context.Background(), unlisted, tc.engine, review.ModeInteractive, review.IntentReview, "")
			if err != nil {
				t.Fatalf("Prepare: %v", err)
			}
			rec.State = review.StateUnreviewed
			rec.Effort = "low"

			rearmed, err := svc.Rereview(context.Background(), rec, review.IntentOverwrite, review.ModeInteractive)
			if err != nil {
				t.Fatalf("Rereview: %v", err)
			}

			if rearmed.Effort != tc.want || storedByID(t, svc, rec.ID).Effort != tc.want {
				t.Errorf("effort = %q, stored %q, want %q", rearmed.Effort, storedByID(t, svc, rec.ID).Effort, tc.want)
			}
		})
	}
}

// claude does not keep --effort across --resume, so every resume passes the
// stored level.
func TestAResumePassesTheStoredEffort(t *testing.T) {
	svc, _ := effortService(t, "someone")
	rec, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, "low")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	rec, _, err = svc.LaunchSpec(context.Background(), rec)
	if err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}
	svc.Cfg.Effort.Review = "max"

	_, spec, err := svc.ResumeSpec(context.Background(), rec)
	if err != nil {
		t.Fatalf("ResumeSpec: %v", err)
	}

	if !strings.Contains(spec.String(), "--resume") || effortOf(spec) != "low" {
		t.Errorf("resume %s, want --resume at the stored low", spec)
	}
}

func TestExplainToAskRunsAtTheAskLevel(t *testing.T) {
	svc, _ := effortService(t, "someone")
	notesFor(t, svc, unlisted)

	_, spec, err := svc.Explain(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentAsk, "max")
	if err != nil {
		t.Fatalf("Explain: %v", err)
	}

	if got := effortOf(spec); got != "medium" {
		t.Errorf("ask %s passes --effort %q, want the ask level medium", spec, got)
	}
}

// The ask level reaches only the ask launch. A stored ask level would become the
// level of the next resume of the review session.
func TestAskSpecRunsAtTheAskLevelAndKeepsTheReviewsLevel(t *testing.T) {
	svc, _ := effortService(t, "someone")
	rec, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeInteractive, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	rec, _, err = svc.LaunchSpec(context.Background(), rec)
	if err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}
	ghc := svc.GH.(*fakeGH)
	ghc.reviews = []review.GHReview{myPending()}
	rec, err = svc.AfterExit(context.Background(), rec, nil)
	if err != nil {
		t.Fatalf("AfterExit: %v", err)
	}
	notesFor(t, svc, unlisted)

	asked, spec, err := svc.AskSpec(rec)
	if err != nil {
		t.Fatalf("AskSpec: %v", err)
	}
	if got := effortOf(spec); got != "medium" {
		t.Errorf("ask %s passes --effort %q, want the ask level medium", spec, got)
	}
	if asked.Effort != "xhigh" || storedByID(t, svc, rec.ID).Effort != "xhigh" {
		t.Errorf("effort = %q, stored %q, want the review's xhigh kept", asked.Effort, storedByID(t, svc, rec.ID).Effort)
	}

	again, spec, err := svc.AskSpec(asked)
	if err != nil {
		t.Fatalf("AskSpec again: %v", err)
	}
	if !strings.Contains(spec.String(), "--resume "+asked.AskSessionID) || effortOf(spec) != "medium" {
		t.Errorf("second ask %s, want a resume of %s at medium", spec, asked.AskSessionID)
	}
	if again.Effort != "xhigh" {
		t.Errorf("effort after the second ask = %q, want the review's xhigh", again.Effort)
	}

	_, spec, err = svc.ResumeSpec(context.Background(), again)
	if err != nil {
		t.Fatalf("ResumeSpec: %v", err)
	}
	if effortOf(spec) != "xhigh" {
		t.Errorf("review resume %s, want the review's xhigh", spec)
	}

	explained, err := svc.ExplainAsk(again)
	if err != nil {
		t.Fatalf("ExplainAsk: %v", err)
	}
	if effortOf(explained) != "medium" {
		t.Errorf("dry-run ask %s, want medium", explained)
	}
}

func TestAnAskWithNoAskLevelPassesNoEffort(t *testing.T) {
	svc, _ := effortService(t, "someone")
	svc.Cfg.Effort.Ask = ""
	rec := adopted(t, svc, unlisted)

	_, spec, err := svc.AskSpec(rec)
	if err != nil {
		t.Fatalf("AskSpec: %v", err)
	}

	if strings.Contains(spec.String(), "--effort") {
		t.Errorf("ask %s passes --effort, want none: the ask level does not fall back to review", spec)
	}
}

// A re-review takes the level from config.toml as it reads now, whatever
// level the record ran at before.
func TestRereviewTakesTheLevelFromConfigByKind(t *testing.T) {
	for _, tc := range []struct {
		name, author, want string
	}{
		{"someone else's", "someone", "xhigh"},
		{"your own", "haacked", "high"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, _ := effortService(t, tc.author)
			rec := adopted(t, svc, unlisted)
			rec.Effort = "low"

			spec, err := svc.ExplainRereview(context.Background(), rec, review.IntentOverwrite, review.ModeBackground)
			if err != nil {
				t.Fatalf("ExplainRereview: %v", err)
			}
			if got := effortOf(spec); got != tc.want {
				t.Errorf("dry run %s passes --effort %q, want %q", spec, got, tc.want)
			}

			rearmed, err := svc.Rereview(context.Background(), rec, review.IntentOverwrite, review.ModeInteractive)
			if err != nil {
				t.Fatalf("Rereview: %v", err)
			}
			if rearmed.Effort != tc.want || storedByID(t, svc, rec.ID).Effort != tc.want {
				t.Errorf("effort = %q, want %q", rearmed.Effort, tc.want)
			}
		})
	}
}

// A restart launches a new background session, which has to pass the record's
// level again.
func TestRestartPassesTheRecordsEffort(t *testing.T) {
	r := refusedForUsage(t)
	rec := storedByID(t, r.svc, r.rec.ID)
	rec.State = review.StateNotStarted
	rec.BGID = ""
	rec.Effort = "low"

	if _, err := r.svc.Restart(context.Background(), rec); err != nil {
		t.Fatalf("Restart: %v", err)
	}

	starts := claudeCalls(r.runner.Calls, "--bg")
	if got := effortOf(starts[len(starts)-1]); got != "low" {
		t.Errorf("restart passes --effort %q, want low:\n%s", got, strings.Join(r.runner.Lines(), "\n"))
	}
}

// A session refused for the account's usage starts again under the fallback
// account at the record's level.
func TestARelaunchUnderTheFallbackKeepsTheEffort(t *testing.T) {
	r := refusedForUsage(t)
	rec := storedByID(t, r.svc, r.rec.ID)
	rec.Effort = "low"
	if err := r.svc.append(rec); err != nil {
		t.Fatal(err)
	}

	r.poll(t)

	starts := launches(r.runner, r.fallback)
	if len(starts) != 1 || effortOf(starts[0]) != "low" {
		t.Errorf("starts under the fallback = %v, want one with --effort low", starts)
	}
}
