package account

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	automation = "/Users/me/.claude-automation"
	personal   = "/Users/me/.claude-personal"
	work       = "/Users/me/.claude-work"
	// defaultAccount is claude's own account, which runs with CLAUDE_CONFIG_DIR
	// unset.
	defaultAccount = ""
)

var t0 = time.Date(2026, 10, 22, 9, 0, 0, 0, time.UTC)

// at is a moment a number of minutes after t0.
func at(minutes int) time.Time { return t0.Add(time.Duration(minutes) * time.Minute) }

// The user's own setup: an automation account first, and the default account
// as the fallback.
func TestPickReturnsToAnEarlierAccountOnceItsLimitResets(t *testing.T) {
	accounts := []string{automation, defaultAccount}
	t1 := at(0)
	var limits []Limit

	if got := Pick(accounts, nil, limits, t1.Add(-time.Hour)); got.Account != automation || got.Limited() {
		t.Fatalf("with no limits, pick = %+v, want the automation account", got)
	}

	limits = append(limits, Limit{Account: automation, At: t1, Until: t1.Add(5 * time.Hour)})
	if got := Pick(accounts, nil, limits, t1.Add(time.Minute)); got.Account != defaultAccount || got.Limited() {
		t.Fatalf("after automation hit its limit, pick = %+v, want the default account", got)
	}

	if got := Pick(accounts, nil, limits, t1.Add(5*time.Hour)); got.Account != automation || got.Limited() {
		t.Fatalf("after automation's limit reset, pick = %+v, want the automation account again", got)
	}
}

func TestPickTakesTheAccountThatResetsFirstWhenEveryAccountIsLimited(t *testing.T) {
	accounts := []string{automation, defaultAccount}
	limits := []Limit{
		{Account: automation, At: at(0), Until: at(7 * 24 * 60)},
		{Account: defaultAccount, At: at(10), Until: at(10 + 5*60)},
	}

	got := Pick(accounts, nil, limits, at(20))

	if got.Account != defaultAccount {
		t.Errorf("account = %q, want the default account, whose limit resets first", got.Account)
	}
	if !got.Until.Equal(at(10 + 5*60)) {
		t.Errorf("until = %v, want the default account's reset %v", got.Until, at(10+5*60))
	}
	if !got.Limited() {
		t.Error("a pick with every account limited does not report itself limited")
	}
}

// claude can refuse an account twice before docket moves off it, and the second
// refusal can report a later reset. The account stays limited until the later
// one.
func TestPickReadsAnAccountsResetAsTheLatestOfItsLimits(t *testing.T) {
	accounts := []string{automation, personal}
	limits := []Limit{
		{Account: automation, At: at(0), Until: at(60)},
		{Account: automation, At: at(5), Until: at(7 * 24 * 60)},
		{Account: personal, At: at(10), Until: at(5 * 60)},
	}

	got := Pick(accounts, nil, limits, at(30))

	if want := (Choice{Account: personal, Until: at(5 * 60)}); got.Account != want.Account || !got.Until.Equal(want.Until) {
		t.Errorf("pick = %+v, want %+v", got, want)
	}
}

func TestPickWithNoAccountsChoosesNothing(t *testing.T) {
	for name, accounts := range map[string][]string{"nil": nil, "empty": {}} {
		t.Run(name, func(t *testing.T) {
			limits := []Limit{{Account: automation, At: at(0), Until: at(60)}}

			if got := Pick(accounts, nil, limits, at(1)); got != (Choice{}) {
				t.Errorf("pick = %+v, want the zero choice", got)
			}
		})
	}
}

func TestPickWithASingleAccount(t *testing.T) {
	accounts := []string{defaultAccount}
	limits := []Limit{{Account: defaultAccount, At: at(0), Until: at(60)}}

	for _, tc := range []struct {
		name string
		now  time.Time
		want Choice
	}{
		{name: "under its limit", now: at(61), want: Choice{Account: defaultAccount}},
		{name: "over its limit", now: at(30), want: Choice{Account: defaultAccount, Until: at(60)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Pick(accounts, nil, limits, tc.now)

			if got.Account != tc.want.Account || !got.Until.Equal(tc.want.Until) {
				t.Errorf("pick = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// Each case lists the accounts in priority order. The pick is the first account
// that is under its limits, whichever account hit a limit most recently.
func TestPickTakesTheFirstAccountUnderItsLimits(t *testing.T) {
	accounts := []string{automation, defaultAccount, work}
	for _, tc := range []struct {
		name   string
		limits []Limit
		now    time.Time
		want   string
	}{
		{
			name: "no limits at all",
			now:  at(0),
			want: automation,
		},
		{
			name: "limits that have all reset",
			limits: []Limit{
				{Account: automation, At: at(0), Until: at(10)},
				{Account: defaultAccount, At: at(20), Until: at(30)},
			},
			now:  at(60),
			want: automation,
		},
		{
			name: "the first account is limited",
			limits: []Limit{
				{Account: automation, At: at(0), Until: at(600)},
			},
			now:  at(1),
			want: defaultAccount,
		},
		{
			name: "a later account is limited",
			limits: []Limit{
				{Account: defaultAccount, At: at(0), Until: at(600)},
			},
			now:  at(1),
			want: automation,
		},
		{
			name: "only the last account is free",
			limits: []Limit{
				{Account: automation, At: at(0), Until: at(600)},
				{Account: defaultAccount, At: at(5), Until: at(600)},
			},
			now:  at(10),
			want: work,
		},
		{
			name: "the most recently limited account has reset",
			limits: []Limit{
				{Account: work, At: at(0), Until: at(600)},
				{Account: automation, At: at(10), Until: at(20)},
			},
			now:  at(30),
			want: automation,
		},
		{
			name: "an earlier account reset while a later one is still limited",
			limits: []Limit{
				{Account: automation, At: at(0), Until: at(20)},
				{Account: defaultAccount, At: at(10), Until: at(600)},
			},
			now:  at(30),
			want: automation,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Pick(accounts, nil, tc.limits, tc.now)

			if got.Account != tc.want || got.Limited() {
				t.Errorf("pick = %+v, want %q under its limits", got, tc.want)
			}
		})
	}
}

// config.toml can drop an account that docket recorded a limit for. That limit
// must neither block an account docket runs nor offer a reset for an account
// docket no longer runs.
func TestPickIgnoresLimitsOnAccountsOutsideTheRotation(t *testing.T) {
	accounts := []string{automation, defaultAccount, work}

	t.Run("for the order", func(t *testing.T) {
		limits := []Limit{
			{Account: automation, At: at(0), Until: at(600)},
			{Account: personal, At: at(20), Until: at(600)},
		}

		if got := Pick(accounts, nil, limits, at(30)); got.Account != defaultAccount || got.Limited() {
			t.Errorf("pick = %+v, want the default account, the first one under its limits", got)
		}
	})

	t.Run("for the reset", func(t *testing.T) {
		limits := []Limit{
			{Account: automation, At: at(0), Until: at(500)},
			{Account: defaultAccount, At: at(1), Until: at(400)},
			{Account: work, At: at(2), Until: at(300)},
			{Account: personal, At: at(3), Until: at(100)},
		}

		got := Pick(accounts, nil, limits, at(10))

		if got.Account != work || !got.Until.Equal(at(300)) {
			t.Errorf("pick = %+v, want work until %v", got, at(300))
		}
	})
}

// A limit whose reset is the current moment no longer counts.
func TestALimitEndsAtItsReset(t *testing.T) {
	limits := []Limit{{Account: automation, At: at(0), Until: at(60)}}

	for _, tc := range []struct {
		name string
		now  time.Time
		want bool
	}{
		{name: "before the reset", now: at(59), want: true},
		{name: "at the reset", now: at(60), want: false},
		{name: "after the reset", now: at(61), want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Limited(automation, Login{}, limits, tc.now); got != tc.want {
				t.Errorf("limited = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLimitedReadsOnlyTheAccountItIsAsked(t *testing.T) {
	limits := []Limit{
		{Account: automation, At: at(0), Until: at(600)},
		{Account: work, At: at(0), Until: at(10)},
	}

	for _, tc := range []struct {
		account string
		want    bool
	}{
		{account: automation, want: true},
		{account: defaultAccount, want: false},
		{account: work, want: false},
		{account: personal, want: false},
	} {
		t.Run(tc.account, func(t *testing.T) {
			if got := Limited(tc.account, Login{}, limits, at(30)); got != tc.want {
				t.Errorf("limited = %v, want %v", got, tc.want)
			}
		})
	}
}

// One of several limits for an account is enough, whatever order they come in.
func TestLimitedCountsAnyLimitThatHasNotReset(t *testing.T) {
	limits := []Limit{
		{Account: defaultAccount, At: at(5), Until: at(600)},
		{Account: defaultAccount, At: at(0), Until: at(10)},
	}

	if !Limited(defaultAccount, Login{}, limits, at(30)) {
		t.Error("an account with one limit still in force reads as free")
	}
}

func TestChoiceIsLimitedOnlyWithAReset(t *testing.T) {
	if (Choice{Account: automation}).Limited() {
		t.Error("a choice with no reset reads as limited")
	}
	if !(Choice{Account: automation, Until: at(60)}).Limited() {
		t.Error("a choice with a reset reads as free")
	}
}

func TestLoadAMissingFileHoldsNoLimits(t *testing.T) {
	limits, err := Load(filepath.Join(t.TempDir(), "limits.jsonl"))

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(limits) != 0 {
		t.Errorf("limits = %+v, want none", limits)
	}
}

func TestAppendCreatesTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.jsonl")

	if err := Append(path, Limit{Account: automation, At: at(0), Until: at(60)}); err != nil {
		t.Fatalf("Append: %v", err)
	}

	if _, err := os.Stat(path); err != nil {
		t.Errorf("the file is not there: %v", err)
	}
}

func TestAppendThenLoadReturnsTheLimitsInOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.jsonl")
	want := []Limit{
		{Account: automation, At: at(0), Until: at(7 * 24 * 60)},
		{Account: defaultAccount, At: at(30).Add(722 * time.Millisecond), Until: at(30 + 5*60)},
		{Account: automation, At: at(45), Until: at(90)},
	}
	for _, limit := range want {
		if err := Append(path, limit); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	got, err := Load(path)

	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("loaded %d limits, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i].Account != want[i].Account || !got[i].At.Equal(want[i].At) || !got[i].Until.Equal(want[i].Until) {
			t.Errorf("limit %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestAppendWritesOneLinePerLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.jsonl")
	for range 3 {
		if err := Append(path, Limit{Account: automation, At: at(0), Until: at(60)}); err != nil {
			t.Fatalf("Append: %v", err)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasSuffix(string(data), "\n") {
		t.Errorf("the file does not end in a newline:\n%s", data)
	}
	if lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n"); len(lines) != 3 {
		t.Errorf("the file has %d lines, want 3:\n%s", len(lines), data)
	}
}

// One bad write must not hide the limits around it, or docket would send new
// sessions back to an account claude has refused.
func TestLoadSkipsLinesItCannotParse(t *testing.T) {
	for _, tc := range []struct {
		name string
		bad  string
	}{
		{name: "a blank line", bad: ""},
		{name: "whitespace", bad: "   \t"},
		{name: "not json", bad: "this is not json"},
		{name: "a write cut short", bad: `{"account":"/Users/me/.claude-automation","at":"2026-10-`},
		{name: "a time that does not parse", bad: `{"account":"","at":"yesterday","until":"tomorrow"}`},
		{name: "a run of zero bytes", bad: strings.Repeat("\x00", 512)},
		{name: "a line longer than a scanner's buffer", bad: strings.Repeat("x", 200<<10)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "limits.jsonl")
			if err := Append(path, Limit{Account: automation, At: at(0), Until: at(60)}); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.WriteString(tc.bad + "\n"); err != nil {
				t.Fatal(err)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
			if err := Append(path, Limit{Account: defaultAccount, At: at(10), Until: at(70)}); err != nil {
				t.Fatal(err)
			}

			got, err := Load(path)

			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if len(got) != 2 || got[0].Account != automation || got[1].Account != defaultAccount {
				t.Errorf("limits = %+v, want the automation limit and then the default account's", got)
			}
		})
	}
}

var (
	// team is the PostHog seat. The user signs both the automation dir and the
	// default account in to it.
	team = Login{AccountUUID: "4f6f73cc-a2c3-4aef-adfd-615b0d6ede86", OrganizationUUID: "b94d544b-7e01-43e9-9fa2-0f99539bc5d1"}
	// ownOrg is the same person's account in another organization.
	ownOrg = Login{AccountUUID: team.AccountUUID, OrganizationUUID: "2bb69dd2-45b3-40ef-80fe-d40827cc4cd5"}
)

// Two config dirs signed in to one login share that login's limits. claude
// refuses both once either is over a limit.
func TestALimitBlocksEveryDirSignedInToItsLogin(t *testing.T) {
	accounts := []string{automation, defaultAccount, personal}
	logins := map[string]Login{automation: team, defaultAccount: team, personal: ownOrg}
	limits := []Limit{{Account: defaultAccount, Login: team, At: at(0), Until: at(600)}}

	if !Limited(automation, team, limits, at(30)) {
		t.Error("automation reads as free although the default account's login is over its limit")
	}
	if got := Pick(accounts, logins, limits, at(30)); got.Account != personal || got.Limited() {
		t.Errorf("pick = %+v, want personal, the one dir signed in to another login", got)
	}
}

// The user can /login the default account to another login after claude
// refused it. The old limit belongs to the old login.
func TestADirSignedInToAnotherLoginSinceTheLimitIsFree(t *testing.T) {
	accounts := []string{defaultAccount, automation}
	logins := map[string]Login{defaultAccount: ownOrg, automation: team}
	limits := []Limit{{Account: defaultAccount, Login: team, At: at(0), Until: at(600)}}

	if Limited(defaultAccount, ownOrg, limits, at(30)) {
		t.Error("the default account reads as limited by a limit on the login it left")
	}
	got := Pick(accounts, logins, limits, at(30))
	if got.Account != defaultAccount || got.Limited() {
		t.Errorf("pick = %+v, want the default account under its limits", got)
	}
}

// A limit docket recorded before it read logins, or for a dir whose login it
// could not read, matches by dir.
func TestALimitMatchesByDirWhenEitherLoginIsUnknown(t *testing.T) {
	for _, tc := range []struct {
		name    string
		limit   Limit
		account string
		login   Login
		want    bool
	}{
		{name: "an old limit on the same dir", limit: Limit{Account: defaultAccount}, account: defaultAccount, login: team, want: true},
		{name: "an old limit on another dir with the same login", limit: Limit{Account: defaultAccount}, account: automation, login: team, want: false},
		{name: "a dir whose login is unknown", limit: Limit{Account: automation, Login: team}, account: automation, login: Login{}, want: true},
		{name: "another dir whose login is unknown", limit: Limit{Account: automation, Login: team}, account: defaultAccount, login: Login{}, want: false},
		{name: "a limit with only an account id on its own dir", limit: Limit{Account: automation, Login: Login{AccountUUID: team.AccountUUID}}, account: automation, login: team, want: true},
		{name: "a limit with only an account id on another dir", limit: Limit{Account: automation, Login: Login{AccountUUID: team.AccountUUID}}, account: defaultAccount, login: team, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.limit.At, tc.limit.Until = at(0), at(600)

			if got := Limited(tc.account, tc.login, []Limit{tc.limit}, at(30)); got != tc.want {
				t.Errorf("limited = %v, want %v", got, tc.want)
			}
		})
	}
}

// Once a login's limit resets, the first dir signed in to it is free again,
// wherever the other login sits in the order.
func TestPickReturnsToALoginAfterItsLimitResets(t *testing.T) {
	for _, tc := range []struct {
		name     string
		accounts []string
	}{
		{name: "the limited login first", accounts: []string{automation, defaultAccount, personal}},
		{name: "the limited login around the other", accounts: []string{automation, personal, defaultAccount}},
		{name: "the other login first", accounts: []string{personal, automation, defaultAccount}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logins := map[string]Login{automation: team, defaultAccount: team, personal: ownOrg}
			limits := []Limit{{Account: defaultAccount, Login: team, At: at(0), Until: at(10)}}

			if got := Pick(tc.accounts, logins, limits, at(30)); got.Account != tc.accounts[0] || got.Limited() {
				t.Errorf("pick = %+v, want %q, the first account", got, tc.accounts[0])
			}
		})
	}
}

// A limit on a dir that the user has since signed in to another login applies
// to no dir in the rotation. It must not block that dir.
func TestPickIgnoresALimitThatAppliesToNoDirInTheRotation(t *testing.T) {
	accounts := []string{automation, personal}
	logins := map[string]Login{automation: team, personal: ownOrg}
	other := Login{AccountUUID: "ef2621bd-2fb9-4866-8453-6b8e4875b115", OrganizationUUID: "2bb69dd2-45b3-40ef-80fe-d40827cc4cd5"}
	limits := []Limit{
		{Account: automation, Login: team, At: at(0), Until: at(600)},
		{Account: personal, Login: other, At: at(20), Until: at(600)},
	}

	if got := Pick(accounts, logins, limits, at(30)); got.Account != personal || got.Limited() {
		t.Errorf("pick = %+v, want personal, whose old login's limit is not its own", got)
	}
}

func TestAppendWritesTheLoginAndOmitsAnUnknownOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "limits.jsonl")
	for _, limit := range []Limit{
		{Account: automation, Login: team, At: at(0), Until: at(60)},
		{Account: defaultAccount, At: at(1), Until: at(61)},
	} {
		if err := Append(path, limit); err != nil {
			t.Fatal(err)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if want := `"login":{"account_uuid":"` + team.AccountUUID + `","organization_uuid":"` + team.OrganizationUUID + `"}`; !strings.Contains(lines[0], want) {
		t.Errorf("line = %s, want it to hold %s", lines[0], want)
	}
	if strings.Contains(lines[1], "login") {
		t.Errorf("line = %s, want no login for a dir whose login is unknown", lines[1])
	}

	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Login != team || got[1].Login != (Login{}) {
		t.Errorf("limits = %+v, want the team login and then none", got)
	}
}

// writeConfig writes a claude .claude.json holding body and returns its path.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".claude.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReadLoginReadsTheAccountAndTheOrganization(t *testing.T) {
	path := writeConfig(t, `{"numStartups":3,"oauthAccount":{"accountUuid":"`+team.AccountUUID+`","emailAddress":"me@example.com","organizationUuid":"`+team.OrganizationUUID+`"}}`)

	if got := ReadLogin(path); got != team {
		t.Errorf("login = %+v, want %+v", got, team)
	}
}

// Without both ids docket cannot tell two logins apart. It treats the dir's
// login as unknown.
func TestReadLoginKnowsNoLoginWithoutBothIDs(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "no path", path: ""},
		{name: "a missing file", path: filepath.Join(t.TempDir(), ".claude.json")},
		{name: "a file that does not parse", path: writeConfig(t, `{"oauthAccount":{"accountUuid":"`)},
		{name: "a dir that never signed in", path: writeConfig(t, `{"numStartups":1}`)},
		{name: "no organization", path: writeConfig(t, `{"oauthAccount":{"accountUuid":"`+team.AccountUUID+`"}}`)},
		{name: "an empty account", path: writeConfig(t, `{"oauthAccount":{"accountUuid":"","organizationUuid":"`+team.OrganizationUUID+`"}}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReadLogin(tc.path); got != (Login{}) {
				t.Errorf("login = %+v, want none", got)
			}
		})
	}
}

func TestRecheckIsZeroWhenThePickIsTheFirstAccount(t *testing.T) {
	accounts := []string{automation, defaultAccount}
	limits := []Limit{{Account: defaultAccount, At: at(0), Until: at(60)}}

	if got := Pick(accounts, nil, limits, at(10)).Recheck; !got.IsZero() {
		t.Errorf("recheck = %v, want zero, because a reset cannot move the pick off the first account", got)
	}
}

// The pick moves back to an earlier account when that account's limit resets.
// A limit on an account after the pick does not move it.
func TestRecheckIsTheSoonestResetAheadOfThePick(t *testing.T) {
	accounts := []string{automation, personal, work, defaultAccount}
	limits := []Limit{
		{Account: automation, At: at(0), Until: at(300)},
		{Account: personal, At: at(0), Until: at(120)},
		{Account: defaultAccount, At: at(0), Until: at(30)},
	}

	got := Pick(accounts, nil, limits, at(10))

	if got.Account != work {
		t.Fatalf("pick = %+v, want the work account", got)
	}
	if !got.Recheck.Equal(at(120)) {
		t.Errorf("recheck = %v, want the personal account's reset %v", got.Recheck, at(120))
	}
}

func TestRecheckIsThePickedResetWhenEveryAccountIsLimited(t *testing.T) {
	accounts := []string{automation, defaultAccount}
	limits := []Limit{
		{Account: automation, At: at(0), Until: at(600)},
		{Account: defaultAccount, At: at(0), Until: at(90)},
	}

	if got := Pick(accounts, nil, limits, at(10)).Recheck; !got.Equal(at(90)) {
		t.Errorf("recheck = %v, want the soonest reset %v", got, at(90))
	}
}

func TestNameWritesTheHomeDirectoryAsATilde(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	cases := map[string]string{
		"":                                 "default",
		filepath.Join(home, ".claude-max"): "~/.claude-max",
		"/opt/claude":                      "/opt/claude",
	}
	for dir, want := range cases {
		if got := Name(dir); got != want {
			t.Errorf("Name(%q) = %q, want %q", dir, got, want)
		}
	}
}

func TestReadProfileReadsTheEmailAndThePlan(t *testing.T) {
	for _, tc := range []struct {
		kind string
		want string
	}{
		{kind: "claude_max", want: "me@example.com Max"},
		{kind: "claude_team", want: "me@example.com Team"},
		{kind: "", want: "me@example.com"},
		{kind: "enterprise", want: "me@example.com"},
	} {
		path := writeConfig(t, `{"oauthAccount":{"emailAddress":"me@example.com","organizationType":"`+tc.kind+`"}}`)

		if got := ReadProfile(path).Label(); got != tc.want {
			t.Errorf("%q: label = %q, want %q", tc.kind, got, tc.want)
		}
	}
}

// Without an email the plan alone does not say which login a dir holds.
func TestAProfileWithoutAnEmailHasNoLabel(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{name: "no path", path: ""},
		{name: "a missing file", path: filepath.Join(t.TempDir(), ".claude.json")},
		{name: "a file that does not parse", path: writeConfig(t, `{"oauthAccount":{"emailAddress":"`)},
		{name: "a dir that never signed in", path: writeConfig(t, `{"numStartups":1}`)},
		{name: "a plan alone", path: writeConfig(t, `{"oauthAccount":{"organizationType":"claude_max"}}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ReadProfile(tc.path).Label(); got != "" {
				t.Errorf("label = %q, want none", got)
			}
		})
	}
}

func TestNamesFallBackToTheDir(t *testing.T) {
	names := Names{personal: "me@example.com Max"}

	if got := names.Of(personal); got != "me@example.com Max" {
		t.Errorf("name = %q, want the profile", got)
	}
	if got := names.Of(defaultAccount); got != "default" {
		t.Errorf("name = %q, want default", got)
	}
	if got := Names(nil).Of("/opt/claude-max"); got != "/opt/claude-max" {
		t.Errorf("name = %q, want the dir", got)
	}
}

// cleared is a clear line for dir, signed in to login, made at moment.
func cleared(dir string, login Login, moment time.Time) Limit {
	return Limit{Clear: true, Account: dir, Login: login, At: moment}
}

func TestAClearReleasesAnEarlierLimitOnItsLogin(t *testing.T) {
	accounts := []string{automation, personal}
	logins := map[string]Login{automation: team, personal: ownOrg}
	limits := []Limit{
		{Account: automation, Login: team, At: at(0), Until: at(600)},
		cleared(automation, team, at(10)),
	}

	if Limited(automation, team, limits, at(30)) {
		t.Error("automation reads as limited although a later clear released its login")
	}
	if got := Pick(accounts, logins, limits, at(30)); got.Account != automation || got.Limited() {
		t.Errorf("pick = %+v, want automation under its limits", got)
	}
}

// claude can refuse an account after a reading found it under its limits. The
// refusal is newer evidence than the clear.
func TestAClearLeavesALimitRecordedAfterIt(t *testing.T) {
	limits := []Limit{
		cleared(automation, team, at(10)),
		{Account: automation, Login: team, At: at(20), Until: at(600)},
	}

	if !Limited(automation, team, limits, at(30)) {
		t.Error("a clear released a limit that claude recorded after it")
	}
}

func TestAClearAtTheLimitsOwnTimeReleasesIt(t *testing.T) {
	limits := []Limit{
		{Account: automation, Login: team, At: at(10), Until: at(600)},
		cleared(automation, team, at(10)),
	}

	if Limited(automation, team, limits, at(30)) {
		t.Error("a clear at the limit's own time left the limit in force")
	}
}

// The user's max and automation logins share an account UUID and differ by
// organization. claude counts their usage apart, so a clear on one says nothing
// about the other.
func TestAClearOnOneOrganizationLeavesTheOtherLimited(t *testing.T) {
	for _, tc := range []struct {
		name             string
		freed, held      Login
		freeDir, heldDir string
	}{
		{name: "a clear on the team seat", freed: team, held: ownOrg, freeDir: automation, heldDir: personal},
		{name: "a clear on the own organization", freed: ownOrg, held: team, freeDir: personal, heldDir: automation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := []Limit{
				{Account: automation, Login: team, At: at(0), Until: at(600)},
				{Account: personal, Login: ownOrg, At: at(0), Until: at(600)},
				cleared(tc.freeDir, tc.freed, at(10)),
			}

			if Limited(tc.freeDir, tc.freed, limits, at(30)) {
				t.Errorf("%s reads as limited after its own clear", tc.freeDir)
			}
			if !Limited(tc.heldDir, tc.held, limits, at(30)) {
				t.Errorf("%s reads as free after a clear on the other organization", tc.heldDir)
			}
		})
	}
}

// claude counts usage per login. A reading through one dir answers for every
// dir signed in to the same login.
func TestAClearReleasesEveryDirSignedInToItsLogin(t *testing.T) {
	limits := []Limit{
		{Account: defaultAccount, Login: team, At: at(0), Until: at(600)},
		cleared(automation, team, at(10)),
	}

	for _, dir := range []string{automation, defaultAccount} {
		if Limited(dir, team, limits, at(30)) {
			t.Errorf("%q reads as limited although a clear released its login", dir)
		}
	}
}

// A clear whose login docket could not read cannot show that it is about the
// login a limit counts against. Releasing that limit would also free every
// other dir signed in to the login.
func TestAClearWithAnUnknownLoginLeavesAKnownLoginsLimit(t *testing.T) {
	for name, login := range map[string]Login{
		"no login":           {},
		"only an account id": {AccountUUID: team.AccountUUID},
		"only an org id":     {OrganizationUUID: team.OrganizationUUID},
	} {
		t.Run(name, func(t *testing.T) {
			limits := []Limit{
				{Account: automation, Login: team, At: at(0), Until: at(600)},
				cleared(automation, login, at(10)),
			}

			if !Limited(automation, team, limits, at(30)) {
				t.Error("a clear with an unknown login released a limit on a known login")
			}
			if !Limited(defaultAccount, team, limits, at(30)) {
				t.Error("a clear with an unknown login freed another dir on the limited login")
			}
		})
	}
}

// A limit recorded before docket read logins counts against its dir. A clear on
// that dir releases it, whatever login the clear carries.
func TestAClearMatchesAnOldLimitByDir(t *testing.T) {
	for _, tc := range []struct {
		name  string
		clear Limit
		want  bool
	}{
		{name: "a clear on the same dir with a login", clear: cleared(automation, team, at(10)), want: false},
		{name: "a clear on the same dir with no login", clear: cleared(automation, Login{}, at(10)), want: false},
		{name: "a clear on another dir with the same login", clear: cleared(defaultAccount, team, at(10)), want: true},
		{name: "a clear on another dir with no login", clear: cleared(defaultAccount, Login{}, at(10)), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limits := []Limit{{Account: automation, At: at(0), Until: at(600)}, tc.clear}

			if got := Limited(automation, team, limits, at(30)); got != tc.want {
				t.Errorf("limited = %v, want %v", got, tc.want)
			}
		})
	}
}

// A clear line is evidence about a limit, never a limit of its own, whatever its
// until says.
func TestAClearLineIsNeverALimit(t *testing.T) {
	clear := cleared(automation, team, at(0))
	clear.Until = at(600)

	if Limited(automation, team, []Limit{clear}, at(30)) {
		t.Error("a clear line with an until reads as a limit")
	}
}

// run-review.py reads until from every line and skips a line without one. An
// older docket reads a clear line as a limit with a zero until, which has
// already reset.
func TestAClearLineHasNoUntil(t *testing.T) {
	line, err := json.Marshal(cleared(automation, team, at(10)))
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["until"]; ok {
		t.Errorf("clear line = %s, want no until key", line)
	}
	if got := string(fields["clear"]); got != "true" {
		t.Errorf("clear line = %s, want \"clear\":true", line)
	}

	path := filepath.Join(t.TempDir(), "limits.jsonl")
	if err := Append(path, cleared(automation, team, at(10))); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(got) != 1 || !got[0].Clear || got[0].Account != automation || got[0].Login != team || !got[0].At.Equal(at(10)) {
		t.Errorf("loaded %+v, want the clear back", got)
	}
}

// A limit line keeps the shape older readers expect.
func TestALimitLineHasAnUntilAndNoClear(t *testing.T) {
	line, err := json.Marshal(Limit{Account: automation, Login: team, At: at(0), Until: at(60)})
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["until"]; !ok {
		t.Errorf("limit line = %s, want an until key", line)
	}
	if _, ok := fields["clear"]; ok {
		t.Errorf("limit line = %s, want no clear key", line)
	}
}

// docket appends a clear only when it changes what the rotation reads, so the
// log grows only then.
func TestWouldClearOnlyWhenALimitInForceIsReleased(t *testing.T) {
	inForce := Limit{Account: automation, Login: team, At: at(0), Until: at(600)}
	for _, tc := range []struct {
		name   string
		login  Login
		limits []Limit
		want   bool
	}{
		{name: "no limits", login: team, want: false},
		{name: "a limit that has reset", login: team, limits: []Limit{{Account: automation, Login: team, At: at(0), Until: at(20)}}, want: false},
		{name: "a limit an earlier clear already released", login: team, limits: []Limit{inForce, cleared(automation, team, at(5))}, want: false},
		{name: "a limit recorded after the clear", login: team, limits: []Limit{{Account: automation, Login: team, At: at(15), Until: at(600)}}, want: false},
		{name: "a limit on another organization", login: team, limits: []Limit{{Account: automation, Login: ownOrg, At: at(0), Until: at(600)}}, want: false},
		{name: "a limit on a known login and a clear with none", login: Login{}, limits: []Limit{inForce}, want: false},
		{name: "a limit on another dir with no login", login: team, limits: []Limit{{Account: personal, At: at(0), Until: at(600)}}, want: false},
		{name: "only a clear", login: team, limits: []Limit{cleared(automation, team, at(5))}, want: false},
		{name: "a limit in force on the same login", login: team, limits: []Limit{inForce}, want: true},
		{name: "a limit in force at the clear's own time", login: team, limits: []Limit{{Account: automation, Login: team, At: at(10), Until: at(600)}}, want: true},
		{name: "a limit in force on another dir of the same login", login: team, limits: []Limit{{Account: defaultAccount, Login: team, At: at(0), Until: at(600)}}, want: true},
		{name: "an old limit on the same dir", login: team, limits: []Limit{{Account: automation, At: at(0), Until: at(600)}}, want: true},
		{name: "a released limit beside one still in force", login: team, limits: []Limit{inForce, cleared(automation, team, at(5)), {Account: automation, Login: team, At: at(7), Until: at(600)}}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := WouldClear(automation, tc.login, at(10), tc.limits, at(30)); got != tc.want {
				t.Errorf("WouldClear = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestLimitedUntilIsZeroWhenNoLimitApplies(t *testing.T) {
	limits := []Limit{{Account: personal, At: at(0), Until: at(60)}}

	if got := LimitedUntil(automation, Login{}, limits); !got.IsZero() {
		t.Errorf("LimitedUntil = %v, want zero for an account no limit names", got)
	}
}

func TestLimitedUntilIsTheLatestResetOfTheLimitsThatApply(t *testing.T) {
	limits := []Limit{
		{Account: automation, At: at(0), Until: at(300)},
		{Account: automation, At: at(10), Until: at(60)},
		{Account: personal, At: at(0), Until: at(900)},
	}

	if got := LimitedUntil(automation, Login{}, limits); !got.Equal(at(300)) {
		t.Errorf("LimitedUntil = %v, want %v", got, at(300))
	}
}

// The account command shows each account's limit, so a released limit must
// not show.
func TestLimitedUntilSkipsALimitAClearReleased(t *testing.T) {
	limits := []Limit{
		{Account: automation, At: at(0), Until: at(300)},
		{Account: automation, At: at(5), Clear: true},
	}

	if got := LimitedUntil(automation, Login{}, limits); !got.IsZero() {
		t.Errorf("LimitedUntil = %v, want zero after the clear", got)
	}
}

// claude counts usage per login, so a limit recorded through one dir shows on
// every dir signed in to the same login.
func TestLimitedUntilReadsALimitRecordedThroughATwinDir(t *testing.T) {
	seat := Login{AccountUUID: "4f6f73cc-a2c3-4aef-adfd-615b0d6ede86", OrganizationUUID: "b94d544b-7e01-43e9-9fa2-0f99539bc5d1"}
	limits := []Limit{{Account: automation, Login: seat, At: at(0), Until: at(300)}}

	if got := LimitedUntil(work, seat, limits); !got.Equal(at(300)) {
		t.Errorf("LimitedUntil = %v, want %v through the shared login", got, at(300))
	}
}
