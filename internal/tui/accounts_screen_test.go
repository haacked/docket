package tui

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/BurntSushi/toml"

	"github.com/haacked/docket/internal/core/account"
	"github.com/haacked/docket/internal/core/session"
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
	until := time.Now().Add(5 * time.Hour).Truncate(time.Second)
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
		{Dir: ""},
	}
	if a.accts.Loading || !slices.EqualFunc(a.accts.Rows, want, func(x, y accounts.Row) bool {
		return x.Dir == y.Dir && x.Until.Equal(y.Until) && x.Next == y.Next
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
	if a.screen != msg.Dashboard {
		t.Errorf("screen = %v, want the dashboard", a.screen)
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
