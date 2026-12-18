package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haacked/docket/internal/core/account"
	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/session"
)

// isolate points HOME at a new directory and unsets CLAUDE_CONFIG_DIR, so no
// test reads the real ~/.claude. account.Name then writes the new home as ~.
func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	return home
}

// lineWith is the first line of out that contains part, or "" when none does.
func lineWith(out, part string) string {
	for line := range strings.Lines(out) {
		if strings.Contains(line, part) {
			return strings.TrimRight(line, "\n")
		}
	}
	return ""
}

// threeAccounts is a rotation of ~/.claude-work, /opt/max, and claude's
// default account, with no limit in force.
func threeAccounts(home string) session.Rotation {
	work := filepath.Join(home, ".claude-work")
	return session.Rotation{
		Source: config.HeadFile,
		Accounts: []session.AccountStatus{
			{Dir: work, Label: "me@work.example Team"},
			{Dir: "/opt/max", Label: "me@home.example Max"},
			{Dir: "", Label: "me@home.example Max"},
		},
		Next: account.Choice{Account: work},
	}
}

func TestFormatRotationNamesTheDefaultAndWhereItComesFrom(t *testing.T) {
	home := isolate(t)

	out := formatRotation(threeAccounts(home))

	line := lineWith(out, "default:")
	for _, want := range []string{"~/.claude-work", "me@work.example Team", "config.toml"} {
		if !strings.Contains(line, want) {
			t.Errorf("default line = %q, want %q in it\n%s", line, want, out)
		}
	}
}

func TestFormatRotationNamesTheNextReviewsAccount(t *testing.T) {
	home := isolate(t)

	out := formatRotation(threeAccounts(home))

	if line := lineWith(out, "next review"); !strings.Contains(line, "~/.claude-work") {
		t.Errorf("next review line = %q, want ~/.claude-work\n%s", line, out)
	}
}

func TestFormatRotationListsTheAccountsInOrder(t *testing.T) {
	home := isolate(t)

	out := formatRotation(threeAccounts(home))

	last := -1
	for _, want := range []string{"1. ~/.claude-work", "2. /opt/max", "3. default"} {
		at := strings.Index(out, want)
		if at < 0 || at < last {
			t.Errorf("output lacks %q after the account before it:\n%s", want, out)
		}
		last = at
	}
	if strings.Contains(out, "limit") {
		t.Errorf("output mentions a limit with none in force:\n%s", out)
	}
}

func TestFormatRotationShowsALimitedHeadAndTheAccountThePickTakes(t *testing.T) {
	home := isolate(t)
	rot := threeAccounts(home)
	until := time.Now().Add(48 * time.Hour)
	rot.Accounts[0].Until = until
	rot.Next = account.Choice{Account: "/opt/max"}

	out := formatRotation(rot)

	if line := lineWith(out, "1. ~/.claude-work"); !strings.Contains(line, account.When(until)) {
		t.Errorf("head line = %q, want its reset %s\n%s", line, account.When(until), out)
	}
	if line := lineWith(out, "next review"); !strings.Contains(line, "/opt/max") || strings.Contains(line, account.When(until)) {
		t.Errorf("next review line = %q, want /opt/max with no reset\n%s", line, out)
	}
	if line := lineWith(out, "2. /opt/max"); strings.Contains(line, "limit") {
		t.Errorf("line = %q, want no limit on a free account", line)
	}
}

func TestFormatRotationSaysWhenEveryAccountIsLimited(t *testing.T) {
	home := isolate(t)
	rot := threeAccounts(home)
	first := time.Now().Add(5 * time.Hour)
	for i := range rot.Accounts {
		rot.Accounts[i].Until = first.Add(time.Duration(i) * time.Hour)
	}
	rot.Next = account.Choice{Account: rot.Accounts[0].Dir, Until: first, Recheck: first}

	out := formatRotation(rot)

	if line := lineWith(out, "next review"); !strings.Contains(line, account.When(first)) {
		t.Errorf("next review line = %q, want the time the pick resets, %s\n%s", line, account.When(first), out)
	}
}

func TestFormatRotationShowsAnAccountWithNoLabelByItsDir(t *testing.T) {
	home := isolate(t)
	rot := threeAccounts(home)
	rot.Accounts[1].Label = ""

	out := formatRotation(rot)

	line := lineWith(out, "2. /opt/max")
	if line == "" {
		t.Fatalf("output lacks the account with no label:\n%s", out)
	}
	if strings.Contains(line, "()") || strings.TrimRight(line, " ") != line {
		t.Errorf("line = %q, want the dir alone", line)
	}
}

func TestFormatRotationNamesAHeadFromTheEnvironment(t *testing.T) {
	home := isolate(t)
	rot := threeAccounts(home)
	rot.Source = config.HeadEnvironment

	out := formatRotation(rot)

	if line := lineWith(out, "default:"); !strings.Contains(line, "from CLAUDE_CONFIG_DIR") {
		t.Errorf("default line = %q, want it to credit CLAUDE_CONFIG_DIR\n%s", line, out)
	}
}

func TestFormatRotationDoesNotCreditConfigTomlForClaudesDefault(t *testing.T) {
	home := isolate(t)
	rot := threeAccounts(home)
	rot.Source = config.HeadClaudeDefault
	rot.Accounts = rot.Accounts[2:]
	rot.Next = account.Choice{Account: ""}

	out := formatRotation(rot)

	if line := lineWith(out, "default:"); strings.Contains(line, "from ") || !strings.Contains(line, "default (claude's own login") || !strings.Contains(line, "because neither") {
		t.Errorf("default line = %q, want it to say claude's own login heads the rotation\n%s", line, out)
	}
}

func maxUse() session.AccountUse {
	return session.AccountUse{
		Target:    config.Spelled{Raw: "/opt/max", Dir: "/opt/max"},
		Head:      "/opt/max",
		Fallbacks: []string{"~/.claude-work", "~/.claude"},
	}
}

func TestFormatUseNamesTheNewDefault(t *testing.T) {
	isolate(t)

	out := formatUse(maxUse(), "/srv/docket/config.toml", false)

	if !strings.Contains(out, "/opt/max") || strings.Contains(out, "would") {
		t.Errorf("output = %q, want /opt/max named as the default now", out)
	}
}

func TestFormatUseSaysAnUnchangedDefaultIsAlreadyTheDefault(t *testing.T) {
	isolate(t)
	use := maxUse()
	use.Unchanged = true

	out := formatUse(use, "/srv/docket/config.toml", false)

	if !strings.Contains(out, "already") {
		t.Errorf("output = %q, want it to say /opt/max already is the default", out)
	}
}

// After a pin, CLAUDE_CONFIG_DIR no longer picks the default. The user's shell
// may still export it, so the output says so.
func TestFormatUseSaysAPinnedHeadNoLongerFollowsCLAUDE_CONFIG_DIR(t *testing.T) {
	isolate(t)
	use := maxUse()
	use.Pinned = true

	out := formatUse(use, "/srv/docket/config.toml", false)

	if !strings.Contains(out, "CLAUDE_CONFIG_DIR") {
		t.Errorf("output = %q, want it to name CLAUDE_CONFIG_DIR", out)
	}
}

func TestFormatUseSaysAnAccountWasAddedToTheRotation(t *testing.T) {
	isolate(t)
	use := maxUse()
	use.Added = true

	out := formatUse(use, "/srv/docket/config.toml", false)

	if out == formatUse(maxUse(), "/srv/docket/config.toml", false) || !strings.Contains(out, "rotation") {
		t.Errorf("output = %q, want it to say the account joined the rotation", out)
	}
}

func TestFormatUseInADryRunShowsTheKeysItWouldWrite(t *testing.T) {
	isolate(t)

	out := formatUse(maxUse(), "/srv/docket/config.toml", true)

	for _, want := range []string{"would", "/srv/docket/config.toml", "claude_config_dir", "\"/opt/max\"", "claude_fallback_config_dirs", "\"~/.claude-work\"", "\"~/.claude\""} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %s:\n%s", want, out)
		}
	}
}

// accountCommand returns the service that docket account builds for a home
// whose config.toml names a and then b. The service reads no usage.
func accountCommand(t *testing.T) (svc *session.Service, a, b string) {
	t.Helper()
	isolate(t)
	paths, err := config.NewPaths(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := paths.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	a, b = t.TempDir(), t.TempDir()
	body := "claude_config_dir = \"" + a + "\"\nclaude_fallback_config_dirs = [\"" + b + "\"]\n"
	if err := os.WriteFile(paths.Config, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(paths.Config, past, past); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	return &session.Service{Cfg: cfg, Paths: paths}, a, b
}

func TestAccountUseInADryRunWritesNothing(t *testing.T) {
	svc, _, b := accountCommand(t)
	before, err := os.ReadFile(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer

	if err := runAccount(context.Background(), &out, flags{account: true, accountUse: b, dryRun: true}, svc); err != nil {
		t.Fatalf("runAccount: %v", err)
	}

	after, err := os.ReadFile(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) || !afterInfo.ModTime().Equal(info.ModTime()) {
		t.Errorf("config.toml changed in a dry run:\n%s", after)
	}
	if !strings.Contains(out.String(), "would") {
		t.Errorf("output = %q, want it to say what it would write", out.String())
	}
}

func TestAccountUseWritesAndReportsTheNewRotation(t *testing.T) {
	svc, a, b := accountCommand(t)
	var out bytes.Buffer

	if err := runAccount(context.Background(), &out, flags{account: true, accountUse: b}, svc); err != nil {
		t.Fatalf("runAccount: %v", err)
	}

	cfg, err := config.Load(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := cfg.ClaudeAccounts(), []string{b, a}; !slices.Equal(got, want) {
		t.Errorf("config.toml names %q, want %q", got, want)
	}
	if line := lineWith(out.String(), "next review"); !strings.Contains(line, b) {
		t.Errorf("next review line = %q, want %s\n%s", line, b, out.String())
	}
}

func TestAccountShowsTheRotationAndWritesNothing(t *testing.T) {
	svc, a, b := accountCommand(t)
	before, err := os.ReadFile(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer

	if err := runAccount(context.Background(), &out, flags{account: true}, svc); err != nil {
		t.Fatalf("runAccount: %v", err)
	}

	if !strings.Contains(out.String(), "1. "+a) || !strings.Contains(out.String(), "2. "+b) {
		t.Errorf("output lacks the rotation in order:\n%s", out.String())
	}
	if after, err := os.ReadFile(svc.Paths.Config); err != nil || string(after) != string(before) {
		t.Errorf("config.toml = %q, %v, want it untouched", after, err)
	}
}

func TestFormatUseInADryRunSaysWhatWouldChange(t *testing.T) {
	use := maxUse()
	use.Added, use.Pinned = true, true

	out := formatUse(use, "/home/me/.docket/config.toml", true)

	for _, done := range []string{"now heads", "from now on", "is now"} {
		if strings.Contains(out, done) {
			t.Errorf("dry run says %q, as if it wrote config.toml\n%s", done, out)
		}
	}
	for _, would := range []string{"would join it at the front", "CLAUDE_CONFIG_DIR would no longer pick it"} {
		if !strings.Contains(out, would) {
			t.Errorf("dry run does not say %q\n%s", would, out)
		}
	}
}
