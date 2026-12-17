package session

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/exec"
	"github.com/haacked/docket/internal/core/pr"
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

// beforeRun runs a function before each command, so a test can read what
// claude would find when the command starts.
type beforeRun struct {
	exec.Runner
	before func(exec.CommandSpec)
}

func (r beforeRun) Run(ctx context.Context, spec exec.CommandSpec) (exec.Result, error) {
	r.before(spec)
	return r.Runner.Run(ctx, spec)
}

// claude refuses a background launch in a directory nobody has trusted, so the
// entry has to be there when the command starts.
func TestABackgroundReviewTrustsItsCloneBeforeItLaunches(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)
	rec, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeBackground, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if rec.Dir != svc.Paths.CloneDir(unlisted.Org, unlisted.Repo, unlisted.Number) {
		t.Fatalf("dir = %q, want the tier-2 clone", rec.Dir)
	}
	launches := 0
	svc.Runner = beforeRun{Runner: bgRunner(unlisted.String()), before: func(spec exec.CommandSpec) {
		if !strings.Contains(spec.String(), "--bg") {
			return
		}
		launches++
		if !trustedIn(t, file, rec.Dir) {
			t.Errorf("claude does not trust %s when the launch starts", rec.Dir)
		}
	}}

	if _, err := svc.StartBackground(context.Background(), rec); err != nil {
		t.Fatalf("StartBackground: %v", err)
	}

	if launches != 1 {
		t.Errorf("launches = %d, want 1", launches)
	}
}

// A record keeps the account it was created under. claude keeps each account's
// trust in that account's own config, so a later change to the configured
// account must not move the write.
func TestTrustGoesToTheRecordsAccount(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	defaultFile := defaultClaudeConfig(t, svc)
	configFor := func(dir string) string {
		file := filepath.Join(dir, ".claude.json")
		if err := os.WriteFile(file, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		return file
	}
	named, later := t.TempDir(), t.TempDir()
	namedFile, laterFile := configFor(named), configFor(later)
	svc.Cfg.ClaudeConfigDir = named
	svc.Runner = bgRunner(unlisted.String())
	rec, _, err := svc.Prepare(context.Background(), unlisted, "claude", review.ModeBackground, review.IntentReview, "")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if rec.ClaudeConfigDir != named {
		t.Fatalf("account = %q, want %q", rec.ClaudeConfigDir, named)
	}
	svc.Cfg.ClaudeConfigDir = later

	if _, err := svc.StartBackground(context.Background(), rec); err != nil {
		t.Fatalf("StartBackground: %v", err)
	}

	if !trustedIn(t, namedFile, rec.Dir) {
		t.Errorf("the record's account does not trust %s", rec.Dir)
	}
	untouched(t, laterFile)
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

// A link at the clone's path leads to a directory docket did not make, and
// trusting the path would trust that directory for good.
func TestTrustLeavesACloneThatIsALinkElsewhere(t *testing.T) {
	for name, link := range map[string]func(rec review.Record) string{
		"the clone":        func(rec review.Record) string { return rec.Dir },
		"the repository":   func(rec review.Record) string { return filepath.Dir(rec.Dir) },
		"the organization": func(rec review.Record) string { return filepath.Dir(filepath.Dir(rec.Dir)) },
	} {
		t.Run(name, func(t *testing.T) {
			ghc := &fakeGH{login: "haacked", info: prInfo()}
			svc, _ := newService(t, ghc, newFakeGit())
			file := defaultClaudeConfig(t, svc)
			rec := prepareWith(t, svc, unlisted, "claude", review.IntentReview)
			at := link(rec)
			rest, err := filepath.Rel(at, rec.Dir)
			if err != nil {
				t.Fatal(err)
			}
			elsewhere := t.TempDir()
			if err := os.MkdirAll(filepath.Join(elsewhere, rest), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(at); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, at); err != nil {
				t.Fatal(err)
			}

			if err := svc.grantTrust(rec); err != nil {
				t.Fatalf("grantTrust: %v", err)
			}

			untouched(t, file)
		})
	}
}

// The index can name an org or a repo that is not one, and ".." would take the
// clone's expected path out of the clones directory.
func TestTrustLeavesARecordWhoseRefIsNotOne(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)
	rec := prepareWith(t, svc, unlisted, "claude", review.IntentReview)
	rec.Ref.Org, rec.Ref.Repo = "..", ".."
	rec.Dir = svc.Paths.CloneDir(rec.Ref.Org, rec.Ref.Repo, rec.Ref.Number)
	if err := os.MkdirAll(rec.Dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := svc.grantTrust(rec); err != nil {
		t.Fatalf("grantTrust: %v", err)
	}

	untouched(t, file)
}

// DOCKET_HOME can reach one directory under two spellings, and the index keeps
// the spelling a record was created under.
func TestTrustFollowsAnotherSpellingOfDocketsHome(t *testing.T) {
	for name, respell := range map[string]func(t *testing.T, home string) string{
		"a link": func(t *testing.T, home string) string {
			alias := filepath.Join(t.TempDir(), "docket")
			if err := os.Symlink(home, alias); err != nil {
				t.Fatal(err)
			}
			return alias
		},
		"another case": func(t *testing.T, home string) string {
			alias := strings.ToLower(home)
			if alias == home {
				alias = strings.ToUpper(home)
			}
			if _, err := os.Stat(alias); err != nil {
				t.Skip("this filesystem is case-sensitive")
			}
			return alias
		},
	} {
		for _, ref := range []pr.Ref{unlisted, listed} {
			t.Run(name+" "+ref.String(), func(t *testing.T) {
				ghc := &fakeGH{login: "haacked", info: prInfo()}
				svc, _ := newService(t, ghc, newFakeGit())
				file := defaultClaudeConfig(t, svc)
				rec := prepareWith(t, svc, ref, "claude", review.IntentReview)
				made := rec.Dir
				if err := os.MkdirAll(made, 0o755); err != nil {
					t.Fatal(err)
				}
				other, err := config.NewPaths(respell(t, svc.Paths.Home))
				if err != nil {
					t.Fatal(err)
				}
				if made == svc.Paths.Scratch {
					rec.Dir = other.Scratch
				} else {
					rec.Dir = other.CloneDir(rec.Ref.Org, rec.Ref.Repo, rec.Ref.Number)
				}

				if err := svc.grantTrust(rec); err != nil {
					t.Fatalf("grantTrust: %v", err)
				}

				if !trustedIn(t, file, made) {
					t.Errorf("claude does not trust %s", made)
				}
			})
		}
	}
}

// The index can spell a record's directory through a link and "..". Cleaning
// that spelling names another directory than the one the session runs in.
func TestTrustGoesToTheDirectoryTheSessionRunsIn(t *testing.T) {
	ghc := &fakeGH{login: "haacked", info: prInfo()}
	svc, _ := newService(t, ghc, newFakeGit())
	file := defaultClaudeConfig(t, svc)
	rec := prepareWith(t, svc, unlisted, "claude", review.IntentReview)
	made := rec.Dir
	inside := filepath.Join(made, "sub")
	if err := os.MkdirAll(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()
	if err := os.Symlink(inside, filepath.Join(elsewhere, "link")); err != nil {
		t.Fatal(err)
	}
	rec.Dir = elsewhere + "/link/.."

	if err := svc.grantTrust(rec); err != nil {
		t.Fatalf("grantTrust: %v", err)
	}

	if trustedIn(t, file, elsewhere) {
		t.Errorf("claude trusts %s, which docket did not make", elsewhere)
	}
	if !trustedIn(t, file, made) {
		t.Errorf("claude does not trust %s", made)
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

	if _, _, err := svc.Explain(context.Background(), unlisted, "claude", review.ModeBackground, review.IntentReview, ""); err != nil {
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
		t.Fatalf("err = %v, want ErrUntrusted so the trust prompt still takes over", err)
	}
	if !strings.Contains(err.Error(), "could not trust") {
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
