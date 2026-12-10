package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haacked/docket/internal/core/review"
)

// defaultClaudeConfig gives claude's default account a config file of its own
// and returns its path.
func defaultClaudeConfig(t *testing.T, svc *Service) string {
	t.Helper()
	svc.Cfg.ClaudeDefaultDir = filepath.Join(t.TempDir(), ".claude")
	file := svc.Cfg.ClaudeLoginFile("")
	if err := os.WriteFile(file, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

// trustedIn reads whether claude's config at file trusts dir.
func trustedIn(t *testing.T, file, dir string) bool {
	t.Helper()
	key, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg struct {
		Projects map[string]struct {
			HasTrustDialogAccepted bool `json:"hasTrustDialogAccepted"`
		} `json:"projects"`
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("%s does not parse: %v", file, err)
	}
	return cfg.Projects[key].HasTrustDialogAccepted
}

func untouched(t *testing.T, file string) {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != `{}` {
		t.Errorf("claude's config changed to %s", data)
	}
}

func TestABackgroundReviewTrustsItsClone(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)

	rec := startedBackground(t, svc, bgRunner(unlisted.String()))

	if rec.Dir != svc.Paths.CloneDir(unlisted.Org, unlisted.Repo, unlisted.Number) {
		t.Fatalf("dir = %q, want the tier-2 clone", rec.Dir)
	}
	if !trustedIn(t, file, rec.Dir) {
		t.Errorf("claude does not trust %s", rec.Dir)
	}
}

// A record runs under the account the rotation picked. claude keeps each
// account's trust in that account's own config.
func TestTrustGoesToTheRecordsAccount(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	defaultFile := defaultClaudeConfig(t, svc)
	named := t.TempDir()
	svc.Cfg.ClaudeConfigDir = named
	namedFile := filepath.Join(named, ".claude.json")
	if err := os.WriteFile(namedFile, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rec := startedBackground(t, svc, bgRunner(unlisted.String()))

	if rec.ClaudeConfigDir != named {
		t.Fatalf("account = %q, want %q", rec.ClaudeConfigDir, named)
	}
	if !trustedIn(t, namedFile, rec.Dir) {
		t.Errorf("the record's account does not trust %s", rec.Dir)
	}
	untouched(t, defaultFile)
}

func TestATerminalReviewTrustsTheScratchDirectory(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)
	rec := prepareWith(t, svc, listed, "claude", review.IntentReview)

	launched, _, err := svc.LaunchSpec(context.Background(), rec)
	if err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}

	if launched.Dir != svc.Paths.Scratch {
		t.Fatalf("dir = %q, want the scratch directory of a tier-1 review", launched.Dir)
	}
	if !trustedIn(t, file, svc.Paths.Scratch) {
		t.Error("claude does not trust the scratch directory")
	}
	if launched.Err != "" {
		t.Errorf("err = %q, want none", launched.Err)
	}
}

func TestAQuestionSessionTrustsItsClone(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)
	notesFor(t, svc, unlisted)
	rec := prepareWith(t, svc, unlisted, "claude", review.IntentAsk)

	if _, _, err := svc.AskSpec(rec); err != nil {
		t.Fatalf("AskSpec: %v", err)
	}

	if !trustedIn(t, file, rec.Dir) {
		t.Errorf("claude does not trust %s", rec.Dir)
	}
}

// A record's directory comes from the index, which another process or a hand
// edit can change. docket trusts only the directories it made.
func TestTrustLeavesADirectoryDocketDidNotMake(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)
	rec := prepareWith(t, svc, unlisted, "claude", review.IntentReview)

	for name, dir := range map[string]string{
		"another directory":            t.TempDir(),
		"the clones directory":         svc.Paths.Clones,
		"another pull request's clone": svc.Paths.CloneDir(unlisted.Org, unlisted.Repo, unlisted.Number+1),
		"a directory inside the clone": filepath.Join(rec.Dir, "sub"),
	} {
		t.Run(name, func(t *testing.T) {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			moved := rec
			moved.Dir = dir
			if _, _, err := svc.LaunchSpec(context.Background(), moved); err != nil {
				t.Fatalf("LaunchSpec: %v", err)
			}
			untouched(t, file)
		})
	}
}

func TestACodexReviewWritesNothingToClaude(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)
	rec := prepareWith(t, svc, unlisted, "codex", review.IntentReview)

	if _, _, err := svc.LaunchSpec(context.Background(), rec); err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}

	untouched(t, file)
}

// A dry run reports what would run and writes nothing, claude's config
// included.
func TestADryRunTrustsNothing(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)
	rec := prepareWith(t, svc, unlisted, "claude", review.IntentReview)

	if _, _, err := svc.Explain(context.Background(), unlisted, "claude", review.ModeBackground, review.IntentReview); err != nil {
		t.Fatalf("Explain: %v", err)
	}
	if _, err := svc.ExplainResume(rec); err != nil {
		t.Fatalf("ExplainResume: %v", err)
	}
	notStarted := rec
	notStarted.State = review.StateNotStarted
	notStarted.Mode = review.ModeBackground
	if _, err := svc.ExplainRestart(context.Background(), notStarted); err != nil {
		t.Fatalf("ExplainRestart: %v", err)
	}

	untouched(t, file)
}

// When docket cannot write the trust, claude refuses the launch the way it did
// before docket wrote any, and the refusal says why docket could not.
func TestARefusalForTrustSaysWhyDocketCouldNotTrust(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)
	if err := os.WriteFile(file, []byte(`{"projects":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := refusedLaunch(t, svc, untrustedStderr)

	if !errors.Is(err, ErrUntrusted) {
		t.Errorf("err = %v, want ErrUntrusted so the trust prompt still takes over", err)
	}
	if err == nil || !strings.Contains(err.Error(), "could not trust") {
		t.Errorf("err = %v, want it to say docket could not trust the clone", err)
	}
}

func TestATerminalLaunchKeepsGoingWhenTrustFails(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)
	if err := os.WriteFile(file, []byte(`not json`), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := prepareWith(t, svc, unlisted, "claude", review.IntentReview)

	_, spec, err := svc.LaunchSpec(context.Background(), rec)
	if err != nil {
		t.Fatalf("LaunchSpec: %v", err)
	}

	if spec.Path == "" {
		t.Error("no command to run")
	}
}
