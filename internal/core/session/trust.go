package session

import (
	"fmt"
	"os"

	"github.com/haacked/docket/internal/core/claudetrust"
	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/engine"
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
	if !config.UsesClaudeAccount(rec.Engine) {
		return nil
	}
	dir := s.madeDir(rec)
	if dir == "" {
		return nil
	}
	file := s.Config().ClaudeLoginFile(rec.ClaudeConfigDir)
	if file == "" {
		return nil
	}
	if err := claudetrust.Grant(file, dir); err != nil {
		return fmt.Errorf("could not trust %s for claude: %w", rec.Dir, err)
	}
	return nil
}

// madeDir is the directory docket made that rec runs in, as a real path, or ""
// when rec runs anywhere else. The caller trusts the path it returns and not
// rec.Dir, because cleaning a spelling that holds a link and ".." names
// another directory than the one the link leads to.
//
// It compares directories and not spellings, because the index keeps the
// spelling of docket's home that a record was created under, and a
// case-insensitive filesystem reaches one directory under several. A link at or
// above the clone's path, below the clones directory, leads to a directory
// docket did not make, so it does not count. The index can also name an org or
// a repo such as "..", which would put the expected path outside the clones
// directory.
func (s *Service) madeDir(rec review.Record) string {
	if rec.Dir == "" {
		return ""
	}
	if scratch := engine.RealPath(s.Paths.Scratch); sameDir(rec.Dir, scratch) {
		return scratch
	}
	if !rec.Ref.Valid() {
		return ""
	}
	paths := s.Paths
	paths.Clones = engine.RealPath(paths.Clones)
	clone := paths.CloneDir(rec.Ref.Org, rec.Ref.Repo, rec.Ref.Number)
	// RealPath keeps a name that is not a link as given, so a path it changes
	// holds a link below the clones directory.
	if engine.RealPath(clone) != clone || !sameDir(rec.Dir, clone) {
		return ""
	}
	return clone
}

func sameDir(a, b string) bool {
	infoA, err := os.Stat(a)
	if err != nil {
		return false
	}
	infoB, err := os.Stat(b)
	return err == nil && os.SameFile(infoA, infoB)
}
