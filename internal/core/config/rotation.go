package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/haacked/docket/internal/core/account"
)

// The keys that hold the claude account rotation.
const (
	KeyClaudeConfigDir          = "claude_config_dir"
	KeyClaudeFallbackConfigDirs = "claude_fallback_config_dirs"
)

// Spelled is one account of the rotation. Raw is the string config.toml or
// CLAUDE_CONFIG_DIR gives for it. Dir is the CLAUDE_CONFIG_DIR docket runs claude
// under, and it is "" for claude's default account. claude derives the login it looks up
// from Dir's exact string, so a rewrite of config.toml copies Raw and never
// cleans it.
type Spelled struct {
	Raw string
	Dir string
}

// HeadSource says what names the head of the rotation.
type HeadSource int

const (
	// HeadFile is claude_config_dir in config.toml.
	HeadFile HeadSource = iota
	// HeadEnvironment is the CLAUDE_CONFIG_DIR docket inherited, which counts
	// only while config.toml sets no claude_config_dir.
	HeadEnvironment
	// HeadClaudeDefault is claude's default account, which heads the rotation
	// when neither of the others names an account.
	HeadClaudeDefault
)

// FileRotation is the rotation as config.toml spells it, with no default
// filled in. An empty Head and a missing claude_config_dir read the same,
// because Load treats them the same.
type FileRotation struct {
	Head      string
	Fallbacks []string
}

// lookup finds the value of the key that matches name without regard to case.
// It refuses two such keys, because the file would then set the field twice.
func lookup(values map[string]any, name string) (any, bool, error) {
	keys := matching(values, name)
	switch len(keys) {
	case 0:
		return nil, false, nil
	case 1:
		return values[keys[0]], true, nil
	}
	return nil, false, fmt.Errorf("config.toml sets %s more than once, as %s; keep one", name, strings.Join(keys, " and "))
}

func matching(values map[string]any, name string) []string {
	var keys []string
	for key := range values {
		if strings.EqualFold(key, name) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return keys
}

// SetRotation writes head and fallbacks into the keys of a config.toml. It
// replaces each key in whatever case the file spelled it, and it drops the
// fallbacks key when fallbacks is empty.
func SetRotation(values map[string]any, head string, fallbacks []string) {
	for _, name := range []string{KeyClaudeConfigDir, KeyClaudeFallbackConfigDirs} {
		for _, key := range matching(values, name) {
			delete(values, key)
		}
	}
	values[KeyClaudeConfigDir] = head
	if len(fallbacks) > 0 {
		values[KeyClaudeFallbackConfigDirs] = fallbacks
	}
}

// ReadRotation reads the rotation from the keys of a config.toml. It matches a
// key without regard to case, as Load does.
func ReadRotation(values map[string]any) (FileRotation, error) {
	var rot FileRotation
	head, ok, err := lookup(values, KeyClaudeConfigDir)
	if err != nil {
		return rot, err
	}
	if ok {
		if rot.Head, ok = head.(string); !ok {
			return rot, fmt.Errorf("%s is %v, want a string", KeyClaudeConfigDir, head)
		}
	}
	fallbacks, ok, err := lookup(values, KeyClaudeFallbackConfigDirs)
	if err != nil || !ok {
		return rot, err
	}
	if dirs, ok := fallbacks.([]string); ok {
		rot.Fallbacks = slices.Clone(dirs)
		return rot, nil
	}
	list, ok := fallbacks.([]any)
	if !ok {
		return rot, fmt.Errorf("%s is %v, want a list of strings", KeyClaudeFallbackConfigDirs, fallbacks)
	}
	for _, item := range list {
		dir, ok := item.(string)
		if !ok {
			return rot, fmt.Errorf("%s holds %v, want a string", KeyClaudeFallbackConfigDirs, item)
		}
		rot.Fallbacks = append(rot.Fallbacks, dir)
	}
	return rot, nil
}

// Accounts are the accounts of the rotation in order, each once, the way Load
// and ClaudeAccounts read them. inherited is CLAUDE_CONFIG_DIR as docket
// inherited it, and defaultDir is ClaudeDefaultDir.
func (r FileRotation) Accounts(inherited, defaultDir string) ([]Spelled, HeadSource) {
	head, source := r.head(inherited, defaultDir)
	accounts := []Spelled{head}
	for _, raw := range r.Fallbacks {
		dir := accountDir(raw, defaultDir)
		if !slices.ContainsFunc(accounts, func(a Spelled) bool { return a.Dir == dir }) {
			accounts = append(accounts, Spelled{Raw: raw, Dir: dir})
		}
	}
	return accounts, source
}

// head is the first account of the rotation and what names it.
func (r FileRotation) head(inherited, defaultDir string) (Spelled, HeadSource) {
	switch {
	case r.Head != "":
		return Spelled{Raw: r.Head, Dir: accountDir(r.Head, defaultDir)}, HeadFile
	case inherited != "":
		return Spelled{Raw: inherited, Dir: ExpandHome(inherited)}, HeadEnvironment
	}
	return Spelled{}, HeadClaudeDefault
}

// Promote puts target at the head of accounts and keeps the others in their
// order.
func Promote(accounts []Spelled, target Spelled) []Spelled {
	promoted := []Spelled{target}
	for _, a := range accounts {
		if a.Dir != target.Dir {
			promoted = append(promoted, a)
		}
	}
	return promoted
}

// RotationKeys are the values of claude_config_dir and
// claude_fallback_config_dirs that give accounts in order. claude's default
// account is written as DefaultClaudeConfigDir, because an empty
// claude_config_dir would hand the head to CLAUDE_CONFIG_DIR.
func RotationKeys(accounts []Spelled) (head string, fallbacks []string) {
	raw := func(a Spelled) string {
		if a.Raw == "" {
			return DefaultClaudeConfigDir
		}
		return a.Raw
	}
	for _, a := range accounts[1:] {
		fallbacks = append(fallbacks, raw(a))
	}
	return raw(accounts[0]), fallbacks
}

// ResolveAccount finds the account name refers to. name is account.DefaultName,
// a path that starts with / or ~, or the email an account in accounts is
// signed in as. emails maps each account's Dir to that email. A path or
// account.DefaultName that names no account in accounts resolves only when
// signedIn reports that claude has a login there. added is then true.
func ResolveAccount(name string, accounts []Spelled, defaultDir string, emails map[string]string, signedIn func(dir string) bool) (target Spelled, added bool, err error) {
	var want Spelled
	switch {
	case name == account.DefaultName:
		want = Spelled{}
	case strings.HasPrefix(name, "/") || strings.HasPrefix(name, "~"):
		want = Spelled{Raw: name, Dir: accountDir(name, defaultDir)}
	default:
		return byEmail(name, accounts, emails)
	}
	if want.Dir != "" && !filepath.IsAbs(want.Dir) {
		return Spelled{}, false, fmt.Errorf("%s is not an absolute path; docket expands only ~ and ~/ to your home directory", name)
	}
	if i := slices.IndexFunc(accounts, func(a Spelled) bool { return a.Dir == want.Dir }); i >= 0 {
		return accounts[i], false, nil
	}
	// claude reads /x and /x/ as two logins, so a near miss is a typo rather
	// than a new account.
	for _, a := range accounts {
		if a.Dir != "" && filepath.Clean(a.Dir) == filepath.Clean(want.Dir) {
			return Spelled{}, false, fmt.Errorf("%s is not spelled the way the rotation spells %s; claude reads the two as different logins, so give %s", name, a.Raw, a.Raw)
		}
	}
	if !signedIn(want.Dir) {
		// docket runs claude under Dir, the exact string claude keys the login on.
		how := "CLAUDE_CONFIG_DIR=" + shellQuote(want.Dir) + " claude"
		if want.Dir == "" {
			how = "claude with CLAUDE_CONFIG_DIR unset"
		}
		return Spelled{}, false, fmt.Errorf("%s is not in the rotation, and docket found no claude login with credentials for that exact spelling; sign it in with %s and /login first, or name one of %s", name, how, listAccounts(accounts, emails))
	}
	return want, true, nil
}

func byEmail(name string, accounts []Spelled, emails map[string]string) (Spelled, bool, error) {
	var found []Spelled
	for _, a := range accounts {
		if email := emails[a.Dir]; email != "" && strings.EqualFold(email, name) {
			found = append(found, a)
		}
	}
	switch len(found) {
	case 1:
		return found[0], false, nil
	case 0:
		return Spelled{}, false, fmt.Errorf("no account in the rotation is %q; name one of %s, or give a config dir that starts with / or ~", name, listAccounts(accounts, emails))
	}
	dirs := make([]string, 0, len(found))
	for _, a := range found {
		dirs = append(dirs, displayDir(a))
	}
	return Spelled{}, false, fmt.Errorf("%s is signed in to more than one account in the rotation (%s); name the config dir instead", name, strings.Join(dirs, ", "))
}

func displayDir(a Spelled) string {
	if a.Dir == "" {
		return account.DefaultName
	}
	return a.Raw
}

func listAccounts(accounts []Spelled, emails map[string]string) string {
	names := make([]string, 0, len(accounts))
	for _, a := range accounts {
		name := displayDir(a)
		if email := emails[a.Dir]; email != "" {
			name += " (" + email + ")"
		}
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

// CheckSpellings refuses accounts when config.toml would read one of them back
// as another login than its Dir. The one spelling that does is an inherited
// CLAUDE_CONFIG_DIR that names claude's own directory. claude reads a set
// variable as a login of its own. config.toml reads any spelling of that
// directory as the default login with the variable unset.
func CheckSpellings(accounts []Spelled, defaultDir string) error {
	head, fallbacks := RotationKeys(accounts)
	for i, written := range append([]string{head}, fallbacks...) {
		if accountDir(written, defaultDir) != accounts[i].Dir {
			return fmt.Errorf("config.toml would read %s as a different claude login, because claude reads CLAUDE_CONFIG_DIR set to its own directory as a login of its own; unset CLAUDE_CONFIG_DIR, or set claude_config_dir in config.toml, and try again", written)
		}
	}
	return nil
}

// shellQuote quotes s for a POSIX shell when it holds a character the shell
// would read.
func shellQuote(s string) string {
	if !strings.ContainsAny(s, " \t\n'\"\\$`;&|<>()*?[]#~!{}") {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
