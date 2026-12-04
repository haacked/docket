package session

import (
	"context"
	"os"
	"slices"
	"time"

	"github.com/haacked/docket/internal/core/account"
	"github.com/haacked/docket/internal/core/config"
)

// Rotation is the claude account rotation as docket reads it now.
type Rotation struct {
	// Source says what names the head, Accounts[0].
	Source   config.HeadSource
	Accounts []AccountStatus
	// Next is the account a new review runs under.
	Next account.Choice
}

// AccountStatus is one account of the rotation.
type AccountStatus struct {
	Dir string
	// Label is who the account is signed in as, or "" when docket cannot read
	// it.
	Label string
	// Until is when the account's usage limit resets, or zero when no limit is
	// in force.
	Until time.Time
}

// Rotation reports the accounts of the rotation in order, the limit in force on
// each, and the account the next review runs under. It picks that account the
// way NextAccount does, reading an account's usage before a recorded limit makes
// the pick pass over it. It writes nothing.
func (s *Service) Rotation(ctx context.Context) (Rotation, error) {
	limits, err := account.Load(s.Paths.Limits)
	if err != nil {
		return Rotation{}, err
	}
	cfg := s.Config()
	accounts := cfg.ClaudeAccounts()
	next, resets := s.rotate(ctx, accounts, limits)
	names := s.AccountNames()
	rot := Rotation{Source: cfg.ClaudeHeadSource, Next: next}
	for _, dir := range accounts {
		rot.Accounts = append(rot.Accounts, AccountStatus{Dir: dir, Label: names[dir], Until: resets[dir]})
	}
	return rot, nil
}

// AccountUse is what docket account use did, or would do.
type AccountUse struct {
	Target config.Spelled
	// Added is true when Target was not in the rotation before.
	Added bool
	// Unchanged is true when config.toml already named Target as the default.
	// Nothing is written then.
	Unchanged bool
	// Pinned is true when config.toml named no default before, so
	// CLAUDE_CONFIG_DIR or claude's default login picked it.
	Pinned bool
	// Head and Fallbacks are the values of claude_config_dir and
	// claude_fallback_config_dirs as written.
	Head      string
	Fallbacks []string
}

// UseAccount makes the account name refers to the head of the rotation, so new
// reviews run under it while it is under its usage limits. The other accounts
// keep their order after it. It rewrites claude_config_dir and
// claude_fallback_config_dirs in one rename, so a docket that reloads the file
// never reads half the change.
func (s *Service) UseAccount(ctx context.Context, name string) (AccountUse, error) {
	return s.useAccount(ctx, name, true)
}

// ExplainUseAccount is UseAccount for a dry run. It writes nothing.
func (s *Service) ExplainUseAccount(ctx context.Context, name string) (AccountUse, error) {
	return s.useAccount(ctx, name, false)
}

func (s *Service) useAccount(ctx context.Context, name string, apply bool) (AccountUse, error) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	cfg := s.Cfg
	var use AccountUse
	var fresh config.Config
	err := config.UpdateKeys(s.Paths.Config, func(values map[string]any) (bool, error) {
		file, err := config.ReadRotation(values)
		if err != nil {
			return false, err
		}
		before, source := file.Accounts(os.Getenv("CLAUDE_CONFIG_DIR"), cfg.ClaudeDefaultDir)
		emails := make(map[string]string, len(before))
		for _, a := range before {
			emails[a.Dir] = account.ReadProfile(cfg.ClaudeLoginFile(a.Dir)).Email
		}
		// claude looks up its credentials by the exact CLAUDE_CONFIG_DIR string,
		// while the login file's path is cleaned. /x/ therefore shares the login
		// file of /x and has credentials of its own, which may not exist.
		signedIn := func(dir string) bool {
			return account.ReadLogin(cfg.ClaudeLoginFile(dir)) != account.Login{} && s.Usage != nil && s.Usage.SignedIn(ctx, dir)
		}
		target, added, err := config.ResolveAccount(name, before, cfg.ClaudeDefaultDir, emails, signedIn)
		if err != nil {
			return false, err
		}
		after := config.Promote(before, target)
		if err := config.CheckSpellings(after, cfg.ClaudeDefaultDir); err != nil {
			return false, err
		}
		use = AccountUse{Target: target, Added: added, Pinned: source != config.HeadFile}
		use.Head, use.Fallbacks = config.RotationKeys(after)
		if source == config.HeadFile && slices.Equal(dirs(before), dirs(after)) {
			use.Unchanged = true
			return false, nil
		}
		values[config.KeyClaudeConfigDir] = use.Head
		if len(use.Fallbacks) == 0 {
			delete(values, config.KeyClaudeFallbackConfigDirs)
		} else {
			values[config.KeyClaudeFallbackConfigDirs] = use.Fallbacks
		}
		if fresh, err = config.ParseKeys(s.Paths.Config, values); err != nil {
			return false, err
		}
		return apply, nil
	})
	if err != nil {
		return AccountUse{}, err
	}
	if apply && !use.Unchanged {
		s.Cfg = s.Cfg.Reloaded(fresh)
	}
	return use, nil
}

func dirs(accounts []config.Spelled) []string {
	out := make([]string, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, a.Dir)
	}
	return out
}
