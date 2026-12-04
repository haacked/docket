package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

// isolate points HOME at a new directory and sets CLAUDE_CONFIG_DIR to env, so
// no test reads the real ~/.claude or the variable this process inherited.
// expand reads an empty env as the variable unset.
func isolate(t *testing.T, env string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", env)
	return home
}

func atHome(s, home string) string {
	return strings.ReplaceAll(s, "{home}", home)
}

func allAtHome(ss []string, home string) []string {
	out := make([]string, 0, len(ss))
	for _, s := range ss {
		out = append(out, atHome(s, home))
	}
	return out
}

// decoded parses body as UpdateKeys does for its callback. It holds the keys
// as the file spells them and fills in no default.
func decoded(t *testing.T, body string) map[string]any {
	t.Helper()
	values := map[string]any{}
	if err := toml.Unmarshal([]byte(body), &values); err != nil {
		t.Fatal(err)
	}
	return values
}

func dirsOf(accounts []Spelled) []string {
	dirs := make([]string, 0, len(accounts))
	for _, a := range accounts {
		dirs = append(dirs, a.Dir)
	}
	return dirs
}

func writeBody(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// writtenKeys reads the two rotation keys from config.toml as the file spells
// them.
func writtenKeys(t *testing.T, path string) (head string, fallbacks []string) {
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

func TestReadRotationReadsAMissingHeadAndAnEmptyHeadTheSame(t *testing.T) {
	isolate(t, "")
	missing, err := ReadRotation(decoded(t, "claude_fallback_config_dirs = [\"/opt/b\"]\n"))
	if err != nil {
		t.Fatalf("ReadRotation(missing): %v", err)
	}
	empty, err := ReadRotation(decoded(t, "claude_config_dir = \"\"\nclaude_fallback_config_dirs = [\"/opt/b\"]\n"))
	if err != nil {
		t.Fatalf("ReadRotation(empty): %v", err)
	}

	for _, inherited := range []string{"", "/opt/env"} {
		fromMissing, missingSource := missing.Accounts(inherited, "/h/.claude")
		fromEmpty, emptySource := empty.Accounts(inherited, "/h/.claude")
		if !slices.Equal(fromMissing, fromEmpty) || missingSource != emptySource {
			t.Errorf("inherited %q: missing head reads %+v from %v, empty head reads %+v from %v", inherited, fromMissing, missingSource, fromEmpty, emptySource)
		}
	}
}

func TestReadRotationRefusesKeysOfTheWrongType(t *testing.T) {
	for name, body := range map[string]string{
		"a number as the head":          "claude_config_dir = 3\n",
		"a list as the head":            "claude_config_dir = [\"/opt/a\"]\n",
		"a number among the fallbacks":  "claude_fallback_config_dirs = [\"/opt/a\", 3]\n",
		"a string as the fallback list": "claude_fallback_config_dirs = \"/opt/a\"\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := ReadRotation(decoded(t, body)); err == nil {
				t.Error("ReadRotation accepted it")
			}
		})
	}
}

// toml decodes an array of strings as []any. ReadRotation reads it element by
// element.
func TestReadRotationReadsFallbacksAsTomlDecodesThem(t *testing.T) {
	home := isolate(t, "")
	rot, err := ReadRotation(decoded(t, "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"/opt/b\", \"~/.claude-c\"]\n"))
	if err != nil {
		t.Fatalf("ReadRotation: %v", err)
	}

	got, _ := rot.Accounts("", filepath.Join(home, ".claude"))

	want := []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}, {Raw: "/opt/b", Dir: "/opt/b"}, {Raw: "~/.claude-c", Dir: filepath.Join(home, ".claude-c")}}
	if !slices.Equal(got, want) {
		t.Errorf("accounts = %+v, want %+v", got, want)
	}
}

func TestAccountsNamesWhereTheHeadComesFrom(t *testing.T) {
	for _, tc := range []struct {
		name, body, inherited string
		wantHead              Spelled
		wantSource            HeadSource
	}{
		{name: "the file", body: "claude_config_dir = \"/opt/a\"\n", inherited: "/opt/env", wantHead: Spelled{Raw: "/opt/a", Dir: "/opt/a"}, wantSource: HeadFile},
		{name: "a tilde in the file", body: "claude_config_dir = \"~/.claude-work\"\n", wantHead: Spelled{Raw: "~/.claude-work", Dir: "{home}/.claude-work"}, wantSource: HeadFile},
		{name: "claude's own dir in the file", body: "claude_config_dir = \"~/.claude\"\n", inherited: "/opt/env", wantHead: Spelled{Raw: "~/.claude", Dir: ""}, wantSource: HeadFile},
		{name: "the environment", body: "github_user = \"haacked\"\n", inherited: "/opt/env", wantHead: Spelled{Raw: "/opt/env", Dir: "/opt/env"}, wantSource: HeadEnvironment},
		{name: "a tilde in the environment", body: "", inherited: "~/.claude-env", wantHead: Spelled{Raw: "~/.claude-env", Dir: "{home}/.claude-env"}, wantSource: HeadEnvironment},
		// Load reads the variable as given, so claude's own dir spelled there
		// stays a login of its own. The account command refuses to write it.
		{name: "claude's own dir in the environment", body: "", inherited: "~/.claude", wantHead: Spelled{Raw: "~/.claude", Dir: "{home}/.claude"}, wantSource: HeadEnvironment},
		{name: "the environment under an empty head", body: "claude_config_dir = \"\"\n", inherited: "/opt/env", wantHead: Spelled{Raw: "/opt/env", Dir: "/opt/env"}, wantSource: HeadEnvironment},
		{name: "claude's default", body: "", wantHead: Spelled{Raw: "", Dir: ""}, wantSource: HeadClaudeDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolate(t, tc.inherited)
			rot, err := ReadRotation(decoded(t, tc.body))
			if err != nil {
				t.Fatalf("ReadRotation: %v", err)
			}

			got, source := rot.Accounts(tc.inherited, filepath.Join(home, ".claude"))

			want := Spelled{Raw: tc.wantHead.Raw, Dir: atHome(tc.wantHead.Dir, home)}
			if len(got) == 0 || got[0] != want {
				t.Errorf("accounts = %+v, want %+v first", got, want)
			}
			if source != tc.wantSource {
				t.Errorf("source = %v, want %v", source, tc.wantSource)
			}
		})
	}
}

// Accounts reads the rotation the way Load does, for every shape a file and
// the environment can give it.
func TestAccountsAgreeWithLoad(t *testing.T) {
	for _, tc := range []struct{ name, env, body string }{
		{name: "nothing set"},
		{name: "the environment alone", env: "/opt/env"},
		{name: "a tilde environment", env: "~/.claude-env", body: "claude_fallback_config_dirs = [\"/opt/b\"]\n"},
		{name: "claude's dir spelled in the environment", env: "~/.claude", body: "claude_fallback_config_dirs = [\"~/.claude\"]\n"},
		{name: "an empty head", env: "/opt/env", body: "claude_config_dir = \"\"\nclaude_fallback_config_dirs = [\"/opt/b\"]\n"},
		{name: "a tilde head", env: "/opt/env", body: "claude_config_dir = \"~/.claude-work\"\nclaude_fallback_config_dirs = [\"/opt/b\"]\n"},
		{name: "claude's dir as the head", env: "/opt/env", body: "claude_config_dir = \"{home}/.claude/\"\nclaude_fallback_config_dirs = [\"/opt/b\"]\n"},
		{name: "repeats and twins", body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"\", \"/opt/a\", \"~/.claude\", \"/opt/b\", \"/opt/b/\", \"~/.claude-work/\", \"{home}/.claude-work\"]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolate(t, tc.env)
			body := atHome(tc.body, home)
			path := writeBody(t, body)
			cfg, err := Load(path)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			rot, err := ReadRotation(decoded(t, body))
			if err != nil {
				t.Fatalf("ReadRotation: %v", err)
			}

			got, _ := rot.Accounts(tc.env, filepath.Join(home, ".claude"))

			if !slices.Equal(dirsOf(got), cfg.ClaudeAccounts()) {
				t.Errorf("Accounts = %q, Load reads %q", dirsOf(got), cfg.ClaudeAccounts())
			}
		})
	}
}

// A head that also sits in the fallbacks is written once. The default account
// keeps the first spelling the file gave it.
func TestAccountsCollapseSpellingsOfOneDirToTheFirst(t *testing.T) {
	home := isolate(t, "")
	body := "claude_config_dir = \"/opt/a\"\n" +
		"claude_fallback_config_dirs = [\"/opt/b\", \"/opt/a\", \"~/.claude\", \"\", \"{home}/.claude/\", \"/opt/b\", \"/opt/b/\"]\n"
	rot, err := ReadRotation(decoded(t, atHome(body, home)))
	if err != nil {
		t.Fatalf("ReadRotation: %v", err)
	}

	got, _ := rot.Accounts("", filepath.Join(home, ".claude"))

	want := []Spelled{
		{Raw: "/opt/a", Dir: "/opt/a"},
		{Raw: "/opt/b", Dir: "/opt/b"},
		{Raw: "~/.claude", Dir: ""},
		// claude reads /opt/b/ as a login of its own, so it stays.
		{Raw: "/opt/b/", Dir: "/opt/b/"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("accounts = %+v, want %+v", got, want)
	}
}

func TestPromoteMovesTheTargetToTheHeadAndKeepsTheOthersInOrder(t *testing.T) {
	a, b, c := Spelled{Raw: "/opt/a", Dir: "/opt/a"}, Spelled{Raw: "~/.claude-b", Dir: "/h/.claude-b"}, Spelled{Raw: "~/.claude", Dir: ""}
	for _, tc := range []struct {
		name   string
		target Spelled
		want   []Spelled
	}{
		{name: "from the middle", target: b, want: []Spelled{b, a, c}},
		{name: "already first", target: a, want: []Spelled{a, b, c}},
		{name: "from the end", target: c, want: []Spelled{c, a, b}},
		{name: "new", target: Spelled{Raw: "/opt/new", Dir: "/opt/new"}, want: []Spelled{{Raw: "/opt/new", Dir: "/opt/new"}, a, b, c}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			accounts := []Spelled{a, b, c}

			got := Promote(accounts, tc.target)

			if !slices.Equal(got, tc.want) {
				t.Errorf("Promote = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// useAccount reports the order before the reorder, so Promote must leave its
// input as it was.
func TestPromoteLeavesItsInputAlone(t *testing.T) {
	accounts := []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}, {Raw: "/opt/b", Dir: "/opt/b"}, {Raw: "/opt/c", Dir: "/opt/c"}}
	before := slices.Clone(accounts)

	Promote(accounts, accounts[2])

	if !slices.Equal(accounts, before) {
		t.Errorf("accounts = %+v after Promote, want %+v", accounts, before)
	}
}

// An empty claude_config_dir makes expand take CLAUDE_CONFIG_DIR from the
// environment. RotationKeys therefore writes the default account as ~/.claude.
func TestRotationKeysWriteTheDefaultAccountAsClaudesDir(t *testing.T) {
	for _, tc := range []struct {
		name          string
		accounts      []Spelled
		wantHead      string
		wantFallbacks []string
	}{
		{name: "the default account as the head", accounts: []Spelled{{Raw: "", Dir: ""}, {Raw: "/opt/a", Dir: "/opt/a"}}, wantHead: DefaultClaudeConfigDir, wantFallbacks: []string{"/opt/a"}},
		{name: "the default account as a fallback", accounts: []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}, {Raw: "", Dir: ""}}, wantHead: "/opt/a", wantFallbacks: []string{DefaultClaudeConfigDir}},
		{name: "a spelling of claude's dir kept", accounts: []Spelled{{Raw: "/Users/me/.claude/", Dir: ""}, {Raw: "~/.claude-work", Dir: "/Users/me/.claude-work"}}, wantHead: "/Users/me/.claude/", wantFallbacks: []string{"~/.claude-work"}},
		{name: "trailing slashes kept", accounts: []Spelled{{Raw: "/opt/b/", Dir: "/opt/b/"}, {Raw: "/opt/b", Dir: "/opt/b"}}, wantHead: "/opt/b/", wantFallbacks: []string{"/opt/b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head, fallbacks := RotationKeys(tc.accounts)

			if head != tc.wantHead || !slices.Equal(fallbacks, tc.wantFallbacks) {
				t.Errorf("RotationKeys = %q, %q, want %q, %q", head, fallbacks, tc.wantHead, tc.wantFallbacks)
			}
		})
	}
}

func TestRotationKeysOfOneAccountHaveNoFallbacks(t *testing.T) {
	head, fallbacks := RotationKeys([]Spelled{{Raw: "/opt/a", Dir: "/opt/a"}})

	if head != "/opt/a" || len(fallbacks) != 0 {
		t.Errorf("RotationKeys = %q, %q, want /opt/a and no fallbacks", head, fallbacks)
	}
}

// resolveFixture is a rotation of ~/.claude-work, /opt/max, and the default
// account, which the file spells ~/.claude.
func resolveFixture(t *testing.T) (home string, accounts []Spelled) {
	t.Helper()
	home = isolate(t, "")
	return home, []Spelled{
		{Raw: "~/.claude-work", Dir: filepath.Join(home, ".claude-work")},
		{Raw: "/opt/max", Dir: "/opt/max"},
		{Raw: "~/.claude", Dir: ""},
	}
}

func signedInOnly(dirs ...string) func(string) bool {
	return func(dir string) bool { return slices.Contains(dirs, dir) }
}

func signedInAll(string) bool { return true }

func TestResolveAccountFindsAnAccountInTheRotation(t *testing.T) {
	for _, tc := range []struct {
		name, typed string
		want        int
	}{
		{name: "default", typed: "default", want: 2},
		{name: "claude's dir with a tilde", typed: "~/.claude", want: 2},
		{name: "claude's dir in full", typed: "{home}/.claude", want: 2},
		{name: "claude's dir in full with a trailing slash", typed: "{home}/.claude/", want: 2},
		{name: "the file's tilde spelling", typed: "~/.claude-work", want: 0},
		{name: "the absolute form of a tilde entry", typed: "{home}/.claude-work", want: 0},
		{name: "a tilde spelling with a trailing slash", typed: "~/.claude-work/", want: 0},
		{name: "an absolute entry", typed: "/opt/max", want: 1},
		{name: "an email", typed: "me@work.example", want: 0},
		{name: "an email in another case", typed: "ME@Work.Example", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, accounts := resolveFixture(t)
			emails := map[string]string{accounts[0].Dir: "me@work.example", "/opt/max": "me@home.example"}

			target, added, err := ResolveAccount(atHome(tc.typed, home), accounts, filepath.Join(home, ".claude"), emails, signedInOnly())

			if err != nil {
				t.Fatalf("ResolveAccount(%q): %v", tc.typed, err)
			}
			if target != accounts[tc.want] || added {
				t.Errorf("ResolveAccount(%q) = %+v, added %v, want %+v from the rotation", tc.typed, target, added, accounts[tc.want])
			}
		})
	}
}

// The file holds the absolute form. A tilde name for it resolves to the file's
// spelling, so the rewrite keeps the string claude hashes.
func TestResolveAccountReturnsTheFilesSpellingForATildeName(t *testing.T) {
	home := isolate(t, "")
	abs := filepath.Join(home, ".claude-work")
	accounts := []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}, {Raw: abs, Dir: abs}}

	target, added, err := ResolveAccount("~/.claude-work", accounts, filepath.Join(home, ".claude"), nil, signedInOnly())

	if err != nil || added || target != accounts[1] {
		t.Errorf("ResolveAccount = %+v, added %v, %v, want %+v", target, added, err, accounts[1])
	}
}

// Both spellings are in the rotation, and claude reads them as two logins.
func TestResolveAccountMatchesTheExactSpellingOfATrailingSlashTwin(t *testing.T) {
	home := isolate(t, "")
	accounts := []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}, {Raw: "/opt/b", Dir: "/opt/b"}, {Raw: "/opt/b/", Dir: "/opt/b/"}}

	for _, want := range accounts[1:] {
		target, added, err := ResolveAccount(want.Raw, accounts, filepath.Join(home, ".claude"), nil, signedInOnly())
		if err != nil || added || target != want {
			t.Errorf("ResolveAccount(%q) = %+v, added %v, %v, want %+v", want.Raw, target, added, err, want)
		}
	}
}

func TestResolveAccountRefusesAnEmailTwoAccountsShare(t *testing.T) {
	home := isolate(t, "")
	accounts := []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}, {Raw: "/opt/team", Dir: "/opt/team"}, {Raw: "/opt/max", Dir: "/opt/max"}}
	emails := map[string]string{"/opt/a": "me@work.example", "/opt/team": "me@home.example", "/opt/max": "me@home.example"}

	_, _, err := ResolveAccount("me@home.example", accounts, filepath.Join(home, ".claude"), emails, signedInOnly())

	if err == nil {
		t.Fatal("ResolveAccount picked one of two accounts signed in as the same email")
	}
	for _, dir := range []string{"/opt/team", "/opt/max"} {
		if !strings.Contains(err.Error(), dir) {
			t.Errorf("error = %q, want it to name %s so the user can give the dir instead", err, dir)
		}
	}
}

func TestResolveAccountRefusesAnEmailOfNoAccountInTheRotation(t *testing.T) {
	home := isolate(t, "")
	accounts := []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}}
	emails := map[string]string{"/opt/a": "me@work.example", "/opt/gone": "me@home.example"}

	if _, _, err := ResolveAccount("me@home.example", accounts, filepath.Join(home, ".claude"), emails, signedInAll); err == nil {
		t.Error("ResolveAccount matched an email of a dir outside the rotation")
	}
}

func TestResolveAccountRefusesANameItCannotPlace(t *testing.T) {
	for _, typed := range []string{
		"nobody@example.com",
		"work",
		".claude-work",
		"./.claude-work",
		"../.claude-work",
		"claude-work/",
	} {
		t.Run(typed, func(t *testing.T) {
			home := isolate(t, "")
			accounts := []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}, {Raw: "/opt/max", Dir: "/opt/max"}}
			emails := map[string]string{"/opt/max": "me@home.example"}

			// A relative dir is refused even when it is signed in.
			_, _, err := ResolveAccount(typed, accounts, filepath.Join(home, ".claude"), emails, signedInAll)

			if err == nil {
				t.Fatalf("ResolveAccount(%q) succeeded", typed)
			}
			for _, dir := range []string{"/opt/a", "/opt/max"} {
				if !strings.Contains(err.Error(), dir) {
					t.Errorf("error = %q, want it to list the rotation's %s", err, dir)
				}
			}
		})
	}
}

// A path that cleans to a rotation entry but is spelled differently names
// another keychain login. The directory on disk is the same, so it passes a
// login check. The error shows the rotation's spelling.
func TestResolveAccountRefusesANearMissOfARotationEntry(t *testing.T) {
	for _, tc := range []struct {
		name, entry, typed string
	}{
		{name: "a trailing slash typed", entry: "/opt/w", typed: "/opt/w/"},
		{name: "a trailing slash in the file", entry: "/opt/w/", typed: "/opt/w"},
		{name: "a dot segment typed", entry: "/opt/w", typed: "/opt/./w"},
		{name: "a double slash typed", entry: "/opt/w", typed: "/opt//w"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolate(t, "")
			accounts := []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}, {Raw: tc.entry, Dir: tc.entry}}

			_, _, err := ResolveAccount(tc.typed, accounts, filepath.Join(home, ".claude"), nil, signedInAll)

			if err == nil {
				t.Fatalf("ResolveAccount(%q) accepted a near miss of %q", tc.typed, tc.entry)
			}
			// A typed name that contains the entry would pass this check by
			// itself. The tilde test below covers that shape.
			if !strings.Contains(tc.typed, tc.entry) && !strings.Contains(err.Error(), tc.entry) {
				t.Errorf("error = %q, want the rotation's spelling %q", err, tc.entry)
			}
		})
	}
}

// The file spells the entry with a tilde. The near miss is typed in full with a
// trailing slash, so the error can show the tilde form only by reading the
// rotation.
func TestResolveAccountRefusesANearMissAndShowsTheTildeSpelling(t *testing.T) {
	home, accounts := resolveFixture(t)

	_, _, err := ResolveAccount(filepath.Join(home, ".claude-work")+"/", accounts, filepath.Join(home, ".claude"), nil, signedInAll)

	if err == nil {
		t.Fatal("ResolveAccount accepted a near miss of ~/.claude-work")
	}
	if !strings.Contains(err.Error(), "~/.claude-work") {
		t.Errorf("error = %q, want the rotation's spelling ~/.claude-work", err)
	}
}

func TestResolveAccountAddsASignedInDirOutsideTheRotation(t *testing.T) {
	for _, tc := range []struct{ name, typed, dir string }{
		{name: "an absolute dir", typed: "/opt/new", dir: "/opt/new"},
		{name: "a tilde dir", typed: "~/.claude-new", dir: "{home}/.claude-new"},
		{name: "a tilde dir with a trailing slash", typed: "~/.claude-new/", dir: "{home}/.claude-new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, accounts := resolveFixture(t)
			dir := atHome(tc.dir, home)

			target, added, err := ResolveAccount(tc.typed, accounts, filepath.Join(home, ".claude"), nil, signedInOnly(dir))

			if err != nil {
				t.Fatalf("ResolveAccount(%q): %v", tc.typed, err)
			}
			if want := (Spelled{Raw: tc.typed, Dir: dir}); target != want || !added {
				t.Errorf("ResolveAccount(%q) = %+v, added %v, want %+v added as typed", tc.typed, target, added, want)
			}
		})
	}
}

// signedIn gets the dir claude would run under, not the name as typed.
func TestResolveAccountAsksWhetherTheExpandedDirIsSignedIn(t *testing.T) {
	home, accounts := resolveFixture(t)
	var asked []string
	signedIn := func(dir string) bool {
		asked = append(asked, dir)
		return false
	}

	_, _, _ = ResolveAccount("~/.claude-new", accounts, filepath.Join(home, ".claude"), nil, signedIn)

	if want := filepath.Join(home, ".claude-new"); !slices.Contains(asked, want) {
		t.Errorf("signedIn asked about %q, want %q", asked, want)
	}
}

func TestResolveAccountRefusesADirThatIsNotSignedIn(t *testing.T) {
	home, accounts := resolveFixture(t)

	_, _, err := ResolveAccount("/opt/new", accounts, filepath.Join(home, ".claude"), nil, signedInOnly())

	if err == nil {
		t.Error("ResolveAccount added a dir that is not signed in")
	}
}

// The default account runs with CLAUDE_CONFIG_DIR unset, so its sign-in hint
// cannot name the variable.
func TestResolveAccountTellsHowToSignInTheDefaultAccount(t *testing.T) {
	home := isolate(t, "")
	accounts := []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}}

	_, _, err := ResolveAccount("default", accounts, filepath.Join(home, ".claude"), nil, signedInOnly())

	if err == nil {
		t.Fatal("ResolveAccount added the default account while it is signed out")
	}
	if strings.Contains(err.Error(), "CLAUDE_CONFIG_DIR=") || !strings.Contains(err.Error(), "CLAUDE_CONFIG_DIR unset") {
		t.Errorf("error = %q, want it to say to run claude with CLAUDE_CONFIG_DIR unset", err)
	}
}

func TestResolveAccountAddsTheDefaultAccountOnlyWhenItIsSignedIn(t *testing.T) {
	for _, typed := range []string{"default", "~/.claude"} {
		t.Run(typed, func(t *testing.T) {
			home := isolate(t, "")
			accounts := []Spelled{{Raw: "/opt/a", Dir: "/opt/a"}}

			if _, _, err := ResolveAccount(typed, accounts, filepath.Join(home, ".claude"), nil, signedInOnly()); err == nil {
				t.Errorf("ResolveAccount(%q) added the default account while it is signed out", typed)
			}

			target, added, err := ResolveAccount(typed, accounts, filepath.Join(home, ".claude"), nil, signedInOnly(""))
			if err != nil {
				t.Fatalf("ResolveAccount(%q) with the default account signed in: %v", typed, err)
			}
			if target.Dir != "" || !added {
				t.Errorf("ResolveAccount(%q) = %+v, added %v, want the default account added", typed, target, added)
			}
			if head, _ := RotationKeys([]Spelled{target}); head != DefaultClaudeConfigDir {
				t.Errorf("the default account is written as %q, want %q", head, DefaultClaudeConfigDir)
			}
		})
	}
}

// use runs the reorder the way the account command does: one read of the file,
// the new keys validated, and one write.
func use(t *testing.T, path, name string, signedIn func(string) bool) (before []Spelled, err error) {
	t.Helper()
	defaultDir := ExpandHome(DefaultClaudeConfigDir)
	err = UpdateKeys(path, func(values map[string]any) (bool, error) {
		rot, err := ReadRotation(values)
		if err != nil {
			return false, err
		}
		before, _ = rot.Accounts(os.Getenv("CLAUDE_CONFIG_DIR"), defaultDir)
		target, _, err := ResolveAccount(name, before, defaultDir, nil, signedIn)
		if err != nil {
			return false, err
		}
		head, fallbacks := RotationKeys(Promote(before, target))
		values["claude_config_dir"] = head
		values["claude_fallback_config_dirs"] = fallbacks
		if _, err := ParseKeys(path, values); err != nil {
			return false, err
		}
		return true, nil
	})
	return before, err
}

// claude hashes the exact CLAUDE_CONFIG_DIR string into the keychain entry it
// looks up. Every account the rotation names before the write is the same
// login after it, and the only new string is the one the user typed.
func TestUseKeepsEverySpellingTheRotationHad(t *testing.T) {
	for _, tc := range []struct {
		name string
		env  string
		body string
		use  string
		// wantHead and wantFallbacks are the keys as written. wantAccounts is
		// what Load reads from them. A {home} in any of them is the test's home.
		wantHead      string
		wantFallbacks []string
		wantAccounts  []string
	}{
		{
			name: "a tilde head and an absolute fallback",
			body: "claude_config_dir = \"~/.claude-work\"\nclaude_fallback_config_dirs = [\"/opt/max\"]\n",
			use:  "/opt/max", wantHead: "/opt/max", wantFallbacks: []string{"~/.claude-work"}, wantAccounts: []string{"/opt/max", "{home}/.claude-work"},
		},
		{
			name: "the last fallback",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"/opt/b\", \"/opt/c\"]\n",
			use:  "/opt/c", wantHead: "/opt/c", wantFallbacks: []string{"/opt/a", "/opt/b"}, wantAccounts: []string{"/opt/c", "/opt/a", "/opt/b"},
		},
		{
			name: "a fallback in the middle",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"/opt/b\", \"/opt/c\"]\n",
			use:  "/opt/b", wantHead: "/opt/b", wantFallbacks: []string{"/opt/a", "/opt/c"}, wantAccounts: []string{"/opt/b", "/opt/a", "/opt/c"},
		},
		{
			name: "claude's dir as the head",
			env:  "/opt/other",
			body: "claude_config_dir = \"~/.claude\"\nclaude_fallback_config_dirs = [\"/opt/b\"]\n",
			use:  "/opt/b", wantHead: "/opt/b", wantFallbacks: []string{"~/.claude"}, wantAccounts: []string{"/opt/b", ""},
		},
		{
			name: "claude's dir in full with a trailing slash as the head",
			body: "claude_config_dir = \"{home}/.claude/\"\nclaude_fallback_config_dirs = [\"/opt/b\"]\n",
			use:  "/opt/b", wantHead: "/opt/b", wantFallbacks: []string{"{home}/.claude/"}, wantAccounts: []string{"/opt/b", ""},
		},
		{
			name: "no head and no CLAUDE_CONFIG_DIR",
			body: "claude_fallback_config_dirs = [\"/opt/b\"]\n",
			use:  "/opt/b", wantHead: "/opt/b", wantFallbacks: []string{"~/.claude"}, wantAccounts: []string{"/opt/b", ""},
		},
		{
			name: "an empty head under a CLAUDE_CONFIG_DIR",
			env:  "/opt/env",
			body: "claude_config_dir = \"\"\nclaude_fallback_config_dirs = [\"/opt/b\"]\n",
			use:  "/opt/b", wantHead: "/opt/b", wantFallbacks: []string{"/opt/env"}, wantAccounts: []string{"/opt/b", "/opt/env"},
		},
		{
			name: "no head under a tilde CLAUDE_CONFIG_DIR",
			env:  "~/.claude-env",
			body: "claude_fallback_config_dirs = [\"/opt/b\"]\n",
			use:  "/opt/b", wantHead: "/opt/b", wantFallbacks: []string{"~/.claude-env"}, wantAccounts: []string{"/opt/b", "{home}/.claude-env"},
		},
		{
			name: "no head pinned to the CLAUDE_CONFIG_DIR it inherited",
			env:  "/opt/env",
			body: "claude_fallback_config_dirs = [\"/opt/b\"]\n",
			use:  "/opt/env", wantHead: "/opt/env", wantFallbacks: []string{"/opt/b"}, wantAccounts: []string{"/opt/env", "/opt/b"},
		},
		{
			name: "fallbacks that repeat the head and spell the default two ways",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"\", \"/opt/a\", \"~/.claude\", \"/opt/b\"]\n",
			use:  "/opt/b", wantHead: "/opt/b", wantFallbacks: []string{"/opt/a", "~/.claude"}, wantAccounts: []string{"/opt/b", "/opt/a", ""},
		},
		{
			name: "a trailing-slash twin in the fallbacks",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"/opt/b\", \"/opt/b/\"]\n",
			use:  "/opt/b/", wantHead: "/opt/b/", wantFallbacks: []string{"/opt/a", "/opt/b"}, wantAccounts: []string{"/opt/b/", "/opt/a", "/opt/b"},
		},
		{
			name: "a tilde name typed with a trailing slash",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"~/.claude-work\"]\n",
			use:  "~/.claude-work/", wantHead: "~/.claude-work", wantFallbacks: []string{"/opt/a"}, wantAccounts: []string{"{home}/.claude-work", "/opt/a"},
		},
		{
			name: "a tilde name for an absolute entry",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"{home}/.claude-work\"]\n",
			use:  "~/.claude-work", wantHead: "{home}/.claude-work", wantFallbacks: []string{"/opt/a"}, wantAccounts: []string{"{home}/.claude-work", "/opt/a"},
		},
		{
			name: "an absolute name for a tilde entry",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"~/.claude-work\"]\n",
			use:  "{home}/.claude-work", wantHead: "~/.claude-work", wantFallbacks: []string{"/opt/a"}, wantAccounts: []string{"{home}/.claude-work", "/opt/a"},
		},
		{
			name: "default under a CLAUDE_CONFIG_DIR set elsewhere",
			env:  "/opt/other",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"~/.claude\"]\n",
			use:  "default", wantHead: "~/.claude", wantFallbacks: []string{"/opt/a"}, wantAccounts: []string{"", "/opt/a"},
		},
		{
			name: "default spelled empty in the fallbacks",
			env:  "/opt/other",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"\", \"/opt/b\"]\n",
			use:  "default", wantHead: "~/.claude", wantFallbacks: []string{"/opt/a", "/opt/b"}, wantAccounts: []string{"", "/opt/a", "/opt/b"},
		},
		{
			name: "default typed in full",
			env:  "/opt/other",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"{home}/.claude/\"]\n",
			use:  "{home}/.claude", wantHead: "{home}/.claude/", wantFallbacks: []string{"/opt/a"}, wantAccounts: []string{"", "/opt/a"},
		},
		{
			name: "default pinned when the file names no head",
			body: "claude_fallback_config_dirs = [\"/opt/b\"]\n",
			use:  "default", wantHead: "~/.claude", wantFallbacks: []string{"/opt/b"}, wantAccounts: []string{"", "/opt/b"},
		},
		{
			name: "a new signed-in dir",
			body: "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"/opt/b\"]\n",
			use:  "/opt/new", wantHead: "/opt/new", wantFallbacks: []string{"/opt/a", "/opt/b"}, wantAccounts: []string{"/opt/new", "/opt/a", "/opt/b"},
		},
		{
			name: "a new signed-in tilde dir",
			body: "claude_config_dir = \"/opt/a\"\n",
			use:  "~/.claude-new", wantHead: "~/.claude-new", wantFallbacks: []string{"/opt/a"}, wantAccounts: []string{"{home}/.claude-new", "/opt/a"},
		},
		{
			name: "the head that is already first",
			body: "claude_config_dir = \"~/.claude-work\"\nclaude_fallback_config_dirs = [\"/opt/b\"]\n",
			use:  "~/.claude-work", wantHead: "~/.claude-work", wantFallbacks: []string{"/opt/b"}, wantAccounts: []string{"{home}/.claude-work", "/opt/b"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolate(t, tc.env)
			path := writeBody(t, atHome(tc.body, home)+"github_user = \"haacked\"\n")
			loadedBefore, err := Load(path)
			if err != nil {
				t.Fatalf("Load before: %v", err)
			}
			signedIn := signedInOnly("/opt/new", filepath.Join(home, ".claude-new"))

			before, err := use(t, path, atHome(tc.use, home), signedIn)
			if err != nil {
				t.Fatalf("use %q: %v", tc.use, err)
			}

			if got, want := dirsOf(before), loadedBefore.ClaudeAccounts(); !slices.Equal(got, want) {
				t.Errorf("Accounts read %q from the file, Load reads %q", got, want)
			}
			head, fallbacks := writtenKeys(t, path)
			if want := atHome(tc.wantHead, home); head != want {
				t.Errorf("claude_config_dir = %q, want %q", head, want)
			}
			if want := allAtHome(tc.wantFallbacks, home); !slices.Equal(fallbacks, want) {
				t.Errorf("claude_fallback_config_dirs = %q, want %q", fallbacks, want)
			}
			after, err := Load(path)
			if err != nil {
				t.Fatalf("Load after: %v", err)
			}
			if want := allAtHome(tc.wantAccounts, home); !slices.Equal(after.ClaudeAccounts(), want) {
				t.Errorf("Load reads the rotation as %q, want %q", after.ClaudeAccounts(), want)
			}
			if after.GitHubUser != "haacked" {
				t.Errorf("github_user = %q, want it kept", after.GitHubUser)
			}
		})
	}
}

// An empty claude_config_dir would make every later Load take the head from
// whatever CLAUDE_CONFIG_DIR the shell that starts docket exports.
func TestUsingTheDefaultAccountNeverWritesAnEmptyHead(t *testing.T) {
	isolate(t, "/opt/other")
	path := writeBody(t, "claude_config_dir = \"/opt/a\"\nclaude_fallback_config_dirs = [\"\"]\n")

	if _, err := use(t, path, "default", signedInOnly()); err != nil {
		t.Fatalf("use default: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "claude_config_dir = \"~/.claude\"") {
		t.Errorf("config.toml = %s, want claude_config_dir = \"~/.claude\"", data)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ClaudeConfigDir != "" {
		t.Errorf("Load reads the head as %q under CLAUDE_CONFIG_DIR=/opt/other, want the default account", cfg.ClaudeConfigDir)
	}
}

func TestParseKeysRefusesARelativeAccount(t *testing.T) {
	for name, values := range map[string]map[string]any{
		"a relative head":                {"claude_config_dir": ".claude-work"},
		"a relative fallback":            {"claude_config_dir": "/opt/a", "claude_fallback_config_dirs": []string{"/opt/b", "claude-work/"}},
		"a relative fallback as decoded": {"claude_config_dir": "/opt/a", "claude_fallback_config_dirs": []any{"/opt/b", "./.claude"}},
	} {
		t.Run(name, func(t *testing.T) {
			isolate(t, "")

			if _, err := ParseKeys("config.toml", values); err == nil {
				t.Error("ParseKeys accepted a relative account")
			}
		})
	}
}

func TestParseKeysReadsTheValuesAsLoadReadsTheFile(t *testing.T) {
	home := isolate(t, "/opt/other")
	values := decoded(t, "claude_config_dir = \"~/.claude\"\nclaude_fallback_config_dirs = [\"~/.claude-work\", \"/opt/b/\"]\nteams = [\"o/t\"]\n")

	cfg, err := ParseKeys("config.toml", values)

	if err != nil {
		t.Fatalf("ParseKeys: %v", err)
	}
	if want := []string{"", filepath.Join(home, ".claude-work"), "/opt/b/"}; !slices.Equal(cfg.ClaudeAccounts(), want) {
		t.Errorf("accounts = %q, want %q", cfg.ClaudeAccounts(), want)
	}
	if !slices.Equal(cfg.Teams, []string{"o/t"}) {
		t.Errorf("teams = %q, want [o/t]", cfg.Teams)
	}
}

func TestParseKeysNamesThePathInItsError(t *testing.T) {
	isolate(t, "")

	_, err := ParseKeys("/srv/docket/config.toml", map[string]any{"claude_config_dir": "relative"})

	if err == nil || !strings.Contains(err.Error(), "/srv/docket/config.toml") {
		t.Errorf("error = %v, want it to name the file", err)
	}
}

// toml decodes a key into a field without regard to case, so Load reads
// CLAUDE_CONFIG_DIR in config.toml as claude_config_dir.
func TestReadRotationMatchesAKeyInAnyCase(t *testing.T) {
	rot, err := ReadRotation(map[string]any{"CLAUDE_CONFIG_DIR": "/a", "Claude_Fallback_Config_Dirs": []any{"/b"}})
	if err != nil {
		t.Fatal(err)
	}
	if rot.Head != "/a" || !slices.Equal(rot.Fallbacks, []string{"/b"}) {
		t.Errorf("ReadRotation = %+v, want /a then /b", rot)
	}
}

func TestReadRotationRefusesAKeySetTwiceInDifferentCase(t *testing.T) {
	if _, err := ReadRotation(map[string]any{"claude_config_dir": "/a", "CLAUDE_CONFIG_DIR": "/b"}); err == nil {
		t.Error("ReadRotation picked one of two spellings of claude_config_dir")
	}
}

func TestSetRotationReplacesTheKeysInWhateverCaseTheFileHad(t *testing.T) {
	values := map[string]any{"CLAUDE_CONFIG_DIR": "/a", "Claude_Fallback_Config_Dirs": []any{"/b"}, "teams": []any{"x"}}

	SetRotation(values, "/b", []string{"/a"})

	want := map[string]any{KeyClaudeConfigDir: "/b", KeyClaudeFallbackConfigDirs: []string{"/a"}, "teams": []any{"x"}}
	if len(values) != len(want) || values[KeyClaudeConfigDir] != "/b" || !slices.Equal(values[KeyClaudeFallbackConfigDirs].([]string), []string{"/a"}) {
		t.Errorf("values = %v, want %v", values, want)
	}
}

func TestResolveAccountQuotesADirWithASpaceInItsSignInHint(t *testing.T) {
	home, accounts := resolveFixture(t)

	_, _, err := ResolveAccount("/tmp/Claude Work", accounts, filepath.Join(home, ".claude"), nil, signedInOnly())

	if err == nil || !strings.Contains(err.Error(), "CLAUDE_CONFIG_DIR='/tmp/Claude Work' claude") {
		t.Errorf("error = %v, want a hint the shell can run", err)
	}
}

func TestReadRotationReadsWhatSetRotationWrote(t *testing.T) {
	values := map[string]any{}
	SetRotation(values, "/b", []string{"/a"})

	rot, err := ReadRotation(values)

	if err != nil || rot.Head != "/b" || !slices.Equal(rot.Fallbacks, []string{"/a"}) {
		t.Errorf("ReadRotation = %+v, %v, want /b then /a", rot, err)
	}
}

func TestResolveAccountRefusesATildePathItDoesNotExpand(t *testing.T) {
	home, accounts := resolveFixture(t)

	_, _, err := ResolveAccount("~person/claude", accounts, filepath.Join(home, ".claude"), nil, signedInAll)

	if err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Errorf("error = %v, want a refusal of a path that is not absolute", err)
	}
}
