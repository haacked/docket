// Package session is the only entry point the UI calls. It prepares a review,
// hands back the command to launch, and reads what happened afterwards.
package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/haacked/docket/internal/core/clone"
	"github.com/haacked/docket/internal/core/config"
	"github.com/haacked/docket/internal/core/engine"
	"github.com/haacked/docket/internal/core/exec"
	"github.com/haacked/docket/internal/core/filemark"
	"github.com/haacked/docket/internal/core/gh"
	"github.com/haacked/docket/internal/core/git"
	"github.com/haacked/docket/internal/core/index"
	"github.com/haacked/docket/internal/core/pr"
	"github.com/haacked/docket/internal/core/reposconf"
	"github.com/haacked/docket/internal/core/requests"
	"github.com/haacked/docket/internal/core/review"
	"github.com/haacked/docket/internal/core/tier"
	"github.com/haacked/docket/internal/core/usage"
)

// Service holds everything a review needs and owns every write to the index.
type Service struct {
	// Cfg is config.toml as last read. ReloadConfig replaces the keys that
	// config.Reloaded names, so read it through Config.
	Cfg    config.Config
	Paths  config.Paths
	Store  *index.Store
	GH     gh.GitHub
	Git    git.Git
	Cloner *clone.Cloner
	// Runner runs the commands that need nothing but their output. The session
	// a user works in is not one of them: internal/tui hands that to the
	// terminal. A background agent is driven entirely through here.
	Runner exec.Runner
	Now    func() time.Time
	NewID  func() string
	// CallerDir is the working directory of the agent session this service
	// runs under, or empty when there is none. docket mcp runs in the directory
	// of the claude session that started it.
	CallerDir string
	// Usage reads an account's live usage before a recorded limit makes the
	// rotation pass over it. When it is nil, the recorded limits decide alone.
	Usage usage.Reader

	// live caches the readings Usage made.
	live liveCache

	// idleSeen maps a background id to the agent's update time when docket
	// last read GitHub for that session while it was idle. A session stays
	// idle until the user answers it, so the poll reads GitHub once for each
	// stretch instead of on every tick.
	idleMu   sync.Mutex
	idleSeen map[string]time.Time

	// cfgMu guards config.toml, Cfg, cfgMark, and cfgStatErr. The poll can
	// cache the login while the teams screen saves the teams and a reload reads
	// the file. Without the lock, the rename that lands last drops the other write's key,
	// and a search can read the teams mid-save. The lock covers this process
	// only. Two docket instances that write config.toml at the same moment can
	// still drop each other's key.
	cfgMu sync.Mutex
	// cfgMark is config.toml's Mark as ReloadConfig last read it. It starts
	// zero, so the first ReloadConfig reads the file whatever happened to it
	// after startup.
	cfgMark filemark.Mark
	// cfgStatErr is the last stat of config.toml that failed, or empty when
	// the last stat worked.
	cfgStatErr string
}

// Config is a copy of Cfg taken under the lock that its writers hold.
func (s *Service) Config() config.Config {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	return s.Cfg
}

// ReloadConfig reads config.toml again when its Mark has changed since the
// last read, takes the keys config.Reloaded names from it, and reports whether
// it read the file. A file that does not load leaves Cfg as it was and returns
// the error. The Mark still moves on, so each edit reports its error once.
//
// An empty or missing file leaves Cfg and the Mark as they were. An editor that
// truncates the file before it writes shows docket an empty file, which would
// otherwise start reviews under the default account alone. ReloadConfig decides
// that on the bytes it parses, because the file can change after the stat.
//
// A stat that fails leaves Cfg as it was and returns the error once for each
// distinct failure. After a failure, every stat that works reads the file even
// when its Mark has not changed, until a read finds the file and the caller
// learns that the failure has passed. It writes nothing, so a dry run may call it.
func (s *Service) ReloadConfig() (loaded bool, err error) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	mark, changed, err := filemark.Changed(s.Paths.Config, s.cfgMark)
	if err != nil {
		if err.Error() == s.cfgStatErr {
			return false, nil
		}
		s.cfgStatErr = err.Error()
		return false, keptSettings(err)
	}
	if !changed && s.cfgStatErr == "" {
		return false, nil
	}
	data, err := os.ReadFile(s.Paths.Config)
	if os.IsNotExist(err) || err == nil && len(data) == 0 {
		return false, nil
	}
	s.cfgStatErr = ""
	s.cfgMark = mark
	if err != nil {
		return false, keptSettings(err)
	}
	fresh, err := config.Parse(s.Paths.Config, data)
	if err != nil {
		return false, keptSettings(err)
	}
	s.Cfg = s.Cfg.Reloaded(fresh)
	return true, nil
}

func keptSettings(err error) error {
	return fmt.Errorf("%w. docket keeps the settings it read before", err)
}

// Plan is what Prepare worked out, for the UI to show before launching.
type Plan struct {
	Tier       tier.Tier
	Dir        string
	LocalClone string
	Worktree   string
	NotesPath  string
}

// Description says what the tier means in one line.
func (p Plan) Description() string {
	switch p.Tier {
	case tier.Tier1:
		return fmt.Sprintf("review-code knows this repo (%s), so it provisions and tears down its own worktree at %s; docket clones nothing", p.LocalClone, p.Worktree)
	case tier.Tier2:
		return fmt.Sprintf("review-code has no clone for this repo, so docket checks the head out at %s", p.Dir)
	default:
		return "unknown tier"
	}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func (s *Service) newID() string {
	if s.NewID != nil {
		return s.NewID()
	}
	return fmt.Sprintf("%d", time.Now().UnixNano())
}

// enginePaths are the paths for a record whose claude sessions run under
// claudeConfig, which is the record's ClaudeConfigDir.
func (s *Service) enginePaths(claudeConfig string) engine.Paths {
	cfg := s.Config()
	return engine.Paths{
		Grant:          cfg.AgentDirs(),
		CodexSessions:  cfg.CodexSessionsDir,
		ClaudeConfig:   claudeConfig,
		ClaudeJobs:     cfg.ClaudeJobsDir(claudeConfig),
		ClaudeProjects: cfg.ClaudeProjectsDir(claudeConfig),
	}
}

// Records lists every record, newest first, with open ones ahead of closed ones.
func (s *Service) Records() ([]review.Record, error) {
	records, err := s.Store.Load()
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(records, func(a, b review.Record) int {
		if a.State.Open() != b.State.Open() {
			if a.State.Open() {
				return -1
			}
			return 1
		}
		return b.StartedAt.Compare(a.StartedAt)
	})
	return records, nil
}

// Login is the GitHub login docket compares review authors against. docket caches
// it in config.toml, because every detection needs it.
func (s *Service) Login(ctx context.Context) (string, error) {
	login, err := s.peekLogin(ctx)
	if err != nil {
		return "", err
	}
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	// Two first detections can both ask gh. The second one to get here finds
	// the login cached and writes nothing.
	if s.Cfg.GitHubUser != "" {
		return s.Cfg.GitHubUser, nil
	}
	s.Cfg.GitHubUser = login
	if err := config.SaveKey(s.Paths.Config, "github_user", login); err != nil {
		return login, fmt.Errorf("cache github login: %w", err)
	}
	return login, nil
}

// Requests searches GitHub for the open pull requests that ask for the user's
// review or for a configured team's review. It writes nothing, so a dry run may
// call it. It reads the login through peekLogin rather than Login, because Login
// caches the login in config.toml. The searches run one after another because
// GitHub's secondary rate limits ask that one user's requests not run
// concurrently. The query names the login rather than @me, because the REST
// search answers 422 to @me under some gh credentials. A team whose search fails
// carries the error and the other searches still run. GitHub answers 422 to a
// team it cannot resolve, so one misspelled slug would otherwise hide every
// request. A team search leaves out the user's own pull requests, because
// CODEOWNERS asks the author's team to review them. For the same reason it also
// leaves out a bot's pull request that the user started.
//
// Each team that has rows also reads its members and who started each of its
// bots' pull requests, which requests.Group needs to tell who reviews what. A
// failed read adds its reason to Team.Errs and keeps the rows.
//
// With rereview set, it also looks for re-review candidates (rereviewCandidates)
// and sets Fetched.Rereview. That costs up to three reads for each pull request
// the user reviewed that no other search listed, so it runs only on request.
func (s *Service) Requests(ctx context.Context, rereview bool) (requests.Fetched, error) {
	me, err := s.peekLogin(ctx)
	if err != nil {
		return requests.Fetched{}, err
	}
	mine, err := s.GH.ReviewRequests(ctx, "user-review-requested:"+me)
	if err != nil {
		return requests.Fetched{}, err
	}
	f := requests.Fetched{Login: me, Mine: mine}
	teams := s.Config().Teams
	check := caughtUpCheck{s: s, me: me, teams: teams, skip: refsOf(mine)}
	starters := map[pr.Ref]string{}
	// listed holds what each team's search returned, in the order of f.Teams.
	var listed [][]pr.Ref
	for _, slug := range teams {
		team := requests.Team{Slug: slug}
		prs, err := s.GH.ReviewRequests(ctx, "team-review-requested:"+slug+" -author:"+me)
		listed = append(listed, refsOf(prs))
		if err != nil {
			team.Errs = []error{err}
			f.Teams = append(f.Teams, team)
			continue
		}
		var errs []error
		if prs, team.Unasked, err = check.drop(ctx, prs); err != nil {
			errs = append(errs, fmt.Errorf("could not tell which of these you already reviewed: %w", err))
		}
		prs, team.Unasked = slices.Clone(prs), slices.Clone(team.Unasked)
		targets := make([]*requests.PR, 0, len(prs)+len(team.Unasked))
		for i := range prs {
			targets = append(targets, &prs[i])
		}
		for i := range team.Unasked {
			targets = append(targets, &team.Unasked[i].PR)
		}
		if err = s.fillStarters(ctx, targets, mine, starters); err != nil {
			errs = append(errs, err)
		}
		prs = slices.DeleteFunc(prs, func(p requests.PR) bool { return ownPR(p.Owner(), me) })
		team.Unasked = slices.DeleteFunc(team.Unasked, func(c requests.Candidate) bool { return ownPR(c.Owner(), me) })
		if len(prs) > 0 {
			if team.Members, err = s.GH.TeamMembers(ctx, slug); err != nil {
				team.MembersUnknown = true
				errs = append(errs, fmt.Errorf("could not read the team's members, so no pull request shows as covered by one: %w", err))
			}
		}
		team.PRs, team.Errs = prs, errs
		f.Teams = append(f.Teams, team)
	}
	// A team whose check failed keeps the rows that check did not reach. A later
	// team's check can still find one of them caught up or unasked. An unasked
	// one moves to the first team whose search returned it, because
	// requests.Group counts a pull request under that team.
	for i := range f.Teams {
		f.Teams[i].PRs = check.kept(f.Teams[i].PRs)
		unasked := f.Teams[i].Unasked
		f.Teams[i].Unasked = nil
		for _, c := range unasked {
			first := slices.IndexFunc(listed, func(refs []pr.Ref) bool { return slices.ContainsFunc(refs, c.Ref.Equal) })
			f.Teams[first].Unasked = append(f.Teams[first].Unasked, c)
		}
	}
	if rereview {
		f.Rereview = s.rereviewCandidates(ctx, &check, f)
	}
	return f, nil
}

// rereviewCandidates lists the open pull requests the user reviewed without
// approving, that do not ask for the user's review, and whose head is not a
// commit any real review of the user's was made on. Authors often push changes
// and forget to ask again, so no request lists these.
//
// It starts from the reviewed-by search the caught-up check shares. It skips a
// draft, a pull request another search listed, and one the caught-up check
// found caught up or unasked before it reads anything. A team lists an unasked
// one in Team.Unasked. It reads the reviews, then the head only when the latest
// real review is a comment or a request for changes, then the timeline only
// when the head moved. The first failed read ends the checks, because the likely
// cause is a rate limit. The candidates found before it stay. A pull request it
// did not finish does not show, because its row would claim that the head moved.
func (s *Service) rereviewCandidates(ctx context.Context, check *caughtUpCheck, f requests.Fetched) *requests.Rereview {
	out := &requests.Rereview{}
	reviewed, err := check.search(ctx)
	if err != nil {
		out.Errs = []error{err}
		return out
	}
	listed := slices.Concat(refsOf(f.Mine), check.caught, check.unasked)
	for _, t := range f.Teams {
		listed = append(listed, refsOf(t.PRs)...)
	}
	seeds := slices.DeleteFunc(slices.Clone(reviewed), func(p requests.PR) bool {
		return p.IsDraft || slices.ContainsFunc(listed, p.Ref.Equal)
	})
	for i, p := range seeds {
		c, ok, err := check.candidate(ctx, p)
		if err != nil {
			out.Errs = []error{fmt.Errorf("could not check %d of the pull requests you reviewed: %w", len(seeds)-i, err)}
			break
		}
		if ok {
			out.Candidates = append(out.Candidates, c)
		}
	}
	return out
}

// candidate reports whether p is a re-review candidate, with what landed since
// the user's latest review when it is.
func (c *caughtUpCheck) candidate(ctx context.Context, p requests.PR) (requests.Candidate, bool, error) {
	reviews, err := c.reviews(ctx, p.Ref)
	if err != nil {
		return requests.Candidate{}, false, err
	}
	latest, ok := review.LatestReview(reviews, c.me)
	if !ok || !review.Revisitable(latest) {
		return requests.Candidate{}, false, nil
	}
	info, err := c.head(ctx, p.Ref)
	if err != nil {
		return requests.Candidate{}, false, err
	}
	// The pull request can merge or close after the search lists it as open.
	if info.State.Closed() || review.CaughtUp(reviews, c.me, info.HeadRefOid) {
		return requests.Candidate{}, false, nil
	}
	timeline, err := c.s.GH.Timeline(ctx, p.Ref)
	if err != nil {
		return requests.Candidate{}, false, err
	}
	return requests.Candidate{PR: p, Changes: requests.CountChanges(timeline, latest)}, true, nil
}

// fillStarters sets StartedBy on each bot's pull request that a person started,
// from the first user the bot assigned to it. It skips the pull requests in
// mine, because requests.Group lists those as the user's whoever started them.
// known holds the starters already read, so a pull request that two teams'
// searches return is read once. The first read that fails ends the reads. The
// pull requests it did not reach keep an empty StartedBy.
func (s *Service) fillStarters(ctx context.Context, prs []*requests.PR, mine []requests.PR, known map[pr.Ref]string) error {
	for _, p := range prs {
		if !p.PersonStarted || slices.ContainsFunc(mine, func(m requests.PR) bool { return m.Ref.Equal(p.Ref) }) {
			continue
		}
		starter, ok := known[p.Ref]
		if !ok {
			var err error
			if starter, err = s.GH.FirstAssignee(ctx, p.Ref, p.Author); err != nil {
				return fmt.Errorf("could not tell who started %s: %w", p.Ref, err)
			}
			known[p.Ref] = starter
		}
		p.StartedBy = starter
	}
	return nil
}

// Assign adds the user to the pull request's assignees, which tells the user's
// teammates that the user took its review.
func (s *Service) Assign(ctx context.Context, ref pr.Ref) error {
	me, err := s.Login(ctx)
	if err != nil {
		return err
	}
	return s.GH.Assign(ctx, ref, me)
}

// caughtUpCheck leaves out of each team's search the pull requests that ask
// nothing new of the user. A team's request can outlast the user's review. docket
// also asks the team again when it hands a blocking review back. A pull request
// asks nothing new when the user reviewed its head. It also asks nothing new when
// the user's latest review was a comment or a request for changes and nobody but
// the user asked the user or the user's teams to review it after that review.
// A request that the author made while the user's draft was still pending is
// older than the review's submission. It does not count, although the draft was
// on an older commit.
//
// requests.Group counts a pull request only under the first search that
// returned it: the user's own, then each team in order. So a pull request the
// user's own search returned is never checked, and one that two teams' searches
// returned is checked once.
//
// A pull request the check left out as unasked shows in Team.Unasked. That
// includes a draft.
//
// GitHub allows 30 searches a minute, so one reviewed-by search serves every
// team and the re-review candidates. It runs when the first team has rows or
// when Requests looks for candidates, and a failure of it stands for every later
// use without searching again.
type caughtUpCheck struct {
	s  *Service
	me string
	// teams holds the teams the refresh searched for. The config watcher can
	// replace the service's teams while the checks run.
	teams     []string
	searched  bool
	reviewed  []requests.PR
	searchErr error
	skip      []pr.Ref
	// caught holds the pull requests the user reviewed at their head, and the
	// ones whose head read says they closed after the search listed them.
	caught []pr.Ref
	// unasked holds the pull requests whose head moved since the user's latest
	// review and that nobody asked the user to review again.
	unasked []pr.Ref
	// readReviews and readHeads hold what the check read for each pull request,
	// so no pull request is read twice in one refresh. Both are keyed by
	// cacheKey, because two searches can spell one repository in different
	// letter case.
	readReviews map[pr.Ref][]review.GHReview
	readHeads   map[pr.Ref]gh.PRInfo
}

// cacheKey gives every reference that Ref.Equal matches the same map key.
func cacheKey(ref pr.Ref) pr.Ref {
	return pr.Ref{Org: strings.ToLower(ref.Org), Repo: strings.ToLower(ref.Repo), Number: ref.Number}
}

func (c *caughtUpCheck) reviews(ctx context.Context, ref pr.Ref) ([]review.GHReview, error) {
	if reviews, ok := c.readReviews[cacheKey(ref)]; ok {
		return reviews, nil
	}
	reviews, err := c.s.GH.Reviews(ctx, ref)
	if err != nil {
		return nil, err
	}
	if c.readReviews == nil {
		c.readReviews = map[pr.Ref][]review.GHReview{}
	}
	c.readReviews[cacheKey(ref)] = reviews
	return reviews, nil
}

func (c *caughtUpCheck) head(ctx context.Context, ref pr.Ref) (gh.PRInfo, error) {
	if info, ok := c.readHeads[cacheKey(ref)]; ok {
		return info, nil
	}
	info, err := c.s.GH.PR(ctx, ref)
	if err != nil {
		return gh.PRInfo{}, err
	}
	if c.readHeads == nil {
		c.readHeads = map[pr.Ref]gh.PRInfo{}
	}
	c.readHeads[cacheKey(ref)] = info
	return info, nil
}

// standing is what a check found about the user and one pull request.
type standing int

const (
	// owed is a pull request the user has not reviewed, or one someone asked
	// the user or the user's teams to review again since the user's latest
	// review.
	owed standing = iota
	caughtUp
	unasked
)

// search runs the reviewed-by search the first time it is called and answers
// every later call with that search's result.
func (c *caughtUpCheck) search(ctx context.Context) ([]requests.PR, error) {
	if !c.searched {
		c.searched = true
		c.reviewed, c.searchErr = c.s.GH.ReviewRequests(ctx, "reviewed-by:"+c.me+" -author:"+c.me)
	}
	return c.reviewed, c.searchErr
}

// drop checks only the pull requests that are both in prs and in the reviewed-by
// search, because each check costs up to three calls. It returns the rows it
// keeps and the ones it left out as unasked. A check that fails ends the checks
// of this team's rows. The team then keeps every row that no check left out.
func (c *caughtUpCheck) drop(ctx context.Context, prs []requests.PR) ([]requests.PR, []requests.Candidate, error) {
	if len(prs) == 0 {
		return prs, nil, nil
	}
	reviewed, err := c.search(ctx)
	if err != nil {
		return prs, nil, err
	}
	var unaskedHere []requests.Candidate
	refs := refsOf(reviewed)
	for _, p := range prs {
		if slices.ContainsFunc(c.skip, p.Ref.Equal) || !slices.ContainsFunc(refs, p.Ref.Equal) {
			continue
		}
		c.skip = append(c.skip, p.Ref)
		st, latest, err := c.standing(ctx, p.Ref)
		if err != nil {
			return c.kept(prs), unaskedHere, err
		}
		switch st {
		case caughtUp:
			c.caught = append(c.caught, p.Ref)
		case unasked:
			c.unasked = append(c.unasked, p.Ref)
			unaskedHere = append(unaskedHere, requests.Candidate{PR: p, Changes: requests.Changes{ReviewedAt: *latest.SubmittedAt}})
		}
	}
	return c.kept(prs), unaskedHere, nil
}

func (c *caughtUpCheck) kept(prs []requests.PR) []requests.PR {
	return slices.DeleteFunc(slices.Clone(prs), func(p requests.PR) bool {
		return slices.ContainsFunc(c.caught, p.Ref.Equal) || slices.ContainsFunc(c.unasked, p.Ref.Equal)
	})
}

// standing reads the reviews first, because a pull request with none of the
// user's reviews to count needs no read of its head. It reads the review
// requests only when the head moved since the user's reviews.
func (c *caughtUpCheck) standing(ctx context.Context, ref pr.Ref) (standing, review.GHReview, error) {
	reviews, err := c.reviews(ctx, ref)
	if err != nil {
		return owed, review.GHReview{}, err
	}
	if len(review.ReviewedCommits(reviews, c.me)) == 0 {
		return owed, review.GHReview{}, nil
	}
	info, err := c.head(ctx, ref)
	if err != nil {
		return owed, review.GHReview{}, err
	}
	// A pull request that closed after the search listed it asks nothing of the
	// user, and no section lists it.
	if info.State.Closed() || review.CaughtUp(reviews, c.me, info.HeadRefOid) {
		return caughtUp, review.GHReview{}, nil
	}
	// Only a revisitable review leaves the row a re-review candidate. Hiding the
	// row after an approval or a dismissal would show it nowhere. A repository
	// that dismisses approvals on a push needs the user's review again.
	latest, ok := review.LatestReview(reviews, c.me)
	if !ok || !review.Revisitable(latest) {
		return owed, review.GHReview{}, nil
	}
	events, err := c.s.GH.RequestEvents(ctx, ref)
	if err != nil {
		return owed, review.GHReview{}, err
	}
	if requests.AskedSince(events, c.me, c.teams, *latest.SubmittedAt) {
		return owed, review.GHReview{}, nil
	}
	return unasked, latest, nil
}

func refsOf(prs []requests.PR) []pr.Ref {
	refs := make([]pr.Ref, 0, len(prs))
	for _, p := range prs {
		refs = append(refs, p.Ref)
	}
	return refs
}

// Teams lists the teams the user belongs to on GitHub, as "org/team" slugs. It
// writes nothing, so a dry run may call it.
func (s *Service) Teams(ctx context.Context) ([]string, error) {
	return s.GH.Teams(ctx)
}

// SaveTeams makes teams the ones whose review requests Requests searches for,
// and writes them to config.toml.
func (s *Service) SaveTeams(teams []string) error {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	if err := config.SaveKey(s.Paths.Config, "teams", teams); err != nil {
		return fmt.Errorf("save teams: %w", err)
	}
	s.Cfg.Teams = teams
	return nil
}

// peekLogin is Login without caching the answer, for the paths a dry run takes.
func (s *Service) peekLogin(ctx context.Context) (string, error) {
	if login := s.Config().GitHubUser; login != "" {
		return login, nil
	}
	return s.GH.Login(ctx)
}

// Prepare resolves the pull request, works out the tier, provisions the
// directory the session will run in, and snapshots the reviews that already
// exist. The record is written before provisioning, so a clone that fails leaves
// a row carrying the reason. Nothing re-provisions that row: resume does not, and
// a second Prepare is refused while it is open, so the user abandons it with x
// and starts again with n.
//
// An ask intent adopts the review that is already there instead of starting one.
// Prepare provisions it the same way, which keeps Prepare the only place that
// provisions a row. On tier 2 that puts the files the notes cite in the working
// directory. On tier 1 the working directory is the shared scratch repository,
// so the ask prompt sends the agent to GitHub for the files.
//
// effort overrides the [effort] level of the review session when it is not
// empty.
func (s *Service) Prepare(ctx context.Context, ref pr.Ref, engineName string, mode review.Mode, intent review.Intent, effort string) (review.Record, Plan, error) {
	rec, plan, info, _, err := s.resolve(ctx, ref, engineName, mode, intent, effort)
	if err != nil {
		return review.Record{}, Plan{}, err
	}

	// Two records for one pull request derive the same clone directory, so
	// abandoning either deletes the clone the other is using. The read and the
	// append take separate locks, so a second instance can still pass this check
	// before either appends. The check sits here rather than before resolve to keep
	// that window off the call to GitHub. Closing it needs a compare-and-append the
	// store does not have.
	if err := s.refuseOpen(ref); err != nil {
		return review.Record{}, Plan{}, err
	}
	if err := s.append(rec); err != nil {
		return rec, plan, err
	}
	s.recordClear(rec)

	if plan.Tier == tier.Tier1 {
		if err := s.ensureScratch(ctx); err != nil {
			return s.fail(rec, plan, err)
		}
	} else {
		dir, err := s.Cloner.Ensure(ctx, ref, info)
		if err != nil {
			return s.fail(rec, plan, err)
		}
		rec.Dir = dir
	}

	// resolve read the login docket had cached, which a fresh install does not
	// have yet. Asking now settles it before the session is launched.
	me, reviews, err := s.myReviews(ctx, ref, s.Login)
	if err != nil {
		return s.fail(rec, plan, err)
	}
	rec.OwnPR = ownPR(rec.Author, me)
	rec.Effort = reviewEffort(s.Config(), rec, effort)

	rec.PriorReviewIDs = review.PriorSubmittedIDs(reviews, me)
	rec.PriorPendingID = review.PendingReviewID(reviews, me)
	rec.Err = ""
	if intent == review.IntentAsk {
		rec = adopt(rec, reviews, me, s.now())
	}

	if err := s.append(rec); err != nil {
		return rec, plan, err
	}
	return rec, plan, nil
}

// adopt sets the state of a record taken over from a review docket did not run.
// Decide cannot produce that state. With my submitted review in PriorReviewIDs,
// Decide reads unreviewed. Without it, Decide reads that review as this record's
// own submission, and record archives the row at once. The snapshot includes the
// review all the same, so a later re-review does not count it as its own.
func adopt(rec review.Record, reviews []review.GHReview, me string, now time.Time) review.Record {
	rec.StartedAt = now
	if id := review.PendingReviewID(reviews, me); id != 0 {
		rec.State = review.StateDrafted
		rec.ReviewID = id
		return rec
	}
	rec.State = review.StateReviewed
	return rec
}

// refuseOpen refuses a second record for a pull request that already has an
// open one.
func (s *Service) refuseOpen(ref pr.Ref) error {
	records, err := s.Records()
	if err != nil {
		return err
	}
	if _, ok := review.OpenRecord(records, ref); ok {
		return fmt.Errorf("%s is already open; abandon it first", ref)
	}
	return nil
}

// Existing reports what review of a pull request is already there, so the user
// can choose to ask about it, append to it, or overwrite it before review-code
// asks the same question in a terminal nobody may be watching.
//
// It writes nothing, so a dry run calls it too. That includes the login cache.
// On an install that has not cached a login, Existing asks GitHub without saving
// the answer, and Prepare saves it later.
func (s *Service) Existing(ctx context.Context, ref pr.Ref) (review.Found, error) {
	// The index is local, so the refusal comes before anything asks GitHub.
	if err := s.refuseOpen(ref); err != nil {
		return review.Found{}, err
	}

	var found review.Found
	if info, err := os.Stat(s.Config().NotesPath(ref.Org, ref.Repo, ref.Number)); err == nil {
		found.NotesAt = info.ModTime()
	}

	me, reviews, err := s.myReviews(ctx, ref, s.peekLogin)
	if err != nil {
		return review.Found{}, err
	}
	found.PendingID = review.PendingReviewID(reviews, me)
	found.Submitted = len(review.PriorSubmittedIDs(reviews, me)) > 0
	// Prepare refuses a closed pull request. Refusing here first spares the user
	// a choice about the existing review that Prepare would then refuse. Without
	// a review the user has no choice to make, and the check skips the call.
	if found.Any() {
		if _, err := s.openPR(ctx, ref); err != nil {
			return review.Found{}, err
		}
	}
	return found, nil
}

// resolve works out everything about a review that reads nothing but GitHub and
// repos.conf. Prepare goes on to provision and record. Explain stops here.
func (s *Service) resolve(ctx context.Context, ref pr.Ref, engineName string, mode review.Mode, intent review.Intent, effort string) (review.Record, Plan, gh.PRInfo, engine.Engine, error) {
	eng, err := engine.For(engineName)
	if err != nil {
		return review.Record{}, Plan{}, gh.PRInfo{}, nil, err
	}
	if err := config.CheckEffort(effort); err != nil {
		return review.Record{}, Plan{}, gh.PRInfo{}, nil, err
	}

	info, err := s.openPR(ctx, ref)
	if err != nil {
		return review.Record{}, Plan{}, gh.PRInfo{}, nil, err
	}
	cfg := s.Config()
	claudeDir := cfg.ClaudeConfigDir
	if config.UsesClaudeAccount(eng.Name()) {
		// Every account can be over its limit. The review starts under the one
		// that resets first all the same. A limit raised since claude reported
		// it then costs nothing, and a limit still in force sends the review to
		// Did not start once the poll reads the refusal.
		choice, err := s.NextAccount(ctx)
		if err != nil {
			return review.Record{}, Plan{}, gh.PRInfo{}, nil, err
		}
		claudeDir = choice.Account
	}

	entries := reposconf.ParseFile(cfg.ReposConfPath())
	decided, localClone := tier.Decide(ref, entries, func(path string) bool {
		return s.Git.IsRepo(ctx, path)
	})

	plan := Plan{
		Tier:       decided,
		LocalClone: localClone,
		NotesPath:  cfg.NotesPath(ref.Org, ref.Repo, ref.Number),
	}
	if decided == tier.Tier1 {
		plan.Dir = s.Paths.Scratch
		plan.Worktree = cfg.WorktreeDir(ref.Org, ref.Repo, ref.Number)
	} else {
		plan.Dir = s.Cloner.Dir(ref)
	}

	// A question-and-answer session needs the terminal, and an adopted record
	// has no review session of its own to name.
	sessionID := startingSessionID(eng, mode)
	if intent == review.IntentAsk {
		mode = review.ModeInteractive
		sessionID = ""
	}

	rec := review.Record{
		ID:        s.newID(),
		Ref:       ref,
		URL:       ref.URL(),
		Title:     info.Title,
		Author:    info.Author.Login,
		Engine:    eng.Name(),
		Tier:      decided,
		Mode:      mode,
		Dir:       plan.Dir,
		SessionID: sessionID,
		State:     review.StatePreparing,
		NotesPath: plan.NotesPath,
		Intent:    intent,
		PRState:   info.State,
		// The cached login, because Explain reaches here too and a dry run asks
		// GitHub for nothing it can avoid. Prepare settles it properly below. A
		// dry run on an install that has never cached a login therefore leaves
		// --self off the command it prints. It also shows the review level where
		// the launch would use the own_pr level.
		OwnPR:           ownPR(info.Author.Login, s.Config().GitHubUser),
		ClaudeConfigDir: claudeDir,
	}
	rec.Effort = reviewEffort(cfg, rec, effort)
	return rec, plan, info, eng, nil
}

// Explain says what a review would do without doing any of it. A dry run must not
// provision. A check that reads what provisioning would have written then tells
// the user nothing, so Explain stops before both.
func (s *Service) Explain(ctx context.Context, ref pr.Ref, engineName string, mode review.Mode, intent review.Intent, effort string) (Plan, exec.CommandSpec, error) {
	rec, plan, _, eng, err := s.resolve(ctx, ref, engineName, mode, intent, effort)
	if err != nil {
		return Plan{}, exec.CommandSpec{}, err
	}
	if intent == review.IntentAsk {
		rec.AskSessionID = eng.NewSessionID()
		return plan, eng.Ask(s.asAsk(rec), s.enginePaths(rec.ClaudeConfigDir)), nil
	}
	spec, err := s.startSpec(eng, rec)
	return plan, spec, err
}

// startSpec is the command that starts a fresh review of rec in its mode.
func (s *Service) startSpec(eng engine.Engine, rec review.Record) (exec.CommandSpec, error) {
	if rec.Mode != review.ModeBackground {
		return eng.Start(rec, s.enginePaths(rec.ClaudeConfigDir)), nil
	}
	bg, ok := eng.(engine.BackgroundEngine)
	if !ok {
		return exec.CommandSpec{}, fmt.Errorf("%s cannot run a review in the background", eng.Name())
	}
	return bg.StartBackground(rec, s.enginePaths(rec.ClaudeConfigDir)), nil
}

// ensureScratch keeps the tier-1 launch directory a git repository with no
// remote. review-code then reads the org and repo as unknown and takes its
// cross-repo path, and interactive codex still sees a git repository.
func (s *Service) ensureScratch(ctx context.Context) error {
	// Ask for this directory's own repository rather than git's, because
	// `rev-parse --git-dir` walks up to an ancestor. A scratch directory inside a
	// checkout would otherwise hand review-code that checkout's remote.
	if _, err := os.Stat(filepath.Join(s.Paths.Scratch, ".git")); err == nil {
		return nil
	}
	if err := s.Git.Init(ctx, s.Paths.Scratch); err != nil {
		return fmt.Errorf("prepare scratch directory: %w", err)
	}
	return nil
}

// LaunchSpec returns the command that starts the review, after recording that
// the session started. It writes the record first, so a crash mid-session still
// leaves something to detect against.
func (s *Service) LaunchSpec(ctx context.Context, rec review.Record) (review.Record, exec.CommandSpec, error) {
	return s.launch(ctx, rec, false)
}

// ResumeSpec reopens the conversation a launch left behind, falling back to a
// fresh review when the record carries no session to resume. The dashboard
// opens a session about the notes instead when OpensNotes returns true.
func (s *Service) ResumeSpec(ctx context.Context, rec review.Record) (review.Record, exec.CommandSpec, error) {
	return s.launch(ctx, rec, true)
}

// specFor is the command a launch would run, and the record it would run it
// against. It writes nothing, so the dry run and the real launch both go through
// it and cannot drift apart. It returns the record because falling back to a
// fresh start mints a session id the caller has to keep.
func (s *Service) specFor(rec review.Record, resume bool) (review.Record, exec.CommandSpec, error) {
	eng, err := engine.For(rec.Engine)
	if err != nil {
		return rec, exec.CommandSpec{}, err
	}
	if err := checkDir(rec); err != nil {
		return rec, exec.CommandSpec{}, err
	}

	if resume {
		if spec, ok := eng.Resume(rec, s.enginePaths(rec.ClaudeConfigDir)); ok {
			return rec, spec, nil
		}
	}
	// An adopted record has no review session. A fresh start would pass
	// review-code neither --append nor --overwrite, so review-code would stop and
	// ask the question the user already answered when choosing to adopt.
	if rec.Adopted() {
		return rec, exec.CommandSpec{}, fmt.Errorf("%s has no review session to resume; press u to review it again", rec.Ref)
	}
	if rec.SessionID == "" {
		rec.SessionID = eng.NewSessionID()
	}
	return rec, eng.Start(rec, s.enginePaths(rec.ClaudeConfigDir)), nil
}

func (s *Service) launch(ctx context.Context, rec review.Record, resume bool) (review.Record, exec.CommandSpec, error) {
	rec, spec, err := s.specFor(rec, resume)
	if err != nil {
		return rec, exec.CommandSpec{}, err
	}

	// Every launch opens a new detection window. A resume also re-snapshots the
	// already-submitted reviews, because its record may be hours old. The launch
	// that follows Prepare does not, because Prepare just took that snapshot.
	rec.StartedAt = s.now()
	rec.State = review.StateReviewing
	rec.Err = ""
	_ = s.grantTrust(rec)
	if resume {
		// A stale snapshot is worse than a refused resume. Keeping the old list
		// would leave out a review submitted since the last session. Detection
		// would then read that review as this session's own and archive against it.
		rec, err = s.snapshot(ctx, rec)
		if err != nil {
			return rec, spec, fmt.Errorf("refresh the submitted reviews for %s: %w", rec.Ref, err)
		}
	}

	if err := s.append(rec); err != nil {
		return rec, spec, err
	}
	return rec, spec, nil
}

// ExplainResume is the command a resume would run, without recording anything. A
// dry run needs to report it, and reporting is all it may do. The record specFor
// returns is discarded, which is what keeps a minted session id off the log.
func (s *Service) ExplainResume(rec review.Record) (exec.CommandSpec, error) {
	_, spec, err := s.specFor(rec, true)
	return spec, err
}

// AfterExit reads what the finished session left on GitHub. It runs whatever the
// child's exit status was, because a session the user interrupted may still have
// created the draft.
func (s *Service) AfterExit(ctx context.Context, rec review.Record, childErr error) (review.Record, error) {
	if childErr != nil {
		rec.Err = childErr.Error()
	}
	if rec.Mode == review.ModeBackground {
		return s.afterBackgroundExit(ctx, rec)
	}
	rec = s.captureSessionID(rec)
	rec = s.noteUsage(rec, rec.SessionID)
	return s.detect(ctx, rec)
}

// captureSessionID stores the id of the session that just ran, for an engine
// that names its own. It runs after every exit rather than only the first,
// because resuming writes a further session and the record has to name the
// newest one to resume again.
//
// A capture that finds nothing leaves the record alone. Losing the id costs a
// resume, which specFor already handles by starting fresh, so it is not worth
// failing the detection that follows.
func (s *Service) captureSessionID(rec review.Record) review.Record {
	id, err := s.capture(rec)
	if err != nil {
		rec.Err = err.Error()
		return rec
	}
	if id != "" {
		rec.SessionID = id
	}
	return rec
}

func (s *Service) capture(rec review.Record) (string, error) {
	eng, err := engine.For(rec.Engine)
	if err != nil {
		return "", nil
	}
	return eng.CaptureSessionID(rec, s.enginePaths(rec.ClaudeConfigDir))
}

// OpensNotes reports whether enter on rec opens a session about its notes
// rather than its review session. It does when rec has no review session to
// resume and AskSpec would accept it. A background session opens through
// attach or resume, and a record that did not start launches again. Any other
// record keeps the resume, which reports why it cannot run.
func OpensNotes(rec review.Record) bool {
	if rec.HasBackgroundSession() || rec.State == review.StateNotStarted {
		return false
	}
	eng, err := engine.For(rec.Engine)
	if err != nil {
		return false
	}
	if _, ok := eng.Resume(rec, engine.Paths{}); ok {
		return false
	}
	return askable(rec) == nil
}

// askable refuses a record that a session about its notes cannot run against.
func askable(rec review.Record) error {
	if err := refuseInProgress(rec); err != nil {
		return err
	}
	if err := checkDir(rec); err != nil {
		return err
	}
	if _, err := os.Stat(rec.NotesPath); err != nil {
		return fmt.Errorf("%s has no review notes to ask about", rec.Ref)
	}
	return nil
}

// AskSpec returns the command that opens a question-and-answer session about the
// record's notes, after recording that it started. It resumes the record's
// earlier session about them when there is one.
//
// It leaves the review's own state alone. The session is not meant to post
// anything, so a row that was drafted stays drafted.
func (s *Service) AskSpec(rec review.Record) (review.Record, exec.CommandSpec, error) {
	rec, spec, err := s.askSpecFor(rec)
	if err != nil {
		return rec, exec.CommandSpec{}, err
	}
	rec.AskStartedAt = s.now()
	rec.Err = ""
	_ = s.grantTrust(rec)
	return rec, spec, s.append(rec)
}

// ExplainAsk is the command AskSpec would run, without recording anything.
func (s *Service) ExplainAsk(rec review.Record) (exec.CommandSpec, error) {
	_, spec, err := s.askSpecFor(rec)
	return spec, err
}

func (s *Service) askSpecFor(rec review.Record) (review.Record, exec.CommandSpec, error) {
	eng, err := engine.For(rec.Engine)
	if err != nil {
		return rec, exec.CommandSpec{}, err
	}
	if err := askable(rec); err != nil {
		return rec, exec.CommandSpec{}, err
	}

	if rec.AskSessionID != "" {
		if spec, ok := eng.Resume(s.asAsk(rec), s.enginePaths(rec.ClaudeConfigDir)); ok {
			return rec, spec, nil
		}
	}
	rec.AskSessionID = eng.NewSessionID()
	return rec, eng.Ask(s.asAsk(rec), s.enginePaths(rec.ClaudeConfigDir)), nil
}

// AfterAsk records the session a question-and-answer launch left behind, then
// reads GitHub for anything the user had the agent post during it. A review
// submitted in the session archives the row, and a new pending review moves it to
// drafted.
//
// It writes onto the stored record rather than the one AskSpec returned. The row
// is not reviewing during the session, so another instance may have submitted,
// archived, or re-reviewed it meanwhile.
func (s *Service) AfterAsk(ctx context.Context, rec review.Record, childErr error) (review.Record, error) {
	current := s.latest(rec)
	current.AskStartedAt = rec.AskStartedAt
	current.AskSessionID = rec.AskSessionID
	if childErr != nil {
		current.Err = childErr.Error()
	}
	id, err := s.capture(s.asAsk(rec))
	if err != nil {
		current.Err = err.Error()
	} else if id != "" {
		current.AskSessionID = id
	}
	current = s.noteUsage(current, current.AskSessionID)

	switch current.State {
	case review.StateDrafted, review.StateReviewed, review.StateUnreviewed:
	case review.StateSubmitted:
		// The review is already on GitHub. Only the archive that waited for this
		// session is left.
		return s.Archive(ctx, current)
	default:
		return current, s.append(current)
	}
	decided, reviews, err := s.decide(ctx, current)
	if err != nil {
		current.Err = err.Error()
		return current, s.append(current)
	}
	// Decide reads a row with no new review of mine as unreviewed. After a Q&A
	// session that only means that the session posted nothing. The row keeps its
	// state. decide already keeps a reviewed row, so this rule matters for a
	// drafted one.
	if decided.State == review.StateUnreviewed {
		decided.State = current.State
		decided.ReviewID = current.ReviewID
	}
	return s.record(ctx, decided, reviews)
}

// latest is the index's copy of rec, or rec itself when the index cannot be read
// or no longer holds it.
func (s *Service) latest(rec review.Record) review.Record {
	records, err := s.Records()
	if err != nil {
		return rec
	}
	if i := slices.IndexFunc(records, func(r review.Record) bool { return r.ID == rec.ID }); i >= 0 {
		return records[i]
	}
	return rec
}

// asAsk is the record as an engine sees the question-and-answer session. Resume
// reads SessionID and CaptureSessionID reads StartedAt, and on the record both
// belong to the review session. The copy never reaches the index, because the
// record's own Effort is the level its review session resumes at.
func (s *Service) asAsk(rec review.Record) review.Record {
	rec.SessionID = rec.AskSessionID
	rec.StartedAt = rec.AskStartedAt
	rec.Effort = s.Config().Effort.Ask
	return rec
}

// Rereview readies a record to be reviewed again with --append or --overwrite.
// The caller launches it the way it launches a prepared record, in the mode
// given here.
//
// It re-snapshots the submitted reviews, because the record may be old and a
// launch that is not a resume does not. It drops the review session, because a
// fresh start is what passes the new flag. It first stops a background session
// the agent still holds. Otherwise the agent would hold that session for ever
// with no record naming it.
func (s *Service) Rereview(ctx context.Context, rec review.Record, intent review.Intent, mode review.Mode) (review.Record, error) {
	rearmed, err := s.rearm(ctx, rec, intent, mode)
	if err != nil {
		return rec, err
	}
	// The stored state is only as fresh as the last detection. The pull request
	// may have merged since. The check runs before the stop, so a refusal leaves a
	// background session running.
	pull, err := s.openPR(ctx, rec.Ref)
	if err != nil {
		return rec, err
	}
	rearmed.PRState = pull.State
	// The stop reads the mode the session was started in, not the new one.
	rec, ok := s.stopBackground(ctx, rec)
	if !ok {
		return s.recordErr(rec, errors.New(rec.Err))
	}
	rearmed, err = s.snapshot(ctx, rearmed)
	if err != nil {
		return s.recordErr(rec, err)
	}
	rearmed.BGID = ""
	if err := s.append(rearmed); err != nil {
		return rearmed, err
	}
	s.recordClear(rearmed)
	return rearmed, nil
}

// ExplainRereview is the command a re-review would run, without recording or
// stopping anything. It reads the pull request's state the way Rereview does, so
// the dry run refuses what the real run refuses.
func (s *Service) ExplainRereview(ctx context.Context, rec review.Record, intent review.Intent, mode review.Mode) (exec.CommandSpec, error) {
	rec, err := s.rearm(ctx, rec, intent, mode)
	if err != nil {
		return exec.CommandSpec{}, err
	}
	if _, err := s.openPR(ctx, rec.Ref); err != nil {
		return exec.CommandSpec{}, err
	}
	eng, err := engine.For(rec.Engine)
	if err != nil {
		return exec.CommandSpec{}, err
	}
	if err := checkDir(rec); err != nil {
		return exec.CommandSpec{}, err
	}
	rec.SessionID = startingSessionID(eng, mode)
	return s.startSpec(eng, rec)
}

// refuseInProgress refuses a record that another step may still be writing. The
// check reads the state rather than whether a background session is running,
// because another docket instance can hold an interactive session or be
// provisioning the clone.
func refuseInProgress(rec review.Record) error {
	if rec.InProgress() {
		return fmt.Errorf("%s is still %s", rec.Ref, rec.State)
	}
	return nil
}

// ErrClosed marks a refusal to review a pull request that merged or closed.
// Starting the review again cannot succeed.
var ErrClosed = errors.New("nothing left to review")

// RefuseClosed refuses to review a pull request that merged or closed.
func RefuseClosed(ref pr.Ref, state review.PRState) error {
	if state.Closed() {
		return fmt.Errorf("%s is %s, so there is %w", ref, state.Label(), ErrClosed)
	}
	return nil
}

// RefuseSubmit refuses a record that has no pending review docket may submit.
// Submittable refuses a pending draft only when its interactive session is open
// in a terminal.
func RefuseSubmit(rec review.Record) error {
	switch {
	case rec.Submittable():
		return nil
	case rec.HasPendingDraft():
		return fmt.Errorf("%s has a pending review, but its interactive session may still be using the clone; close it first", rec.Ref)
	default:
		return fmt.Errorf("%s is %s with no pending review to submit", rec.Ref, rec.State)
	}
}

// openPR reads the pull request and refuses it when it merged or closed.
func (s *Service) openPR(ctx context.Context, ref pr.Ref) (gh.PRInfo, error) {
	info, err := s.GH.PR(ctx, ref)
	if err != nil {
		return gh.PRInfo{}, err
	}
	return info, RefuseClosed(ref, info.State)
}

// rearm is the part of a re-review that writes nothing: the checks, and the
// fields a fresh start needs.
func (s *Service) rearm(ctx context.Context, rec review.Record, intent review.Intent, mode review.Mode) (review.Record, error) {
	if intent != review.IntentAppend && intent != review.IntentOverwrite {
		return rec, fmt.Errorf("a re-review appends or overwrites, not %q", intent)
	}
	if err := refuseInProgress(rec); err != nil {
		return rec, err
	}
	if mode == review.ModeBackground {
		if _, ok := engine.Background(rec.Engine); !ok {
			return rec, fmt.Errorf("%s cannot run a review in the background", rec.Engine)
		}
	}
	rec, _, err := s.freshAccount(ctx, rec)
	if err != nil {
		return rec, err
	}
	rec.Intent = intent
	rec.Mode = mode
	rec.Effort = reviewEffort(s.Config(), rec, "")
	rec.SessionID = ""
	rec.Err = ""
	rec.CloneInUse = false
	// The record is written before the launch that marks it reviewing. Until
	// then it must not read as drafted, or another instance could submit the
	// draft this review is about to replace.
	rec.State = review.StatePreparing
	rec.ReviewID = 0
	return rec, nil
}

// Submit turns the session's pending review into a submitted one and closes the
// record. It reads the outcome back off GitHub rather than assuming it. The
// submitted review is no longer pending, which is what Decide reads as this
// session's submission, so archiving and the tier-2 cleanup run through the path
// detection already uses. A review that blocks the pull request is handed back
// to the user's teams (handBack), and the Handoff says what that did.
func (s *Service) Submit(ctx context.Context, rec review.Record, event, body string) (review.Record, Handoff, error) {
	if !slices.Contains(review.SubmitEvents, event) {
		return rec, Handoff{}, fmt.Errorf("%q is not a review event; use one of %s", event, strings.Join(review.SubmitEvents, ", "))
	}
	if err := RefuseSubmit(rec); err != nil {
		return rec, Handoff{}, err
	}

	// The screen offers the same list, but it reads a login the service owns and
	// a fresh install has not cached one yet. Asking for it here is what makes
	// the refusal certain.
	me, err := s.Login(ctx)
	if err != nil {
		rec, err = s.recordErr(rec, err)
		return rec, Handoff{}, err
	}
	if !slices.Contains(review.SubmitEventsFor(rec.Author, me), event) {
		return rec, Handoff{}, fmt.Errorf("GitHub refuses an approval of your own pull request; submit %s as %s instead", rec.Ref, review.EventComment)
	}

	// A reviewing row's background session may have replaced or submitted this
	// draft since the poll last read GitHub. GitHub refuses a submit of either id
	// and leaves the review as it was. This check replaces GitHub's 404 or 422
	// with a refusal that says what docket does next.
	if rec.State == review.StateReviewing {
		reviews, err := s.GH.Reviews(ctx, rec.Ref)
		if err != nil {
			rec, err = s.recordErr(rec, err)
			return rec, Handoff{}, err
		}
		if review.PendingReviewID(reviews, me) != rec.ReviewID {
			return rec, Handoff{}, fmt.Errorf("%s's review %d is no longer pending; docket reads GitHub for %s again once its session ends its turn", rec.Ref, rec.ReviewID, rec.Ref)
		}
	}

	// The user is retrying, so drop what the last attempt recorded. Keeping it
	// would print the old failure under the row of a review that did go in.
	// recordErr writes a new one if this attempt fails too.
	rec.Err = ""
	if err := s.GH.SubmitReview(ctx, rec.Ref, rec.ReviewID, event, body); err != nil {
		rec, err = s.recordErr(rec, err)
		return rec, Handoff{}, err
	}
	handoff := s.handBack(ctx, rec, event, me)
	rec, err = s.detect(ctx, rec)
	// The handoff is already done when this read fails. The caller reports only
	// the error, so the error carries the handoff.
	if line := handoff.String(); err != nil && line != "" {
		err = fmt.Errorf("%w. %s", err, line)
	}
	return rec, handoff, err
}

// DraftBody reads the body of the record's pending review, which is the summary
// review-code posted with it. A review that is no longer on GitHub answers
// empty. Submit reports the missing review when the user tries it.
func (s *Service) DraftBody(ctx context.Context, rec review.Record) (string, error) {
	reviews, err := s.GH.Reviews(ctx, rec.Ref)
	if err != nil {
		return "", err
	}
	for _, r := range reviews {
		if r.ID == rec.ReviewID {
			return r.Body, nil
		}
	}
	return "", nil
}

// Refresh re-reads GitHub for a record whose session is over.
func (s *Service) Refresh(ctx context.Context, rec review.Record) (review.Record, error) {
	if err := refuseRefresh(rec); err != nil {
		return rec, err
	}
	// The user asked for a fresh read, so drop what the last attempt recorded.
	// detect writes a new Err through recordErr when this attempt fails too.
	rec.Err = ""
	return s.detect(ctx, rec)
}

// refuseRefresh refuses a record that a refresh must not read GitHub for. The
// poll owns a background review that is still running. A read in the middle of
// that session finds no draft yet. On a merged pull request, the archive that
// follows would stop the session and delete its clone.
func refuseRefresh(rec review.Record) error {
	if rec.InBackgroundSession() {
		return fmt.Errorf("%s is still reviewing in the background; docket reads GitHub for it when the session ends", rec.Ref)
	}
	if !detectable(rec) {
		return fmt.Errorf("%s is %s, so there is no session to read GitHub against", rec.Ref, rec.State)
	}
	return nil
}

// reviewEffort is the level rec's review session launches at. An engine outside
// engine.EffortNames launches with no level, so its record stores none.
func reviewEffort(cfg config.Config, rec review.Record, override string) string {
	if !slices.Contains(engine.EffortNames(), rec.Engine) {
		return ""
	}
	return cfg.Effort.ForReview(rec.OwnPR, override)
}

// ownPR reports whether the pull request is the signed-in user's own. An
// unknown login answers no, because passing --self on somebody else's pull
// request is the mistake worth avoiding.
func ownPR(author, me string) bool {
	return me != "" && strings.EqualFold(author, me)
}

// detectable reports whether a record has a session to measure GitHub against. A
// record that never launched carries a zero StartedAt and no PriorReviewIDs, and
// Decide then reads any earlier review of mine as this session's submission. An
// adopted record never launched a review either. adopt stamps its StartedAt and
// snapshots every submitted review, which gives it a window to measure against.
func detectable(rec review.Record) bool {
	switch rec.State {
	case review.StateReviewing, review.StateDrafted, review.StateSubmitted, review.StateUnreviewed, review.StateReviewed:
		return true
	default:
		return false
	}
}

func (s *Service) detect(ctx context.Context, rec review.Record) (review.Record, error) {
	decided, reviews, err := s.decide(ctx, rec)
	if err != nil {
		return s.recordErr(rec, err)
	}
	return s.record(ctx, decided, reviews)
}

// decide reads GitHub and works out where the review stands, writing nothing.
//
// It reads the pull request's state as well as its reviews, because record
// archives a row whose pull request merged or closed. The two reads are
// independent and run concurrently. A detection then takes about as long as one
// read.
func (s *Service) decide(ctx context.Context, rec review.Record) (review.Record, []review.GHReview, error) {
	me, err := s.Login(ctx)
	if err != nil {
		return rec, nil, err
	}
	type prRead struct {
		info gh.PRInfo
		err  error
	}
	pull := make(chan prRead, 1)
	go func() {
		info, err := s.GH.PR(ctx, rec.Ref)
		pull <- prRead{info: info, err: err}
	}()
	reviews, err := s.GH.Reviews(ctx, rec.Ref)
	read := <-pull
	if err != nil {
		return rec, nil, err
	}
	if read.err != nil {
		return rec, nil, read.err
	}

	rec.PRState = read.info.State
	rec.NotesPath = s.Config().NotesPath(rec.Ref.Org, rec.Ref.Repo, rec.Ref.Number)
	state, reviewID := review.Decide(reviews, me, rec.StartedAt, rec.PriorReviewIDs)
	// Decide cannot produce reviewed. It reads an adopted row with nothing new on
	// GitHub as unreviewed. Taking that state would drop the reviewed state that
	// adopt gave the row.
	if rec.State == review.StateReviewed && state == review.StateUnreviewed {
		return rec, reviews, nil
	}
	rec.State = state
	rec.ReviewID = reviewID
	return rec, reviews, nil
}

// record writes what decide worked out. It archives a review that went in, and a
// row whose pull request merged or closed with nothing pending.
func (s *Service) record(ctx context.Context, rec review.Record, reviews []review.GHReview) (review.Record, error) {
	if rec.Finished() {
		return s.Archive(ctx, rec)
	}
	if rec.State != review.StateSubmitted {
		return rec, s.append(rec)
	}
	rec.SubmittedAt = submittedAt(reviews, rec.ReviewID, s.now())
	if err := s.append(rec); err != nil {
		return rec, err
	}
	return s.Archive(ctx, rec)
}

// detectPolled reads GitHub for a record the poll found finished.
//
// A failure is kept on the record rather than written to the index. The poll
// comes back every few seconds and the record stays running until GitHub
// answers, so recording each failure would append the same event for as long as
// GitHub is unreachable. Nothing is lost: PollBackground hands these records
// straight to the screen, so the row still carries the error, and the next poll
// tries again.
func (s *Service) detectPolled(ctx context.Context, rec review.Record) review.Record {
	decided, reviews, err := s.decide(ctx, rec)
	if err != nil {
		rec.Err = err.Error()
		return rec
	}
	saved, err := s.record(ctx, decided, reviews)
	if err != nil {
		saved.Err = err.Error()
	}
	return saved
}

// Notes reads the review review-code wrote for a record. A file that is not
// there reports missing rather than failing: review-code writes it during the
// session, so a record that has not reached one yet simply has no notes.
func (s *Service) Notes(rec review.Record) (string, bool, error) {
	if rec.NotesPath == "" {
		return "", true, nil
	}
	data, err := os.ReadFile(rec.NotesPath)
	if os.IsNotExist(err) {
		return "", true, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read notes for %s: %w", rec.Ref, err)
	}
	return string(data), false, nil
}

// EditNotesSpec is the command that opens a record's notes in the user's editor.
func (s *Service) EditNotesSpec(rec review.Record) (exec.CommandSpec, error) {
	if rec.NotesPath == "" {
		return exec.CommandSpec{}, fmt.Errorf("%s has no notes path", rec.Ref)
	}
	return EditorSpec(os.Getenv("EDITOR"), rec.NotesPath), nil
}

// DefaultEditor opens the notes when the environment names no editor. vi is on
// every machine docket runs on.
const DefaultEditor = "vi"

// EditorSpec builds the command that opens path in editor, which is $EDITOR.
//
// The spec names no directory. The path is absolute, and the notes file may not
// exist yet. Pointing the child at its parent would fail to start the editor on
// exactly the record that has no notes to read.
func EditorSpec(editor, path string) exec.CommandSpec {
	if strings.TrimSpace(editor) == "" {
		editor = DefaultEditor
	}
	return shellSpec(editor, path)
}

// shellSpec runs line with arg after it. line is $EDITOR or $BROWSER, which is
// a shell command line rather than an executable and its arguments. git and
// crontab read $EDITOR the same way. Running it through sh accepts both
// "code --wait" and an executable whose path contains a space. arg is a
// positional parameter, so the shell never reads it as code.
func shellSpec(line, arg string) exec.CommandSpec {
	return exec.CommandSpec{
		Path: "sh",
		Args: []string{"-c", line + ` "$1"`, "sh", arg},
	}
}

// Archive cleans up what docket created and closes the record. It leaves
// review-code's notes file alone, because that is the part worth keeping.
//
// It ends the agent session first. Submitting is the ordinary end of a
// background review, and the agent goes on holding the session it ran until
// something stops it. Left alone, one session would be held per review.
//
// A session that is still working is left running. The user can open a drafted
// row's session and give it more work, and submitting the draft must not cut
// that work off. A session docket cannot read is left the same way.
//
// A stop that fails leaves the clone alone, and so does a session left running.
// Archiving is something docket does on its own once a review goes in, so there
// is nobody to weigh an agent that may still be writing against a directory
// removed under it. The record closes, and the directory stays for the user to
// deal with. Abandon makes the opposite call, because there the user asked.
//
// An archive requested from inside the record's clone waits. The session that
// asked is still running there. Removing the clone would delete the directory it
// works in. Stopping the record's session could end the caller. The record stays
// open with the reason. The session's exit, or r on its row, then archives it.
func (s *Service) Archive(ctx context.Context, rec review.Record) (review.Record, error) {
	if s.callerInClone(rec) {
		rec.Err = fmt.Sprintf("docket kept the clone at %s because a session is running in it. The review archives when that session ends in docket, or when you press r on its row afterwards", rec.Dir)
		rec.CloneInUse = true
		return rec, s.append(rec)
	}
	// The status line prints an archived row's Err, and the row is hidden once it
	// archives. A failure from an earlier step would read as this archive's.
	rec.Err = ""
	rec.CloneInUse = false
	rec, stopped := s.stopFinished(ctx, rec)
	if !stopped {
		at := s.now()
		rec.ArchivedAt = &at
		rec.State = review.StateArchived
		return rec, s.append(rec)
	}
	if err := s.cleanup(rec); err != nil {
		return s.recordErr(rec, err)
	}
	at := s.now()
	rec.ArchivedAt = &at
	rec.State = review.StateArchived
	return rec, s.append(rec)
}

// Abandon drops a review the user is done with. The record stays in the index.
//
// A stop that fails is recorded and the abandon goes on anyway. The user asked
// to be rid of this review, and a row that cannot be closed because its agent
// will not answer is worse than a directory deleted under one.
func (s *Service) Abandon(ctx context.Context, rec review.Record) (review.Record, error) {
	rec, _ = s.stopBackground(ctx, rec)
	if err := s.cleanup(rec); err != nil {
		return s.recordErr(rec, err)
	}
	rec.State = review.StateAbandoned
	return rec, s.append(rec)
}

// cleanup deletes the tier-2 clone. A tier-1 worktree belongs to review-code,
// which tears it down at its own session end. docket reports that worktree and
// never deletes it.
func (s *Service) cleanup(rec review.Record) error {
	if !rec.HasClone() {
		return nil
	}
	return s.Cloner.Remove(rec.Dir)
}

// callerInClone reports whether the agent session this service runs under works
// inside rec's clone. A tier-1 record has no directory of its own, so a match on
// the scratch directory would not say which record the caller belongs to.
func (s *Service) callerInClone(rec review.Record) bool {
	if s.CallerDir == "" || !rec.HasClone() {
		return false
	}
	rel, err := filepath.Rel(engine.RealPath(rec.Dir), engine.RealPath(s.CallerDir))
	return err == nil && filepath.IsLocal(rel)
}

// Reconcile re-runs detection on records left mid-session. It assumes this is the
// only docket instance. Another instance's session is still running against a
// record that reads as reviewing here, and finding that review submitted archives
// it, which deletes the clone that session is working in.
func (s *Service) Reconcile(ctx context.Context) ([]review.Record, error) {
	return s.detectWhere(ctx, func(rec review.Record) bool {
		return rec.State == review.StateReviewing && rec.Mode == review.ModeInteractive
	})
}

// RefreshAll re-reads GitHub for every record whose session is over, which is
// what the dashboard's refresh-everything key asks for.
//
// It skips a record whose clone is in use. The dashboard runs outside that
// clone, so the archive a refresh finishes would delete the directory the
// session works in. r on the row finishes it once the session ends.
func (s *Service) RefreshAll(ctx context.Context) ([]review.Record, error) {
	return s.detectWhere(ctx, func(rec review.Record) bool {
		return refuseRefresh(rec) == nil && !rec.CloneInUse
	})
}

// detectWhere re-reads GitHub for the records that match. A record whose
// detection fails carries the error detect recorded on it, so one unreachable
// pull request does not cost the user the rest of the list.
func (s *Service) detectWhere(ctx context.Context, match func(review.Record) bool) ([]review.Record, error) {
	records, err := s.Records()
	if err != nil {
		return nil, err
	}
	for i, rec := range records {
		if !match(rec) {
			continue
		}
		rec.Err = ""
		// detect returns the record with its error already recorded, so taking it
		// either way is what puts that error on the row.
		updated, _ := s.detect(ctx, rec)
		records[i] = updated
	}
	return records, nil
}

// append writes the record as one event. The event carries the whole record, so a
// folded record never depends on how many events came before it.
func (s *Service) append(rec review.Record) error {
	eventType, ok := review.EventForState(rec.State)
	if !ok {
		return fmt.Errorf("record %s has no event type for state %q", rec.ID, rec.State)
	}
	fields, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("encode record %s: %w", rec.ID, err)
	}
	return s.Store.Append(review.Event{ID: rec.ID, At: s.now(), Type: eventType, Fields: fields})
}

func (s *Service) fail(rec review.Record, plan Plan, cause error) (review.Record, Plan, error) {
	rec, _ = s.recordErr(rec, cause)
	return rec, plan, cause
}

// snapshot records my reviews on GitHub as a launch finds them, so that an
// older review of mine does not look like this session's.
func (s *Service) snapshot(ctx context.Context, rec review.Record) (review.Record, error) {
	me, reviews, err := s.myReviews(ctx, rec.Ref, s.Login)
	if err != nil {
		return rec, err
	}
	rec.PriorReviewIDs = review.PriorSubmittedIDs(reviews, me)
	rec.PriorPendingID = review.PendingReviewID(reviews, me)
	return rec, nil
}

// myReviews is the login docket compares authors against and every review on the
// pull request. login is Login, or peekLogin where nothing may be written.
func (s *Service) myReviews(ctx context.Context, ref pr.Ref, login func(context.Context) (string, error)) (string, []review.GHReview, error) {
	me, err := login(ctx)
	if err != nil {
		return "", nil, err
	}
	reviews, err := s.GH.Reviews(ctx, ref)
	if err != nil {
		return "", nil, err
	}
	return me, reviews, nil
}

func (s *Service) recordErr(rec review.Record, cause error) (review.Record, error) {
	rec.Err = cause.Error()
	if err := s.append(rec); err != nil {
		return rec, err
	}
	return rec, cause
}

func submittedAt(reviews []review.GHReview, id int64, fallback time.Time) *time.Time {
	for _, r := range reviews {
		if r.ID == id && r.SubmittedAt != nil {
			at := r.SubmittedAt.UTC()
			return &at
		}
	}
	return &fallback
}

// checkDir refuses a record whose working directory is not there. The clone
// behind a tier-2 review can be deleted from outside docket, and an agent
// started in a directory that is gone fails in its own way rather than docket's.
func checkDir(rec review.Record) error {
	if rec.Dir == "" {
		return fmt.Errorf("record %s has no directory to run in", rec.ID)
	}
	if info, err := os.Stat(rec.Dir); err != nil || !info.IsDir() {
		return fmt.Errorf("%s is gone; start the review again", rec.Dir)
	}
	return nil
}

// startingSessionID is the id a new record carries before it launches.
//
// A background session has none. claude refuses the --session-id a background
// start passes and mints its own, so an id minted here would name a session that
// never existed and a later resume would fail on it. The first poll fills the
// record in from what the agent reports.
func startingSessionID(eng engine.Engine, mode review.Mode) string {
	if mode == review.ModeBackground {
		return ""
	}
	return eng.NewSessionID()
}
