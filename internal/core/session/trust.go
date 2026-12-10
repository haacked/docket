package session

import (
	"fmt"

	"github.com/haacked/docket/internal/core/claudetrust"
	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/review"
)

// grantTrust records in claude's config that the user trusts the directory a
// review runs in. Starting the review is how the user says so. claude then
// shows no trust prompt there and starts a background session there.
//
// It writes to the config of the account the record runs under now, because a
// record can move to another account when one reaches its usage limit. It
// covers only the directories docket made: the record's tier-2 clone and the
// tier-1 scratch repository. A tier-1 review's worktree comes from the user's
// own checkout, and its session does not run there.
//
// A failed write does not stop the launch. claude then asks, or refuses a
// background session for trust, as it would without docket. Only that refusal
// reports the error, because claude's own prompt covers a terminal session.
func (s *Service) grantTrust(rec review.Record) error {
	if !config.UsesClaudeAccount(rec.Engine) || !s.madeDir(rec) {
		return nil
	}
	file := s.Config().ClaudeLoginFile(rec.ClaudeConfigDir)
	if file == "" {
		return nil
	}
	if err := claudetrust.Grant(file, rec.Dir); err != nil {
		return fmt.Errorf("could not trust %s for claude: %w", rec.Dir, err)
	}
	return nil
}

// madeDir reports whether rec runs in a directory docket made for it.
func (s *Service) madeDir(rec review.Record) bool {
	return rec.Dir != "" &&
		(rec.Dir == s.Paths.Scratch || rec.Dir == s.Paths.CloneDir(rec.Ref.Org, rec.Ref.Repo, rec.Ref.Number))
}
