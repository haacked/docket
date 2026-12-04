package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/haacked/docket/internal/core/account"
	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/usage"
)

// thirdSeat is a login of its own, apart from teamSeat and ownOrg.
var thirdSeat = account.Login{AccountUUID: "9a1f2c3d-0000-4000-8000-000000000003", OrganizationUUID: "7c6b5a49-0000-4000-8000-000000000003"}

// accountHome points HOME at a new directory and sets CLAUDE_CONFIG_DIR to env,
// so no test reads the real ~/.claude or the variable this process inherited.
// An empty env stands for the variable unset.
func accountHome(t *testing.T, env string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", env)
	return home
}

// rotationTOML is a config.toml that names head and then fallbacks, beside a
// github_user and a team. An empty head leaves claude_config_dir out.
func rotationTOML(head string, fallbacks ...string) string {
	body := "github_user = \"haacked\"\nteams = [\"PostHog/team-feature-flags\"]\n"
	if head != "" {
		body += "claude_config_dir = " + strconv.Quote(head) + "\n"
	}
	if len(fallbacks) > 0 {
		quoted := make([]string, 0, len(fallbacks))
		for _, dir := range fallbacks {
			quoted = append(quoted, strconv.Quote(dir))
		}
		body += "claude_fallback_config_dirs = [" + strings.Join(quoted, ", ") + "]\n"
	}
	return body
}

// accountService is a service under HOME home that has read body as its
// config.toml. claude's default account lives under home.
func accountService(t *testing.T, home, body string) *Service {
	t.Helper()
	svc, paths := newService(t, &fakeGH{login: "haacked", info: prInfo()}, newFakeGit())
	svc.Cfg.ClaudeDefaultDir = filepath.Join(home, ".claude")
	svc.Usage = &fakeUsage{}
	writeConfig(t, paths.Config, body)
	mustReload(t, svc)
	return svc
}

// signIn writes a login and a profile where claude keeps them for dir.
func signIn(t *testing.T, svc *Service, dir string, login account.Login, email, kind string) {
	t.Helper()
	path := svc.Config().ClaudeLoginFile(dir)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf("{\"oauthAccount\":{\"accountUuid\":%q,\"organizationUuid\":%q,\"emailAddress\":%q,\"organizationType\":%q}}", login.AccountUUID, login.OrganizationUUID, email, kind)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// keysIn reads the two rotation keys from config.toml as the file spells them.
func keysIn(t *testing.T, path string) (head string, fallbacks []string) {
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

// configFile holds config.toml's bytes and mtime. Both stay the same when
// nothing writes the file.
type configFile struct {
	data    string
	modTime time.Time
}

func configFileOf(t *testing.T, path string) configFile {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return configFile{data: string(data), modTime: info.ModTime()}
}

// loadedAccounts is the rotation a docket that starts now reads from path.
func loadedAccounts(t *testing.T, path string) []string {
	t.Helper()
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg.ClaudeAccounts()
}

// threeAccounts is a service whose config.toml names a, b, and c in that
// order, each signed in to a login of its own.
func threeAccounts(t *testing.T) (svc *Service, a, b, c string) {
	t.Helper()
	home := accountHome(t, "")
	a, b, c = t.TempDir(), t.TempDir(), t.TempDir()
	svc = accountService(t, home, rotationTOML(a, b, c))
	signIn(t, svc, a, teamSeat, "me@work.example", "claude_team")
	signIn(t, svc, b, ownOrg, "me@home.example", "claude_max")
	signIn(t, svc, c, thirdSeat, "me@third.example", "claude_pro")
	return svc, a, b, c
}

func useAccount(t *testing.T, svc *Service, name string) AccountUse {
	t.Helper()
	use, err := svc.UseAccount(context.Background(), name)
	if err != nil {
		t.Fatalf("UseAccount(%q): %v", name, err)
	}
	return use
}

func TestUseAccountMovesTheAccountToTheHeadAndKeepsTheOthersInOrder(t *testing.T) {
	for _, tc := range []struct {
		name string
		pick func(a, b, c string) string
		want func(a, b, c string) []string
	}{
		{name: "the last fallback", pick: func(_, _, c string) string { return c }, want: func(a, b, c string) []string { return []string{c, a, b} }},
		{name: "a fallback in the middle", pick: func(_, b, _ string) string { return b }, want: func(a, b, c string) []string { return []string{b, a, c} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, a, b, c := threeAccounts(t)

			useAccount(t, svc, tc.pick(a, b, c))

			if got, want := loadedAccounts(t, svc.Paths.Config), tc.want(a, b, c); !slices.Equal(got, want) {
				t.Errorf("config.toml names %q, want %q", got, want)
			}
		})
	}
}

// UseAccount updates the service it runs in before it returns. A pick that
// follows needs no reload.
func TestUseAccountAppliesTheNewOrderToItsOwnService(t *testing.T) {
	svc, a, b, c := threeAccounts(t)

	useAccount(t, svc, c)

	if got, want := svc.Config().ClaudeAccounts(), []string{c, a, b}; !slices.Equal(got, want) {
		t.Errorf("accounts = %q, want %q", got, want)
	}
	if got := nextAccount(t, svc); got.Account != c || got.Limited() {
		t.Errorf("pick = %+v, want %s, the new default", got, c)
	}
}

// claude hashes the exact CLAUDE_CONFIG_DIR string into the keychain entry it
// looks up, so the rewrite copies every spelling the file had.
func TestUseAccountWritesTheSpellingsTheFileHad(t *testing.T) {
	home := accountHome(t, "")
	max := t.TempDir()
	svc := accountService(t, home, rotationTOML("~/.claude-work", max, "~/.claude"))

	use := useAccount(t, svc, max)

	head, fallbacks := keysIn(t, svc.Paths.Config)
	if want := []string{"~/.claude-work", "~/.claude"}; head != max || !slices.Equal(fallbacks, want) {
		t.Errorf("keys = %q, %q, want %q, %q", head, fallbacks, max, want)
	}
	if use.Head != head || !slices.Equal(use.Fallbacks, fallbacks) {
		t.Errorf("reported keys = %q, %q, want the ones written: %q, %q", use.Head, use.Fallbacks, head, fallbacks)
	}
	if use.Pinned {
		t.Errorf("use = %+v, want it not pinned when config.toml already names the head", use)
	}
}

func TestUseAccountKeepsTheOtherKeys(t *testing.T) {
	svc, _, _, c := threeAccounts(t)

	useAccount(t, svc, c)

	cfg, err := config.Load(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.GitHubUser != "haacked" || !slices.Equal(cfg.Teams, []string{"PostHog/team-feature-flags"}) {
		t.Errorf("github_user, teams = %q, %q, want both kept", cfg.GitHubUser, cfg.Teams)
	}
}

func TestUseAccountFindsAnAccountByItsEmail(t *testing.T) {
	svc, _, b, _ := threeAccounts(t)

	useAccount(t, svc, "ME@Home.Example")

	if got := loadedAccounts(t, svc.Paths.Config); len(got) == 0 || got[0] != b {
		t.Errorf("config.toml names %q, want %s first", got, b)
	}
}

// UseAccount only reorders the rotation. The pick still passes over a default
// whose limit is in force. UseAccount writes no clear.
func TestUseAccountOfALimitedAccountMakesItTheDefaultAndThePickPassesOverIt(t *testing.T) {
	svc, a, b, _ := threeAccounts(t)
	appendLimit(t, svc, account.Limit{Account: b, Login: ownOrg, At: svc.now().Add(-time.Hour), Until: svc.now().Add(48 * time.Hour)})
	before := logBytes(t, svc)

	useAccount(t, svc, b)

	if got := loadedAccounts(t, svc.Paths.Config); len(got) == 0 || got[0] != b {
		t.Errorf("config.toml names %q, want %s first", got, b)
	}
	if got := nextAccount(t, svc); got.Account != a || got.Limited() {
		t.Errorf("pick = %+v, want %s while %s is over its limit", got, a, b)
	}
	if after := logBytes(t, svc); string(after) != string(before) {
		t.Errorf("limits log changed:\nbefore %s\nafter  %s", before, after)
	}
}

func TestUseAccountOfALimitedAccountWhoseUsageRecoveredMakesThePickReturnToIt(t *testing.T) {
	svc, _, b, _ := threeAccounts(t)
	appendLimit(t, svc, account.Limit{Account: b, Login: ownOrg, At: svc.now().Add(-time.Hour), Until: svc.now().Add(48 * time.Hour)})
	svc.Usage = &fakeUsage{readings: map[string]usage.Reading{b: underLimits}}

	useAccount(t, svc, b)

	if got := nextAccount(t, svc); got.Account != b || got.Limited() {
		t.Errorf("pick = %+v, want %s, whose live usage is under every limit", got, b)
	}
}

func TestExplainUseAccountWritesNothing(t *testing.T) {
	svc, a, b, c := threeAccounts(t)
	before := configFileOf(t, svc.Paths.Config)

	if _, err := svc.ExplainUseAccount(context.Background(), c); err != nil {
		t.Fatalf("ExplainUseAccount: %v", err)
	}

	if after := configFileOf(t, svc.Paths.Config); after != before {
		t.Errorf("config.toml changed in a dry run: %+v, want %+v", after, before)
	}
	if got, want := svc.Config().ClaudeAccounts(), []string{a, b, c}; !slices.Equal(got, want) {
		t.Errorf("accounts = %q, want %q kept in a dry run", got, want)
	}
}

func TestExplainUseAccountReportsWhatUseAccountDoes(t *testing.T) {
	svc, _, _, c := threeAccounts(t)

	explained, err := svc.ExplainUseAccount(context.Background(), c)
	if err != nil {
		t.Fatalf("ExplainUseAccount: %v", err)
	}
	used := useAccount(t, svc, c)

	if !reflect.DeepEqual(explained, used) {
		t.Errorf("ExplainUseAccount = %+v, UseAccount = %+v, want the same", explained, used)
	}
}

// A rewrite that changes no account would drop the file's comments. It would
// also make every docket that watches the file reload it.
func TestUseAccountOfTheCurrentDefaultWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name, head, typed string
	}{
		{name: "the file's spelling", head: "~/.claude-work", typed: "~/.claude-work"},
		{name: "the full path of a tilde head", head: "~/.claude-work", typed: "{home}/.claude-work"},
		{name: "a trailing slash on a tilde head", head: "~/.claude-work", typed: "~/.claude-work/"},
		{name: "default for claude's own dir", head: "~/.claude", typed: "default"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := accountHome(t, "")
			svc := accountService(t, home, rotationTOML(tc.head, t.TempDir()))
			before := configFileOf(t, svc.Paths.Config)

			use := useAccount(t, svc, strings.ReplaceAll(tc.typed, "{home}", home))

			if !use.Unchanged {
				t.Errorf("use = %+v, want it reported unchanged", use)
			}
			if after := configFileOf(t, svc.Paths.Config); after != before {
				t.Errorf("config.toml changed: %+v, want %+v", after, before)
			}
		})
	}
}

// With no claude_config_dir in the file, CLAUDE_CONFIG_DIR picks the head.
// Writing the head keeps it when docket next starts under another
// CLAUDE_CONFIG_DIR.
func TestUseAccountPinsAHeadTheFileDidNotName(t *testing.T) {
	inherited, b := t.TempDir(), t.TempDir()
	home := accountHome(t, inherited)
	svc := accountService(t, home, rotationTOML("", b))

	use := useAccount(t, svc, inherited)

	if !use.Pinned || use.Unchanged {
		t.Errorf("use = %+v, want it pinned and written", use)
	}
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	if got, want := loadedAccounts(t, svc.Paths.Config), []string{inherited, b}; !slices.Equal(got, want) {
		t.Errorf("under another CLAUDE_CONFIG_DIR, config.toml names %q, want %q", got, want)
	}
}

// With neither the file nor CLAUDE_CONFIG_DIR naming a head, claude's default
// account is the head, and use of it still writes ~/.claude to pin it.
func TestUseAccountPinsClaudesDefaultWhenNothingNamesAHead(t *testing.T) {
	home := accountHome(t, "")
	b := t.TempDir()
	svc := accountService(t, home, rotationTOML("", b))
	signIn(t, svc, "", teamSeat, "me@work.example", "claude_team")

	use := useAccount(t, svc, "default")

	if !use.Pinned || use.Unchanged {
		t.Errorf("use = %+v, want it pinned and written", use)
	}
	if head, _ := keysIn(t, svc.Paths.Config); head != config.DefaultClaudeConfigDir {
		t.Errorf("claude_config_dir = %q, want %q", head, config.DefaultClaudeConfigDir)
	}
}

// The account CLAUDE_CONFIG_DIR named stays in the rotation after another
// account takes the head.
func TestUseAccountKeepsTheInheritedHeadAmongTheFallbacks(t *testing.T) {
	inherited, b := t.TempDir(), t.TempDir()
	home := accountHome(t, inherited)
	svc := accountService(t, home, rotationTOML("", b))

	useAccount(t, svc, b)

	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	if got, want := loadedAccounts(t, svc.Paths.Config), []string{b, inherited}; !slices.Equal(got, want) {
		t.Errorf("under another CLAUDE_CONFIG_DIR, config.toml names %q, want %q", got, want)
	}
}

// claude reads a set CLAUDE_CONFIG_DIR as a login of its own, even when it
// spells ~/.claude. config.toml reads any spelling of ~/.claude as the default
// account with the variable unset. Writing it would change which login that
// account is.
func TestUseAccountRefusesAnInheritedSpellingOfClaudesDir(t *testing.T) {
	for _, env := range []string{"~/.claude", "{home}/.claude", "{home}/.claude/"} {
		for name, call := range map[string]func(*Service, context.Context, string) (AccountUse, error){
			"UseAccount":        (*Service).UseAccount,
			"ExplainUseAccount": (*Service).ExplainUseAccount,
		} {
			t.Run(env+" "+name, func(t *testing.T) {
				home := accountHome(t, "")
				t.Setenv("CLAUDE_CONFIG_DIR", strings.ReplaceAll(env, "{home}", home))
				b := t.TempDir()
				svc := accountService(t, home, rotationTOML("", b))
				signIn(t, svc, b, ownOrg, "me@home.example", "claude_max")
				before := configFileOf(t, svc.Paths.Config)

				_, err := call(svc, context.Background(), b)

				if err == nil || !strings.Contains(err.Error(), "CLAUDE_CONFIG_DIR") {
					t.Errorf("error = %v, want a refusal that tells the user to unset CLAUDE_CONFIG_DIR or set claude_config_dir", err)
				}
				if after := configFileOf(t, svc.Paths.Config); after != before {
					t.Errorf("config.toml changed: %+v, want %+v", after, before)
				}
			})
		}
	}
}

// An empty claude_config_dir would let the CLAUDE_CONFIG_DIR of the shell that
// starts docket pick the head.
func TestUseDefaultWritesClaudesDirAsTheHead(t *testing.T) {
	other := t.TempDir()
	home := accountHome(t, other)
	a := t.TempDir()
	svc := accountService(t, home, rotationTOML(a, "~/.claude"))

	useAccount(t, svc, "default")

	if head, _ := keysIn(t, svc.Paths.Config); head != config.DefaultClaudeConfigDir {
		t.Errorf("claude_config_dir = %q, want %q", head, config.DefaultClaudeConfigDir)
	}
	cfg, err := config.Load(svc.Paths.Config)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClaudeConfigDir != "" || svc.Config().ClaudeConfigDir != "" {
		t.Errorf("head = %q in the file and %q in the service under CLAUDE_CONFIG_DIR=%s, want the default account in both", cfg.ClaudeConfigDir, svc.Config().ClaudeConfigDir, other)
	}
}

// claude writes a .claude.json on its first run, before any login. A review
// under a dir that never signed in fails. UseAccount therefore adds a new dir
// only when the dir holds a login.
func TestUseAccountAddsADirOutsideTheRotationOnlyWhenItIsSignedIn(t *testing.T) {
	for _, tc := range []struct {
		name     string
		login    string
		accepted bool
	}{
		{name: "no .claude.json"},
		{name: "an empty .claude.json", login: "{}"},
		{name: "no oauthAccount ids", login: "{\"oauthAccount\":{}}"},
		{name: "only an account id", login: "{\"oauthAccount\":{\"accountUuid\":\"4f6f73cc-a2c3-4aef-adfd-615b0d6ede86\"}}"},
		{name: "an email and no ids", login: "{\"oauthAccount\":{\"emailAddress\":\"me@new.example\"}}"},
		{name: "a file that does not parse", login: "{"},
		{name: "a signed-in dir", login: "{\"oauthAccount\":{\"accountUuid\":\"4f6f73cc-a2c3-4aef-adfd-615b0d6ede86\",\"organizationUuid\":\"b94d544b-7e01-43e9-9fa2-0f99539bc5d1\"}}", accepted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := accountHome(t, "")
			a, fresh := t.TempDir(), t.TempDir()
			svc := accountService(t, home, rotationTOML(a))
			if tc.login != "" {
				if err := os.WriteFile(filepath.Join(fresh, ".claude.json"), []byte(tc.login), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			before := configFileOf(t, svc.Paths.Config)

			use, err := svc.UseAccount(context.Background(), fresh)

			if !tc.accepted {
				if err == nil {
					t.Error("UseAccount added a dir that is not signed in")
				}
				if after := configFileOf(t, svc.Paths.Config); after != before {
					t.Errorf("config.toml changed: %+v, want %+v", after, before)
				}
				return
			}
			if err != nil {
				t.Fatalf("UseAccount: %v", err)
			}
			if !use.Added {
				t.Errorf("use = %+v, want the dir reported as added", use)
			}
			if got, want := loadedAccounts(t, svc.Paths.Config), []string{fresh, a}; !slices.Equal(got, want) {
				t.Errorf("config.toml names %q, want %q", got, want)
			}
		})
	}
}

// claude keeps the default account's login in ~/.claude.json, beside ~/.claude.
func TestUseDefaultAddsTheDefaultAccountOnlyWhenItIsSignedIn(t *testing.T) {
	t.Run("signed out", func(t *testing.T) {
		home := accountHome(t, "")
		svc := accountService(t, home, rotationTOML(t.TempDir()))
		before := configFileOf(t, svc.Paths.Config)

		if _, err := svc.UseAccount(context.Background(), "default"); err == nil {
			t.Error("UseAccount added the default account with no login in ~/.claude.json")
		}
		if after := configFileOf(t, svc.Paths.Config); after != before {
			t.Errorf("config.toml changed: %+v, want %+v", after, before)
		}
	})

	t.Run("signed in", func(t *testing.T) {
		home := accountHome(t, "")
		a := t.TempDir()
		svc := accountService(t, home, rotationTOML(a))
		signIn(t, svc, "", teamSeat, "me@work.example", "claude_team")

		use := useAccount(t, svc, "default")

		if !use.Added {
			t.Errorf("use = %+v, want the default account reported as added", use)
		}
		if head, _ := keysIn(t, svc.Paths.Config); head != config.DefaultClaudeConfigDir {
			t.Errorf("claude_config_dir = %q, want %q", head, config.DefaultClaudeConfigDir)
		}
		if got, want := loadedAccounts(t, svc.Paths.Config), []string{"", a}; !slices.Equal(got, want) {
			t.Errorf("config.toml names %q, want %q", got, want)
		}
	})
}

func TestUseAccountRefusesANameItCannotPlace(t *testing.T) {
	for _, name := range []string{"nobody@example.com", "work", ".claude-work"} {
		t.Run(name, func(t *testing.T) {
			svc, _, _, _ := threeAccounts(t)
			before := configFileOf(t, svc.Paths.Config)

			if _, err := svc.UseAccount(context.Background(), name); err == nil {
				t.Errorf("UseAccount(%q) succeeded", name)
			}
			if after := configFileOf(t, svc.Paths.Config); after != before {
				t.Errorf("config.toml changed: %+v, want %+v", after, before)
			}
		})
	}
}

// A running dashboard sees the change on its next reload. The rewrite installs
// a new file, so its mark moves even though a reorder can keep the file's
// size.
func TestAnotherServiceReadsTheNewOrderOnItsNextReload(t *testing.T) {
	svc, a, b, c := threeAccounts(t)
	other := &Service{Cfg: svc.Config(), Paths: svc.Paths}
	mustReload(t, other)
	if loaded, err := other.ReloadConfig(); err != nil || loaded {
		t.Fatalf("ReloadConfig of an unchanged file = %v, %v, want nothing read", loaded, err)
	}

	useAccount(t, svc, c)
	loaded, err := other.ReloadConfig()

	if err != nil || !loaded {
		t.Fatalf("ReloadConfig after the use = %v, %v, want the file read", loaded, err)
	}
	if got, want := other.Config().ClaudeAccounts(), []string{c, a, b}; !slices.Equal(got, want) {
		t.Errorf("the other service's accounts = %q, want %q", got, want)
	}
}

// The teams screen can save while the account command's code runs in the same
// process. Each write must keep the other's key.
func TestUseAccountAndSaveTeamsKeepEachOthersKeys(t *testing.T) {
	for i := range 20 {
		svc, a, b, c := threeAccounts(t)
		want := []string{"PostHog/team-feature-flags", "PostHog/team-replay"}

		var wg sync.WaitGroup
		wg.Go(func() {
			if _, err := svc.UseAccount(context.Background(), c); err != nil {
				t.Errorf("UseAccount: %v", err)
			}
		})
		wg.Go(func() {
			if err := svc.SaveTeams(want); err != nil {
				t.Errorf("SaveTeams: %v", err)
			}
		})
		wg.Wait()

		cfg, err := config.Load(svc.Paths.Config)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(cfg.Teams, want) || !slices.Equal(cfg.ClaudeAccounts(), []string{c, a, b}) {
			t.Fatalf("run %d: teams = %q, accounts = %q, want both saved", i, cfg.Teams, cfg.ClaudeAccounts())
		}
	}
}

func rotationOf(t *testing.T, svc *Service) Rotation {
	t.Helper()
	rot, err := svc.Rotation(context.Background())
	if err != nil {
		t.Fatalf("Rotation: %v", err)
	}
	return rot
}

func TestRotationNamesWhereTheHeadComesFrom(t *testing.T) {
	for _, tc := range []struct {
		name, env, head string
		want            config.HeadSource
	}{
		{name: "config.toml", env: "/opt/env", head: "/opt/a", want: config.HeadFile},
		{name: "CLAUDE_CONFIG_DIR", env: "/opt/env", want: config.HeadEnvironment},
		{name: "claude's default", want: config.HeadClaudeDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := accountHome(t, tc.env)
			svc := accountService(t, home, rotationTOML(tc.head, "/opt/b"))

			rot := rotationOf(t, svc)

			if rot.Source != tc.want {
				t.Errorf("source = %v, want %v", rot.Source, tc.want)
			}
		})
	}
}

func TestRotationListsTheAccountsInOrderWithWhoTheyAre(t *testing.T) {
	home := accountHome(t, "")
	a, signedOut := t.TempDir(), t.TempDir()
	svc := accountService(t, home, rotationTOML(a, "~/.claude", signedOut))
	signIn(t, svc, a, teamSeat, "me@work.example", "claude_team")
	signIn(t, svc, "", ownOrg, "me@home.example", "claude_max")

	rot := rotationOf(t, svc)

	want := []AccountStatus{
		{Dir: a, Label: "me@work.example Team"},
		{Dir: "", Label: "me@home.example Max"},
		{Dir: signedOut, Label: ""},
	}
	if !reflect.DeepEqual(rot.Accounts, want) {
		t.Errorf("accounts = %+v, want %+v", rot.Accounts, want)
	}
}

// The pick stops at the first free account, so an account after it shows the
// limit the log recorded without a reading.
func TestRotationShowsTheRecordedLimitOfAnAccountAfterThePick(t *testing.T) {
	svc, a, b, _ := threeAccounts(t)
	limit := account.Limit{Account: b, Login: ownOrg, At: svc.now().Add(-time.Hour), Until: svc.now().Add(48 * time.Hour)}
	appendLimit(t, svc, limit)
	reader := &fakeUsage{readings: map[string]usage.Reading{b: underLimits}}
	svc.Usage = reader

	rot := rotationOf(t, svc)

	if !rot.Accounts[1].Until.Equal(limit.Until) {
		t.Errorf("%s's limit = %v, want %v", b, rot.Accounts[1].Until, limit.Until)
	}
	if !rot.Accounts[0].Until.IsZero() || !rot.Accounts[2].Until.IsZero() {
		t.Errorf("accounts = %+v, want no limit on %s or the last account", rot.Accounts, a)
	}
	if reads := reader.reads(); len(reads) != 0 {
		t.Errorf("read %q, want nothing read for an account after the pick", reads)
	}
}

func TestRotationShowsTheLimitOfAHeadThePickPassesOver(t *testing.T) {
	svc, a, b, _ := threeAccounts(t)
	limit := account.Limit{Account: a, Login: teamSeat, At: svc.now().Add(-time.Hour), Until: svc.now().Add(48 * time.Hour)}
	appendLimit(t, svc, limit)

	rot := rotationOf(t, svc)

	if !rot.Accounts[0].Until.Equal(limit.Until) {
		t.Errorf("%s's limit = %v, want %v", a, rot.Accounts[0].Until, limit.Until)
	}
	if rot.Next.Account != b || rot.Next.Limited() {
		t.Errorf("next = %+v, want %s", rot.Next, b)
	}
}

func TestRotationShowsNoLimitThatALiveReadingReleased(t *testing.T) {
	svc, a, _, _ := threeAccounts(t)
	appendLimit(t, svc, account.Limit{Account: a, Login: teamSeat, At: svc.now().Add(-time.Hour), Until: svc.now().Add(48 * time.Hour)})
	svc.Usage = &fakeUsage{readings: map[string]usage.Reading{a: underLimits}}

	rot := rotationOf(t, svc)

	if !rot.Accounts[0].Until.IsZero() || rot.Next.Account != a {
		t.Errorf("rotation = %+v, want %s free and picked", rot, a)
	}
}

func TestRotationShowsNoLimitThatHasReset(t *testing.T) {
	svc, a, _, _ := threeAccounts(t)
	appendLimit(t, svc, account.Limit{Account: a, Login: teamSeat, At: svc.now().Add(-3 * time.Hour), Until: svc.now().Add(-time.Hour)})

	rot := rotationOf(t, svc)

	if !rot.Accounts[0].Until.IsZero() {
		t.Errorf("%s's limit = %v, want none once it reset", a, rot.Accounts[0].Until)
	}
}

func TestRotationAfterUseAccountShowsTheNewDefault(t *testing.T) {
	inherited, b := t.TempDir(), t.TempDir()
	home := accountHome(t, inherited)
	svc := accountService(t, home, rotationTOML("", b))

	useAccount(t, svc, b)
	rot := rotationOf(t, svc)

	if rot.Source != config.HeadFile || len(rot.Accounts) == 0 || rot.Accounts[0].Dir != b || rot.Next.Account != b {
		t.Errorf("rotation = %+v, want %s from config.toml at the head and picked", rot, b)
	}
}

func TestRotationWritesNothing(t *testing.T) {
	svc, a, _, _ := threeAccounts(t)
	appendLimit(t, svc, account.Limit{Account: a, Login: teamSeat, At: svc.now().Add(-time.Hour), Until: svc.now().Add(48 * time.Hour)})
	svc.Usage = &fakeUsage{readings: map[string]usage.Reading{a: underLimits}}
	config0, limits0 := configFileOf(t, svc.Paths.Config), logBytes(t, svc)

	rotationOf(t, svc)

	if after := configFileOf(t, svc.Paths.Config); after != config0 {
		t.Errorf("config.toml changed: %+v, want %+v", after, config0)
	}
	if after := logBytes(t, svc); string(after) != string(limits0) {
		t.Errorf("limits log changed:\nbefore %s\nafter  %s", limits0, after)
	}
}

// The account command reports the account a review starts under. Rotation and
// NextAccount run on services of their own, so a cached reading of one cannot
// make the other agree.
func TestRotationPicksTheAccountNextAccountPicks(t *testing.T) {
	type dirs struct{ primary, twin, other string }
	for _, tc := range []struct {
		name     string
		limits   func(d dirs, now time.Time) []account.Limit
		readings func(d dirs) map[string]usage.Reading
	}{
		{name: "no limits"},
		{
			name: "the head limited and a fallback free",
			limits: func(d dirs, now time.Time) []account.Limit {
				return []account.Limit{{Account: d.primary, Login: teamSeat, At: now.Add(-time.Hour), Until: now.Add(48 * time.Hour)}}
			},
		},
		{
			name: "the head limited and freed by a reading",
			limits: func(d dirs, now time.Time) []account.Limit {
				return []account.Limit{{Account: d.primary, Login: teamSeat, At: now.Add(-time.Hour), Until: now.Add(48 * time.Hour)}}
			},
			readings: func(d dirs) map[string]usage.Reading { return map[string]usage.Reading{d.primary: underLimits} },
		},
		{
			name: "the head limited and a reading at its limit",
			limits: func(d dirs, now time.Time) []account.Limit {
				return []account.Limit{{Account: d.primary, Login: teamSeat, At: now.Add(-time.Hour), Until: now.Add(48 * time.Hour)}}
			},
			readings: func(d dirs) map[string]usage.Reading { return map[string]usage.Reading{d.primary: atLimit} },
		},
		{
			name: "every account limited",
			limits: func(d dirs, now time.Time) []account.Limit {
				return []account.Limit{
					{Account: d.primary, Login: teamSeat, At: now.Add(-time.Hour), Until: now.Add(48 * time.Hour)},
					{Account: d.other, Login: ownOrg, At: now.Add(-time.Hour), Until: now.Add(5 * time.Hour)},
				}
			},
		},
		{
			name: "a login limited through its twin",
			limits: func(d dirs, now time.Time) []account.Limit {
				return []account.Limit{{Account: d.twin, Login: teamSeat, At: now.Add(-time.Hour), Until: now.Add(48 * time.Hour)}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := accountHome(t, "")
			d := dirs{primary: t.TempDir(), twin: t.TempDir(), other: t.TempDir()}
			build := func() *Service {
				svc := accountService(t, home, rotationTOML(d.primary, d.twin, d.other))
				if tc.limits != nil {
					for _, limit := range tc.limits(d, svc.now()) {
						appendLimit(t, svc, limit)
					}
				}
				readings := map[string]usage.Reading{}
				if tc.readings != nil {
					readings = tc.readings(d)
				}
				svc.Usage = &fakeUsage{readings: readings}
				return svc
			}
			forRotation, forNext := build(), build()
			signIn(t, forRotation, d.primary, teamSeat, "me@work.example", "claude_team")
			signIn(t, forRotation, d.twin, teamSeat, "me@work.example", "claude_team")
			signIn(t, forRotation, d.other, ownOrg, "me@home.example", "claude_max")

			got := rotationOf(t, forRotation).Next
			want := nextAccount(t, forNext)

			if got.Account != want.Account || !got.Until.Equal(want.Until) || !got.Recheck.Equal(want.Recheck) {
				t.Errorf("Rotation picks %+v, NextAccount picks %+v", got, want)
			}
		})
	}
}

// UseAccount validates the new keys before the rename. A relative account that a hand
// edit left in the file would otherwise be copied into the rewrite.
func TestUseAccountWritesNothingWhenTheNewKeysDoNotLoad(t *testing.T) {
	svc, a, b, _ := threeAccounts(t)
	writeConfig(t, svc.Paths.Config, rotationTOML(a, b, "claude-work"))
	before := configFileOf(t, svc.Paths.Config)

	_, err := svc.UseAccount(context.Background(), b)

	if err == nil {
		t.Error("UseAccount wrote a rotation with a relative account")
	}
	if after := configFileOf(t, svc.Paths.Config); after != before {
		t.Errorf("config.toml changed: %+v, want %+v", after, before)
	}
}

// claude looks up its credentials by the exact CLAUDE_CONFIG_DIR string, while
// the path of the login file is cleaned. A dir spelled with a trailing slash
// therefore reads the login of the clean dir but has no credentials of its
// own. HOME reads the default account's login file the same way.
func TestUseAccountAddsADirOnlyWhenClaudeHasCredentialsForItsExactSpelling(t *testing.T) {
	home := accountHome(t, "")
	b := t.TempDir()
	svc := accountService(t, home, rotationTOML(b))
	clean := filepath.Join(t.TempDir(), "claude-new")
	signIn(t, svc, clean, ownOrg, "me@new.example", "claude_max")
	signIn(t, svc, "", teamSeat, "me@work.example", "claude_team")
	svc.Usage = &fakeUsage{creds: map[string]bool{clean: true}}

	for _, typed := range []string{clean + "/", clean + "//", filepath.Dir(clean) + "/./claude-new", home} {
		before := configFileOf(t, svc.Paths.Config)
		if _, err := svc.UseAccount(context.Background(), typed); err == nil {
			t.Errorf("UseAccount(%q) added a dir claude has no credentials for", typed)
		}
		if after := configFileOf(t, svc.Paths.Config); after != before {
			t.Errorf("UseAccount(%q) changed config.toml", typed)
		}
	}
	if _, err := svc.UseAccount(context.Background(), clean); err != nil {
		t.Errorf("UseAccount(%q): %v", clean, err)
	}
}

// Another process can move the account to the head after this one loaded
// config.toml. The report that follows the no-op must then read the file.
func TestUseAccountReadsTheFileItFoundAlreadyChanged(t *testing.T) {
	home := accountHome(t, "")
	a, b := t.TempDir(), t.TempDir()
	svc := accountService(t, home, rotationTOML(a, b))
	signIn(t, svc, b, ownOrg, "me@home.example", "claude_max")
	writeConfig(t, svc.Paths.Config, rotationTOML(b, a))

	use := useAccount(t, svc, b)

	if !use.Unchanged {
		t.Errorf("use = %+v, want it unchanged", use)
	}
	if got := svc.Config().ClaudeAccounts(); !slices.Equal(got, []string{b, a}) {
		t.Errorf("rotation = %q, want the one config.toml holds: %q", got, []string{b, a})
	}
}
