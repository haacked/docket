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

// limit records a usage limit on dir that resets at until.
func limit(t *testing.T, svc *session.Service, dir string, until time.Time) {
	t.Helper()
	if err := account.Append(svc.Paths.Limits, account.Limit{Account: dir, At: time.Now(), Until: until}); err != nil {
		t.Fatal(err)
	}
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
	until := time.Now().Add(5 * time.Hour).Truncate(time.Second)
	limit(t, svc, maxDir, until)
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
	if got := a.next; got == nil || got.choice.Account != automationDir {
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
	a = saveAccount(t, saveAccount(t, a, "/opt/claude-nobody"), automationDir)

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

// The status names the account new reviews run under only from a pick read
// after the choice. A dry run reads no pick, so it states only the limit.
func TestTheStatusSaysWhereNewReviewsRunAfterAChoice(t *testing.T) {
	const later, sooner = 5 * time.Hour, 2 * time.Hour
	// Every row reads one instant, so the expected reset and the recorded one
	// cannot fall on either side of a minute.
	now := time.Now().Truncate(time.Second)
	at := func(d time.Duration) string { return account.When(now.Add(d)) }
	tests := []struct {
		name   string
		dryRun bool
		// limits maps each limited dir to when its limit resets.
		limits map[string]time.Duration
		free   []string
		// breakLog makes limits.jsonl unreadable after the screen reads it, so
		// the read after the save fails.
		breakLog bool
		target   string
		want     string
	}{
		{name: "a save of an account under its limits", target: automationDir,
			want: automationDir + " is now the default claude account"},
		{name: "a save of a limited account while another is free", target: automationDir,
			limits: map[string]time.Duration{automationDir: later},
			want:   automationDir + " is now the default claude account. It is over its usage limit, so new reviews run under " + maxDir + " until it resets"},
		{name: "a save of the limited account that resets first while every account is limited", target: automationDir,
			limits: map[string]time.Duration{maxDir: later, automationDir: sooner, "": later},
			want:   automationDir + " is now the default claude account. It is over its usage limit until " + at(sooner) + ", and so is every other account, so new reviews still run under it"},
		{name: "a save of an account whose recorded limit has lifted", target: automationDir,
			limits: map[string]time.Duration{automationDir: later}, free: []string{automationDir},
			want: automationDir + " is now the default claude account"},
		{name: "a save whose read of the pick fails", target: automationDir,
			limits: map[string]time.Duration{automationDir: later}, breakLog: true,
			want: automationDir + " is now the default claude account. It is over its usage limit until " + at(later)},
		{name: "the default again while it is under its limits", target: maxDir,
			want: maxDir + " is already the default claude account"},
		{name: "the default again while it is limited and another is free", target: maxDir,
			limits: map[string]time.Duration{maxDir: later},
			want:   maxDir + " is already the default claude account. It is over its usage limit, so new reviews run under " + automationDir + " until it resets"},
		{name: "the default again while it resets first and every account is limited", target: maxDir,
			limits: map[string]time.Duration{maxDir: sooner, automationDir: later, "": later},
			want:   maxDir + " is already the default claude account. It is over its usage limit until " + at(sooner) + ", and so is every other account, so new reviews still run under it"},
		{name: "the default again whose read of the pick fails", target: maxDir,
			limits: map[string]time.Duration{maxDir: later}, breakLog: true,
			want: maxDir + " is already the default claude account. It is over its usage limit until " + at(later)},
		{name: "a dry run for the default while it is limited", dryRun: true, target: maxDir,
			limits: map[string]time.Duration{maxDir: later},
			want:   maxDir + " is already the default claude account. It is over its usage limit until " + at(later)},
		{name: "a dry run for a limited account while another is free", dryRun: true, target: automationDir,
			limits: map[string]time.Duration{automationDir: later},
			want:   "Would make " + automationDir + " the default claude account in config.toml. It is over its usage limit until " + at(later)},
		{name: "a dry run for the limited account that resets first while every account is limited", dryRun: true, target: automationDir,
			limits: map[string]time.Duration{maxDir: later, automationDir: sooner, "": later},
			want:   "Would make " + automationDir + " the default claude account in config.toml. It is over its usage limit until " + at(sooner)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, svc := accountsApp(t, tc.dryRun)
			free := freeUsage{}
			for _, dir := range tc.free {
				free[dir] = true
			}
			svc.Usage = free
			for dir, d := range tc.limits {
				limit(t, svc, dir, now.Add(d))
			}
			a = onAccounts(t, a)
			if tc.breakLog {
				if err := os.Chmod(svc.Paths.Limits, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(svc.Paths.Limits, 0o600) })
			}

			a = saveAccount(t, a, tc.target)

			if a.status != tc.want {
				t.Errorf("status = %q,\nwant %q", a.status, tc.want)
			}
		})
	}
}

// settle runs cmd and hands each message it sends back to the root, until no
// command is left.
func settle(a App, cmd tea.Cmd) App {
	for _, m := range drain(cmd) {
		next, more := a.Update(m)
		a = settle(next.(App), more)
	}
	return a
}

// After a save, no way back to the accounts screen shows the rows read before
// the save, whenever help closes.
func TestNoPathAfterASaveShowsTheRowsItReplaced(t *testing.T) {
	const (
		stayOpen = iota
		closeInFlight
		// closeTwice presses esc twice before either Goto lands, and the
		// answer lands between the two.
		closeTwice
		closeAfter
	)
	esc := tea.KeyPressMsg{Code: tea.KeyEscape}
	tests := []struct {
		name string
		// screen is the screen help opens over, or the screen on display when
		// help does not open.
		screen msg.Screen
		help   bool
		close  int
		dir    string
		// wantHead is the account the accounts screen's rows lead with.
		wantHead string
	}{
		{name: "the accounts screen", screen: msg.Accounts, dir: automationDir},
		{name: "help over the accounts screen that stays open", screen: msg.Accounts, help: true, close: stayOpen, dir: automationDir, wantHead: automationDir},
		{name: "help over the accounts screen closed while the answer is in flight", screen: msg.Accounts, help: true, close: closeInFlight, dir: automationDir, wantHead: automationDir},
		{name: "help over the accounts screen closed twice around the answer", screen: msg.Accounts, help: true, close: closeTwice, dir: automationDir, wantHead: automationDir},
		{name: "help over the accounts screen closed after the answer", screen: msg.Accounts, help: true, close: closeAfter, dir: automationDir, wantHead: automationDir},
		{name: "help over the requests screen", screen: msg.Requests, help: true, close: stayOpen, dir: automationDir},
		{name: "the requests screen", screen: msg.Requests, dir: automationDir},
		{name: "a refused save under help closed while the answer is in flight", screen: msg.Accounts, help: true, close: closeInFlight, dir: "/opt/claude-nobody", wantHead: maxDir},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := accountsApp(t, false)
			a = onAccounts(t, a)
			a.screen = tc.screen
			if tc.help {
				a = settle(a, func() tea.Msg { return msg.OpenHelp{} })
			}

			next, save := a.Update(msg.UseAccount{Dir: tc.dir})
			a = next.(App)
			var closing tea.Cmd
			switch tc.close {
			case closeInFlight:
				next, closing = a.Update(esc)
				a = next.(App)
				a = settle(a, save)
			case closeTwice:
				next, first := a.Update(esc)
				next, closing = next.(App).Update(esc)
				a = settle(next.(App), first)
				a = settle(a, save)
			default:
				a = settle(a, save)
			}
			a = settle(a, closing)
			if tc.close == closeAfter {
				next, closing = a.Update(esc)
				a = settle(next.(App), closing)
			}

			if tc.screen == msg.Accounts && !tc.help && a.screen != msg.Dashboard {
				t.Errorf("screen = %v, want the dashboard", a.screen)
			}
			if a.screen == msg.Accounts || a.screen == msg.Help && a.help.Return == msg.Accounts {
				if len(a.accts.Rows) == 0 || a.accts.Rows[0].Dir != tc.wantHead {
					t.Errorf("the accounts screen shows rows %+v, want them led by %s", a.accts.Rows, tc.wantHead)
				}
			}
		})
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

func TestTheAccountsScreensReadCarriesTheSpinnersFrame(t *testing.T) {
	next, _ := app().Update(msg.OpenAccounts{})
	a, _ := spun(next.(App))

	want := busyLine(a, "Reading the claude accounts")
	if content := ansi.Strip(a.View().Content); !strings.Contains(content, want) {
		t.Errorf("the view does not read %q:\n%s", want, content)
	}
}
