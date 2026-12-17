// Package config locates docket's own directory and reads config.toml.
package config

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// DefaultReviewCodeDir is where review-code's install.sh puts the skill. It is a
// default, not a constant docket depends on.
const DefaultReviewCodeDir = "~/.agents/skills/review-code"

// DefaultCodexSessionsDir is where codex records a session. docket reads it to
// recover the id of a session it just ran, because interactive codex takes no
// session id on the command line.
const DefaultCodexSessionsDir = "~/.codex/sessions"

// DefaultClaudeConfigDir is where claude keeps its login, its conversations,
// and its background jobs when CLAUDE_CONFIG_DIR is unset.
const DefaultClaudeConfigDir = "~/.claude"

// EngineClaude is the engine docket uses when config.toml names none.
const EngineClaude = "claude"

// UsesClaudeAccount reports whether a review under engine runs under the
// claude account the rotation picks. Only claude has those accounts. A codex
// record still carries claude_config_dir, which nothing reads.
func UsesClaudeAccount(engine string) bool {
	return engine == EngineClaude
}

// The values of default_run. The new review screen starts a review where
// default_run says, unless the engine has no background mode.
const (
	RunBackground = "background"
	RunTerminal   = "terminal"
)

// Config is config.toml.
type Config struct {
	ReviewCodeDir    string `toml:"review_code_dir"`
	CodexSessionsDir string `toml:"codex_sessions_dir"`
	// ClaudeConfigDir is the CLAUDE_CONFIG_DIR a new review runs claude under.
	// The variable picks the account. Empty means claude's own default. docket then
	// unsets the variable rather than setting it to DefaultClaudeConfigDir,
	// because claude looks up a different keychain entry whenever it is set. Load
	// therefore turns ~/.claude in the file into "". It keeps a CLAUDE_CONFIG_DIR
	// that docket inherited as given, because claude reads that value as given.
	ClaudeConfigDir string `toml:"claude_config_dir"`
	// ClaudeFallbackConfigDirs are the accounts a new review runs under while
	// every account before it is over a usage limit, in the order docket tries
	// them. Load turns ~/.claude into "" here too.
	ClaudeFallbackConfigDirs []string `toml:"claude_fallback_config_dirs"`
	// ClaudeHeadSource says what names ClaudeConfigDir. Load fills it in. The
	// file never sets it.
	ClaudeHeadSource HeadSource `toml:"-"`
	// ClaudeDefaultDir is DefaultClaudeConfigDir with the tilde expanded. Load
	// fills it in. The file never sets it.
	ClaudeDefaultDir string `toml:"-"`
	// ReviewCodeWorktreeDir is $REVIEW_CODE_WORKTREE_DIR as docket inherited it,
	// or empty when it is unset. review-code keeps its worktrees there when it is
	// set. Load fills it in. The file never sets it.
	ReviewCodeWorktreeDir string `toml:"-"`
	// ReviewCodeReviewDir is $REVIEW_CODE_REVIEW_DIR as docket inherited it, or
	// empty when it is unset. review-code writes its notes there when it is set.
	// Load fills it in. The file never sets it.
	ReviewCodeReviewDir string `toml:"-"`
	DefaultEngine       string `toml:"default_engine"`
	DefaultRun          string `toml:"default_run"`
	GitHubUser          string `toml:"github_user"`
	DefaultRepo         string `toml:"default_repo"`
	// Teams are the "org/team" slugs whose review requests the requests screen
	// lists alongside the ones that name the user. The teams screen writes it.
	Teams []string `toml:"teams"`
	// Effort is the [effort] table. docket reads it and never writes it.
	Effort Effort `toml:"effort"`
}

// EffortLevels are the values claude's --effort accepts, lowest first.
var EffortLevels = []string{"low", "medium", "high", "xhigh", "max"}

// Effort is the --effort level each kind of claude session runs at. An empty
// level passes no flag, so claude reads the user's own settings.
type Effort struct {
	// Review is the level for a review of someone else's pull request.
	Review string `toml:"review"`
	// OwnPR is the level for a review of your own pull request. Empty means
	// Review.
	OwnPR string `toml:"own_pr"`
	// Ask is the level for a question-and-answer session about a review's notes.
	// It does not fall back to Review.
	Ask string `toml:"ask"`
}

// ForReview is the level a review runs at. A non-empty override wins over the
// table.
func (e Effort) ForReview(ownPR bool, override string) string {
	if override != "" {
		return override
	}
	if ownPR {
		return cmp.Or(e.OwnPR, e.Review)
	}
	return e.Review
}

// CheckEffort refuses a level claude's --effort does not accept. An empty level
// is allowed and passes no flag.
func CheckEffort(level string) error {
	if level == "" || slices.Contains(EffortLevels, level) {
		return nil
	}
	return fmt.Errorf("effort %q is not one of %s", level, strings.Join(EffortLevels, ", "))
}

// Paths are the files and directories under DOCKET_HOME.
type Paths struct {
	Home    string
	Index   string
	Lock    string
	Clones  string
	Scratch string
	Config  string
	// Limits is the log of the usage limits claude reported. The rotation reads
	// it to pick the account for a new review.
	Limits string
}

// NewPaths resolves DOCKET_HOME, falling back to ~/.docket.
func NewPaths(home string) (Paths, error) {
	home = cmp.Or(home, os.Getenv("DOCKET_HOME"))
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return Paths{}, fmt.Errorf("no home directory: %w", err)
		}
		home = filepath.Join(userHome, ".docket")
	}
	home = ExpandHome(home)
	// The index stores these paths, so a relative home would resolve against
	// whatever directory docket happened to start in.
	abs, err := filepath.Abs(home)
	if err != nil {
		return Paths{}, fmt.Errorf("resolve %s: %w", home, err)
	}
	home = abs
	return Paths{
		Home:    home,
		Index:   filepath.Join(home, "index.jsonl"),
		Lock:    filepath.Join(home, "index.lock"),
		Clones:  filepath.Join(home, "clones"),
		Scratch: filepath.Join(home, "scratch"),
		Config:  filepath.Join(home, "config.toml"),
		Limits:  filepath.Join(home, "limits.jsonl"),
	}, nil
}

// EnsureDirs creates the directories docket writes to.
func (p Paths) EnsureDirs() error {
	for _, dir := range []string{p.Home, p.Clones, p.Scratch} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	return nil
}

// ClaudeJobsDir is where claude's background service keeps a status file for
// each background session run under configDir. An empty configDir is claude's
// default account. The result is "" for that account on a Config that Load did
// not fill in.
func (c Config) ClaudeJobsDir(configDir string) string {
	return c.claudeDir(configDir, "jobs")
}

// ClaudeProjectsDir is where claude keeps the transcript of each session run
// under configDir, in a directory named for the session's working directory.
func (c Config) ClaudeProjectsDir(configDir string) string {
	return c.claudeDir(configDir, "projects")
}

// ClaudeLoginFile is the .claude.json where claude keeps the login of
// configDir. claude keeps the default account's in ~/.claude.json, beside
// ~/.claude rather than inside it.
func (c Config) ClaudeLoginFile(configDir string) string {
	if configDir != "" {
		return filepath.Join(configDir, ".claude.json")
	}
	if c.ClaudeDefaultDir == "" {
		return ""
	}
	return c.ClaudeDefaultDir + ".json"
}

// ClaudeCredentialsFile is the .credentials.json where claude keeps the OAuth
// token of configDir when it does not keep it in the keychain.
func (c Config) ClaudeCredentialsFile(configDir string) string {
	return c.claudeDir(configDir, ".credentials.json")
}

func (c Config) claudeDir(configDir, name string) string {
	dir := cmp.Or(configDir, c.ClaudeDefaultDir)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, name)
}

// ClaudeAccounts are the accounts new claude sessions run under, in priority
// order: ClaudeConfigDir first, then each fallback, each account once.
func (c Config) ClaudeAccounts() []string {
	accounts := []string{c.ClaudeConfigDir}
	for _, dir := range c.ClaudeFallbackConfigDirs {
		if !slices.Contains(accounts, dir) {
			accounts = append(accounts, dir)
		}
	}
	return accounts
}

// CloneDir is where a tier-2 clone of one pull request lives.
func (p Paths) CloneDir(org, repo string, number int) string {
	return filepath.Join(p.Clones, org, repo, fmt.Sprintf("pr-%d", number))
}

// Load reads config.toml and fills in defaults. A missing file is not an error.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return defaults(), fmt.Errorf("read %s: %w", path, err)
	}
	return Parse(path, data)
}

// Parse is Load for the contents of the file at path, which it names in its
// errors. Empty data reads as a file that sets no key.
func Parse(path string, data []byte) (Config, error) {
	cfg := defaults()
	var values map[string]any
	if err := toml.Unmarshal(data, &values); err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := checkKeyCase(path, values); err != nil {
		return cfg, err
	}
	md, err := toml.Decode(string(data), &cfg)
	if err != nil {
		return cfg, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := checkEffortKeys(path, md.Undecoded()); err != nil {
		return cfg, err
	}
	// This runs right after decoding, before expand fills in a default.
	// Decoding leaves an omitted key at the literal's default, so it always
	// passes here. An explicit empty string overwrites that default, so it
	// fails here.
	if cfg.DefaultRun != RunBackground && cfg.DefaultRun != RunTerminal {
		return cfg, fmt.Errorf("%s: default_run is %q, want %q or %q", path, cfg.DefaultRun, RunBackground, RunTerminal)
	}
	if err := checkEffort(path, cfg.Effort); err != nil {
		return cfg, err
	}
	return checkDirs(path, expand(cfg))
}

// checkKeyCase refuses a docket key that values sets more than once. toml
// matches a key to a field through strings.EqualFold, in the order Go iterates
// the map, so such a file would set the field to either value. Keys that name
// no field are left alone, because the decoder ignores them.
func checkKeyCase(path string, values map[string]any) error {
	twice := setTwice(values, fileKeys)
	for _, key := range matching(values, "effort") {
		if table, ok := values[key].(map[string]any); ok {
			twice = append(twice, setTwice(table, effortKeys)...)
		}
	}
	if len(twice) == 0 {
		return nil
	}
	return fmt.Errorf("%s sets a key more than once in different case (%s); keep one spelling", path, strings.Join(twice, "; "))
}

// checkEffortKeys refuses a key in the [effort] table that names no field of
// Effort. TOML puts every key below a table header into that table, so a
// top-level key such as teams written below [effort] would otherwise be dropped
// without an error. A dotted key such as own.pr is a key of a table inside
// [effort], so the check covers every depth. It ignores a top-level key that
// names no field.
func checkEffortKeys(path string, undecoded []toml.Key) error {
	var unknown []string
	for _, key := range undecoded {
		if len(key) >= 2 && strings.EqualFold(key[0], "effort") {
			unknown = append(unknown, key.String())
		}
	}
	if len(unknown) == 0 {
		return nil
	}
	slices.Sort(unknown)
	return fmt.Errorf("%s: %s is not an [effort] key (want %s); a top-level key belongs above the [effort] table", path, strings.Join(unknown, ", "), strings.Join(effortKeys, ", "))
}

// checkEffort refuses an [effort] level that claude would reject when the
// session launches.
func checkEffort(path string, e Effort) error {
	v := reflect.ValueOf(e)
	for i := range v.NumField() {
		if err := CheckEffort(v.Field(i).String()); err != nil {
			return fmt.Errorf("%s: effort.%s: %w", path, tomlKey(v.Type().Field(i)), err)
		}
	}
	return nil
}

// setTwice lists each of fields that values sets more than once in different
// case.
func setTwice(values map[string]any, fields []string) []string {
	var twice []string
	for _, field := range fields {
		if keys := matching(values, field); len(keys) > 1 {
			twice = append(twice, strings.Join(keys, " and "))
		}
	}
	return twice
}

func defaults() Config {
	return Config{
		ReviewCodeDir:    DefaultReviewCodeDir,
		CodexSessionsDir: DefaultCodexSessionsDir,
		DefaultEngine:    EngineClaude,
		DefaultRun:       RunBackground,
	}
}

// checkDirs refuses the directories docket and the agents would resolve
// differently.
func checkDirs(path string, cfg Config) (Config, error) {
	if err := checkReviewCodeDirs(path, cfg); err != nil {
		return cfg, err
	}
	return checkClaudeConfigDir(path, cfg)
}

// checkReviewCodeDirs refuses a review-code override that is not absolute.
// docket resolves a relative one from its own directory. review-code inherits
// the variable and runs from the review's directory. It would therefore keep
// its worktrees in a directory docket did not grant codex. It would also write
// its notes where docket never looks. A value that starts with ~ is relative to
// review-code, because bash does not expand a tilde in a variable's value.
func checkReviewCodeDirs(path string, cfg Config) error {
	for name, dir := range map[string]string{
		"REVIEW_CODE_WORKTREE_DIR": cfg.ReviewCodeWorktreeDir,
		"REVIEW_CODE_REVIEW_DIR":   cfg.ReviewCodeReviewDir,
	} {
		if dir != "" && !filepath.IsAbs(dir) {
			return fmt.Errorf("%s: %s is %q, which is not an absolute path; review-code reads it as given, so give a full path", path, name, dir)
		}
	}
	return nil
}

// checkClaudeConfigDir refuses a relative claude config dir. docket runs some
// claude commands in the review's directory and others in its own, so a
// relative dir would name a different account for each.
func checkClaudeConfigDir(path string, cfg Config) (Config, error) {
	if cfg.ClaudeConfigDir != "" && !filepath.IsAbs(cfg.ClaudeConfigDir) {
		return cfg, fmt.Errorf("%s: the claude config dir %q from claude_config_dir or CLAUDE_CONFIG_DIR is relative; give an absolute path or one that starts with ~", path, cfg.ClaudeConfigDir)
	}
	for _, dir := range cfg.ClaudeFallbackConfigDirs {
		if dir != "" && !filepath.IsAbs(dir) {
			return cfg, fmt.Errorf("%s: claude_fallback_config_dirs names %q, which is relative; give an absolute path or one that starts with ~", path, dir)
		}
	}
	return cfg, nil
}

// expand fills in the defaults a config.toml left out and resolves the ~ in
// every path, so nothing downstream has to.
func expand(cfg Config) Config {
	cfg.ReviewCodeDir = ExpandHome(cmp.Or(cfg.ReviewCodeDir, DefaultReviewCodeDir))
	cfg.CodexSessionsDir = ExpandHome(cmp.Or(cfg.CodexSessionsDir, DefaultCodexSessionsDir))
	cfg.ClaudeDefaultDir = ExpandHome(DefaultClaudeConfigDir)
	head, source := FileRotation{Head: cfg.ClaudeConfigDir}.head(os.Getenv("CLAUDE_CONFIG_DIR"), cfg.ClaudeDefaultDir)
	cfg.ClaudeConfigDir, cfg.ClaudeHeadSource = head.Dir, source
	fallbacks := make([]string, 0, len(cfg.ClaudeFallbackConfigDirs))
	for _, dir := range cfg.ClaudeFallbackConfigDirs {
		fallbacks = append(fallbacks, accountDir(dir, cfg.ClaudeDefaultDir))
	}
	cfg.ClaudeFallbackConfigDirs = fallbacks
	// review-code reads these from its own environment. bash does not expand a
	// tilde in a variable's value, so docket does not expand one either.
	cfg.ReviewCodeWorktreeDir = os.Getenv("REVIEW_CODE_WORKTREE_DIR")
	cfg.ReviewCodeReviewDir = os.Getenv("REVIEW_CODE_REVIEW_DIR")
	cfg.DefaultEngine = cmp.Or(cfg.DefaultEngine, EngineClaude)
	cfg.DefaultRun = cmp.Or(cfg.DefaultRun, RunBackground)
	return cfg
}

// accountDir resolves the ~ in an account that config.toml names and keeps the
// rest as written, because claude derives the login it looks up from the exact
// string. Any spelling of claude's own directory becomes "", which runs the
// default account with CLAUDE_CONFIG_DIR unset. Setting the variable to that
// directory would look up a login that does not exist.
func accountDir(dir, defaultDir string) string {
	dir = ExpandHome(dir)
	if filepath.Clean(dir) == defaultDir {
		return ""
	}
	return dir
}

// Reloaded is c with the keys a running docket reloads taken from fresh, which
// is config.toml read again. Those keys are claude_config_dir,
// claude_fallback_config_dirs, teams, github_user, default_repo, and the
// [effort] table. Every other field keeps its value from startup.
// review_code_dir and codex_sessions_dir locate the notes, worktrees, and
// sessions of open records. --engine overrides default_engine after Load. The
// new review screen reads default_run only when docket starts.
func (c Config) Reloaded(fresh Config) Config {
	c.ClaudeConfigDir = fresh.ClaudeConfigDir
	c.ClaudeHeadSource = fresh.ClaudeHeadSource
	c.ClaudeFallbackConfigDirs = fresh.ClaudeFallbackConfigDirs
	c.Teams = fresh.Teams
	c.GitHubUser = fresh.GitHubUser
	c.DefaultRepo = fresh.DefaultRepo
	c.Effort = fresh.Effort
	return c
}

// SaveKey sets one key in config.toml and keeps every other key as the file has
// it. A default the file leaves out stays out of it. An edit to another key made
// while docket runs survives. The rewrite drops the file's comments.
func SaveKey(path, key string, value any) error {
	return UpdateKeys(path, func(values map[string]any) (bool, error) {
		if slices.Contains(fileKeys, key) {
			deleteKey(values, key)
		}
		values[key] = value
		return true, nil
	})
}

// fileKeys are the keys of config.toml that set a field of Config. effortKeys
// are the keys of its [effort] table.
var (
	fileKeys   = tomlKeys(reflect.TypeFor[Config]())
	effortKeys = tomlKeys(reflect.TypeFor[Effort]())
)

func tomlKeys(t reflect.Type) []string {
	var keys []string
	for i := range t.NumField() {
		if key := tomlKey(t.Field(i)); key != "" {
			keys = append(keys, key)
		}
	}
	return keys
}

// tomlKey is the config.toml key of f, or "" when f has none.
func tomlKey(f reflect.StructField) string {
	key, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
	if key == "-" {
		return ""
	}
	return key
}

// deleteKey removes every key of values that matches name without regard to
// case.
func deleteKey(values map[string]any, name string) {
	for _, key := range matching(values, name) {
		delete(values, key)
	}
}

// UpdateKeys reads config.toml as written and passes its keys to change, which
// edits them in place. When change returns true, UpdateKeys writes the keys
// back in one rename, so a reader sees every change or none of them. It writes
// nothing when change returns false or an error.
//
// A symlinked config.toml stays a symlink, because the rename replaces the file
// it points to. UpdateKeys holds an exclusive lock on the file's directory from
// the read to the rename, so two docket processes that update keys at once do
// not drop each other's change.
func UpdateKeys(path string, change func(values map[string]any) (bool, error)) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(path)
		if err != nil {
			return fmt.Errorf("%s is a symlink docket cannot follow: %w", path, err)
		}
		path = target
	}
	unlock, err := lockConfig(path)
	if err != nil {
		return err
	}
	defer unlock()
	values, err := readValues(path)
	if err != nil {
		return err
	}
	ok, err := change(values)
	if err != nil || !ok {
		return err
	}
	if err := checkKeyCase(path, values); err != nil {
		return err
	}
	return write(path, values)
}

// readValues reads config.toml as written, with no default filled in. A missing
// file holds no key.
func readValues(path string) (map[string]any, error) {
	values := map[string]any{}
	data, err := os.ReadFile(path)
	switch {
	case err == nil:
		if err := toml.Unmarshal(data, &values); err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		if err := checkKeyCase(path, values); err != nil {
			return nil, err
		}
	case !os.IsNotExist(err):
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	return values, nil
}

// ParseKeys is Parse for the keys of a config.toml, such as the ones UpdateKeys
// is about to write.
func ParseKeys(path string, values map[string]any) (Config, error) {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(values); err != nil {
		return defaults(), fmt.Errorf("encode config: %w", err)
	}
	return Parse(path, buf.Bytes())
}

// write replaces config.toml through a temporary file and a rename. A reader
// never sees half a file.
func write(path string, v map[string]any) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".config.toml.*")
	if err != nil {
		return fmt.Errorf("create temp config: %w", err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)

	if err := toml.NewEncoder(f).Encode(v); err != nil {
		f.Close()
		return fmt.Errorf("encode config: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temp config: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return nil
}

// RunsInBackground reports whether the new review screen starts a review in the
// background. It reads an empty DefaultRun as RunBackground, which is the value
// expand fills in.
func (c Config) RunsInBackground() bool {
	return c.DefaultRun != RunTerminal
}

// ReposConfPath is review-code's repos.conf.
func (c Config) ReposConfPath() string {
	return filepath.Join(c.ReviewCodeDir, "repos.conf")
}

// The directories review-code keeps. Each defaults to a directory under its
// installed skill. ReviewsDir and WorktreesDir follow review-code's environment
// overrides.
func (c Config) ReviewsDir() string {
	return cmp.Or(c.ReviewCodeReviewDir, filepath.Join(c.ReviewCodeDir, ".reviews"))
}
func (c Config) WorktreesDir() string {
	return cmp.Or(c.ReviewCodeWorktreeDir, filepath.Join(c.ReviewCodeDir, ".worktrees"))
}
func (c Config) SessionsDir() string { return filepath.Join(c.ReviewCodeDir, ".sessions") }

// AgentDirs are the directories an agent has to be able to write to, beyond the
// one it runs in. review-code keeps its notes, worktrees, and session state
// outside the working root, and codex sandboxes writes to that root.
func (c Config) AgentDirs() []string {
	return []string{c.SessionsDir(), c.WorktreesDir(), c.ReviewsDir()}
}

// NotesPath is where review-code writes the review for a pull request.
func (c Config) NotesPath(org, repo string, number int) string {
	return filepath.Join(c.ReviewsDir(), org, repo, fmt.Sprintf("pr-%d.md", number))
}

// WorktreeDir is where review-code provisions its tier-1 worktree. docket
// reports it and never deletes it. review-code lowercases the org and the repo
// when it builds this path, so docket does too: a mixed-case ref otherwise names
// a directory that is not there on a case-sensitive filesystem.
func (c Config) WorktreeDir(org, repo string, number int) string {
	return filepath.Join(c.WorktreesDir(), strings.ToLower(org), strings.ToLower(repo), fmt.Sprintf("pr-%d", number))
}

// ExpandHome turns a leading ~ into the home directory.
func ExpandHome(path string) string {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, strings.TrimPrefix(strings.TrimPrefix(path, "~"), "/"))
}
