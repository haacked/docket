package tui

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/BurntSushi/toml"
	"github.com/charmbracelet/x/ansi"

	"github.com/haacked/docket/internal/core/account"
	"github.com/haacked/docket/internal/core/session"
	"github.com/haacked/docket/internal/core/usage"
	"github.com/haacked/docket/internal/tui/msg"
	"github.com/haacked/docket/internal/tui/screens/accounts"
)

const (
	maxDir        = "/opt/claude-max"
	automationDir = "/opt/claude-automation"
)

// accountsApp is the root over a real service whose config.toml names max,
// then automation, then claude's default login. HOME and CLAUDE_CONFIG_DIR
// point away from the real ones.
func accountsApp(t *testing.T, dryRun bool) (App, *session.Service) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	svc, _ := batchService(t)
	svc.Cfg.ClaudeDefaultDir = filepath.Join(home, ".claude")
	body := `github_user = "haacked"
claude_config_dir = "` + maxDir + `"
claude_fallback_config_dirs = ["` + automationDir + `", "~/.claude"]
`
	if err := os.WriteFile(svc.Paths.Config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if loaded, err := svc.ReloadConfig(); err != nil || !loaded {
		t.Fatalf("ReloadConfig = %v, %v", loaded, err)
	}
	return New(svc, svc.Config(), "", dryRun), svc
}

// limit records a usage limit on dir that resets in five hours.
func limit(t *testing.T, svc *session.Service, dir string) time.Time {
	t.Helper()
	return limitFor(t, svc, dir, 5*time.Hour)
}

// limitFor records a usage limit on dir that resets after d.
func limitFor(t *testing.T, svc *session.Service, dir string, d time.Duration) time.Time {
	t.Helper()
	until := time.Now().Add(d).Truncate(time.Second)
	if err := account.Append(svc.Paths.Limits, account.Limit{Account: dir, At: time.Now(), Until: until}); err != nil {
		t.Fatal(err)
	}
	return until
}

func rotationKeys(t *testing.T, path string) (head string, fallbacks []string) {
	t.Helper()
	var keys struct {
		Head      string   `toml:"claude_config_dir"`
		Fallbacks []string `toml:"claude_fallback_config_dirs"`
	}
	if _, err := toml.DecodeFile(path, &keys); err != nil {
		t.Fatal(err)
	}
	return keys.Head, keys.Fallbacks
}

// onAccounts opens the accounts screen and hands it the rotation it read.
func onAccounts(t *testing.T, a App) App {
	t.Helper()
	next, cmd := a.Update(msg.OpenAccounts{})
	next, _ = next.(App).Update(only[rotationLoadedMsg](t, cmd))
	return next.(App)
}

func TestCOnTheDashboardOpensTheAccountsScreen(t *testing.T) {
	a, _ := accountsApp(t, false)

	_, cmd := a.Update(tea.KeyPressMsg{Code: 'c', Text: "c"})

	only[msg.OpenAccounts](t, cmd)
}

func TestOpeningTheAccountsScreenReadsTheRotation(t *testing.T) {
	a, svc := accountsApp(t, false)
	until := limit(t, svc, maxDir)
	profile := `{"oauthAccount":{"emailAddress":"me@home.example","organizationType":"claude_max"}}`
	if err := os.WriteFile(svc.Config().ClaudeLoginFile(""), []byte(profile), 0o600); err != nil {
		t.Fatal(err)
	}

	next, cmd := a.Update(msg.OpenAccounts{})
	a = next.(App)
	if a.screen != msg.Accounts || !a.accts.Loading {
		t.Fatalf("screen = %v, loading = %v, want the accounts screen waiting on the rotation", a.screen, a.accts.Loading)
	}
	next, _ = a.Update(only[rotationLoadedMsg](t, cmd))
	a = next.(App)

	want := []accounts.Row{
		{Dir: maxDir, Until: until},
		{Dir: automationDir, Next: true},
		{Dir: "", Label: "me@home.example Max"},
	}
	if a.accts.Loading || !slices.EqualFunc(a.accts.Rows, want, func(x, y accounts.Row) bool {
		return x.Dir == y.Dir && x.Label == y.Label && x.Until.Equal(y.Until) && x.Next == y.Next
	}) {
		t.Errorf("rows = %+v, want %+v", a.accts.Rows, want)
	}
}

func TestEnterMakesTheAccountTheDefaultInConfigToml(t *testing.T) {
	a, svc := accountsApp(t, false)
	a = onAccounts(t, a)
	a.accts.Cursor = 1

	next, cmd := a.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	next, cmd = next.(App).Update(only[msg.UseAccount](t, cmd))
	used := only[accountUsedMsg](t, cmd)
	next, cmd = next.(App).Update(used)
	a = next.(App)

	if used.err != nil {
		t.Fatalf("UseAccount: %v", used.err)
	}
	head, fallbacks := rotationKeys(t, svc.Paths.Config)
	if head != automationDir || !slices.Equal(fallbacks, []string{maxDir, "~/.claude"}) {
		t.Errorf("config.toml names %q then %v, want automation then max and the default login", head, fallbacks)
	}
	if a.screen != msg.Dashboard || a.accts.Busy {
		t.Errorf("screen = %v, busy = %v, want the dashboard and nothing saving", a.screen, a.accts.Busy)
	}
	if want := automationDir + " is now the default claude account"; a.status != want {
		t.Errorf("status = %q, want %q", a.status, want)
	}
	// The title line's account follows the new rotation.
	read := only[accountMsg](t, cmd)
	next, _ = a.Update(read)
	if got := next.(App).next; got == nil || got.choice.Account != automationDir {
		t.Errorf("next = %+v, want the automation account", got)
	}
}

// claude's default login runs with CLAUDE_CONFIG_DIR unset, so config.toml
// names it as ~/.claude.
func TestEnterOnClaudesDefaultLoginNamesItAsTildeClaude(t *testing.T) {
	a, svc := accountsApp(t, false)

	next, cmd := a.Update(msg.UseAccount{Dir: ""})
	next.(App).Update(only[accountUsedMsg](t, cmd))

	head, fallbacks := rotationKeys(t, svc.Paths.Config)
	if head != "~/.claude" || !slices.Equal(fallbacks, []string{maxDir, automationDir}) {
		t.Errorf("config.toml names %q then %v, want the default login then max and automation", head, fallbacks)
	}
}

func TestADryRunWritesNothingAndSaysWhatItWouldWrite(t *testing.T) {
	a, svc := accountsApp(t, true)
	before, err := os.ReadFile(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	a = onAccounts(t, a)

	next, cmd := a.Update(msg.UseAccount{Dir: automationDir})
	next, cmd = next.(App).Update(only[accountUsedMsg](t, cmd))
	a = next.(App)

	after, err := os.ReadFile(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("a dry run rewrote config.toml:\n%s", after)
	}
	if want := "Would make " + automationDir + " the default claude account in config.toml"; a.status != want {
		t.Errorf("status = %q, want %q", a.status, want)
	}
	if cmd != nil {
		t.Errorf("a dry run read the account again: %#v", drain(cmd))
	}
}

// The user's case: the head is already the account they want, but it is over
// its limit, so the next review runs under another.
func TestTheStatusSaysWhenTheDefaultIsOverItsLimit(t *testing.T) {
	a, svc := accountsApp(t, false)
	until := limit(t, svc, maxDir)
	a = onAccounts(t, a)

	next, cmd := a.Update(msg.UseAccount{Dir: maxDir})
	next, _ = next.(App).Update(only[accountUsedMsg](t, cmd))
	a = next.(App)

	want := maxDir + " is already the default claude account. It is over its usage limit until " + account.When(until) + ", so new reviews run under the next account in the rotation until then"
	if a.status != want {
		t.Errorf("status = %q,\nwant %q", a.status, want)
	}
}

func TestAFailedSaveStaysOnTheAccountsScreen(t *testing.T) {
	a, svc := accountsApp(t, false)
	before, err := os.ReadFile(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	a = onAccounts(t, a)
	a.accts.Busy = true

	next, cmd := a.Update(msg.UseAccount{Dir: "/opt/claude-nobody"})
	next, _ = next.(App).Update(only[accountUsedMsg](t, cmd))
	a = next.(App)

	if a.err == nil || !strings.Contains(a.err.Error(), "not in the rotation") {
		t.Errorf("err = %v, want the refusal of an account outside the rotation", a.err)
	}
	if a.screen != msg.Accounts || a.accts.Busy {
		t.Errorf("screen = %v, busy = %v, want the accounts screen ready for another try", a.screen, a.accts.Busy)
	}
	after, _ := os.ReadFile(svc.Paths.Config)
	if !bytes.Equal(before, after) {
		t.Errorf("a refused save rewrote config.toml:\n%s", after)
	}
}

// The save's answer switches to the dashboard, so reopening the screen while
// it runs would pull the user off the screen they opened.
func TestTheAccountsScreenDoesNotOpenWhileASaveRuns(t *testing.T) {
	a, _ := accountsApp(t, false)
	a.accts.Busy = true

	next, cmd := a.Update(msg.OpenAccounts{})

	if next.(App).screen == msg.Accounts || cmd != nil {
		t.Errorf("screen = %v, cmd = %v, want the open refused", next.(App).screen, cmd)
	}
	if !strings.Contains(next.(App).status, "still saving") {
		t.Errorf("status = %q, want why it refused", next.(App).status)
	}
}

// esc lets the user leave while the save runs, and its answer then leaves the
// screen they went to.
func TestASaveThatAnswersAfterEscKeepsTheScreen(t *testing.T) {
	a, _ := accountsApp(t, false)
	a = onAccounts(t, a)
	a.screen = msg.Requests

	next, cmd := a.Update(msg.UseAccount{Dir: automationDir})
	next, _ = next.(App).Update(only[accountUsedMsg](t, cmd))

	if got := next.(App).screen; got != msg.Requests {
		t.Errorf("screen = %v, want the requests screen kept", got)
	}
}

func TestASaveAfterARefusedOneShowsItsOwnStatus(t *testing.T) {
	a, _ := accountsApp(t, false)
	a = onAccounts(t, a)
	next, cmd := a.Update(msg.UseAccount{Dir: "/opt/claude-nobody"})
	next, _ = next.(App).Update(only[accountUsedMsg](t, cmd))

	next, cmd = next.(App).Update(msg.UseAccount{Dir: automationDir})
	next, _ = next.(App).Update(only[accountUsedMsg](t, cmd))
	a = next.(App)

	if a.err != nil {
		t.Errorf("err = %v, want the refusal cleared by the save that worked", a.err)
	}
	if want := automationDir + " is now the default claude account"; a.status != want {
		t.Errorf("status = %q, want %q", a.status, want)
	}
}

// saveAccount makes dir the default from the accounts screen and returns the
// root once the save answers.
func saveAccount(t *testing.T, a App, dir string) App {
	t.Helper()
	next, cmd := a.Update(msg.UseAccount{Dir: dir})
	next, _ = next.(App).Update(only[accountUsedMsg](t, cmd))
	return next.(App)
}

func TestTheStatusNamesTheAccountTheNextReviewRunsUnder(t *testing.T) {
	a, svc := accountsApp(t, false)
	limit(t, svc, automationDir)
	a = onAccounts(t, a)

	a = saveAccount(t, a, automationDir)

	want := automationDir + " is now the default claude account. It is over its usage limit, so new reviews run under " + maxDir + " until it resets"
	if a.status != want {
		t.Errorf("status = %q,\nwant %q", a.status, want)
	}
}

// When every account is over its limit, the pick is the account that resets
// first, which can be the new default.
func TestTheStatusSaysWhenEveryAccountIsOverItsLimit(t *testing.T) {
	a, svc := accountsApp(t, false)
	limit(t, svc, maxDir)
	until := limitFor(t, svc, automationDir, 2*time.Hour)
	limit(t, svc, "")
	a = onAccounts(t, a)

	a = saveAccount(t, a, automationDir)

	want := automationDir + " is now the default claude account. It is over its usage limit until " + account.When(until) + ", and so is every other account, so new reviews still run under it"
	if a.status != want {
		t.Errorf("status = %q,\nwant %q", a.status, want)
	}
}

// freeUsage reads the dirs it holds as under their limits and fails for any
// other dir.
type freeUsage map[string]bool

func (f freeUsage) Read(_ context.Context, dir string) (usage.Reading, error) {
	if !f[dir] {
		return usage.Reading{}, errors.New("no reading")
	}
	return usage.Reading{Limits: []usage.Window{{Kind: "session", Percent: 6}}}, nil
}

func (f freeUsage) SignedIn(context.Context, string) bool { return false }

// The screen reads no usage for an account after the pick, so its row carries
// the recorded limit. The save reads the usage once the account leads, and a
// limit that has lifted does not count.
func TestTheStatusLeavesOutALimitThatHasLifted(t *testing.T) {
	a, svc := accountsApp(t, false)
	svc.Usage = freeUsage{automationDir: true}
	limit(t, svc, automationDir)
	a = onAccounts(t, a)
	if a.accts.Rows[1].Until.IsZero() {
		t.Fatalf("rows = %+v, want the recorded limit on the automation account", a.accts.Rows)
	}

	a = saveAccount(t, a, automationDir)

	if want := automationDir + " is now the default claude account"; a.status != want {
		t.Errorf("status = %q, want %q", a.status, want)
	}
}

// With no claude_config_dir, CLAUDE_CONFIG_DIR names the head until a save
// writes one.
func TestTheStatusSaysWhenConfigTomlTakesOverTheDefault(t *testing.T) {
	for _, tc := range []struct {
		dryRun bool
		want   string
	}{
		{false, automationDir + " is now the default claude account. config.toml names the default from now on, so CLAUDE_CONFIG_DIR no longer picks it"},
		{true, "Would make " + automationDir + " the default claude account in config.toml. config.toml would name the default from then on, so CLAUDE_CONFIG_DIR would no longer pick it"},
	} {
		a, svc := accountsApp(t, tc.dryRun)
		body := `github_user = "haacked"
claude_fallback_config_dirs = ["` + maxDir + `", "` + automationDir + `"]
`
		if err := os.WriteFile(svc.Paths.Config, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if loaded, err := svc.ReloadConfig(); err != nil || !loaded {
			t.Fatalf("ReloadConfig = %v, %v", loaded, err)
		}

		a = saveAccount(t, a, automationDir)

		if a.status != tc.want {
			t.Errorf("dry run %v: status = %q,\nwant %q", tc.dryRun, a.status, tc.want)
		}
	}
}

func TestTheSpinnerTurnsWhileTheAccountsScreenWorks(t *testing.T) {
	tests := []struct {
		name  string
		setup func(App) App
		want  bool
	}{
		{"reading the rotation", func(a App) App {
			a.screen = msg.Accounts
			a.accts.Loading = true
			return a
		}, true},
		{"saving", func(a App) App {
			a.screen = msg.Accounts
			a.accts.Busy = true
			return a
		}, true},
		{"reading the rotation behind the dashboard", func(a App) App {
			a.accts.Loading = true
			return a
		}, false},
		{"idle", func(a App) App {
			a.screen = msg.Accounts
			return a
		}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, cmd := nudge(tc.setup(app()))

			if a.spinning != tc.want {
				t.Errorf("spinning = %v, want %v", a.spinning, tc.want)
			}
			if armed := cmd != nil; armed != tc.want {
				t.Errorf("armed a tick = %v, want %v", armed, tc.want)
			}
		})
	}
}

func TestTheAccountsScreensReadCarriesTheSpinnersFrame(t *testing.T) {
	next, _ := app().Update(msg.OpenAccounts{})
	a, _ := spun(next.(App))

	want := busyLine(a, "Reading the claude accounts")
	if content := ansi.Strip(a.View().Content); !strings.Contains(content, want) {
		t.Errorf("the view does not read %q:\n%s", want, content)
	}
}
