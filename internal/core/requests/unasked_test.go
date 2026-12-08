package requests

import (
	"slices"
	"testing"

	"github.com/haacked/docket/internal/core/review"
)

// unaskedPR is a team pull request the user reviewed at reviewedAt whose head
// moved since and that nobody asked the user to review again. It carries no
// count of what landed.
func unaskedPR(p PR) Candidate {
	return Candidate{PR: p, Changes: Changes{ReviewedAt: reviewedAt}}
}

// withUnasked adds cs to the rows the first team's check found unasked, and
// adds the team o/team when f has none.
func withUnasked(f Fetched, cs ...Candidate) Fetched {
	if len(f.Teams) == 0 {
		f.Teams = []Team{{Slug: "o/team", Members: members}}
	}
	f.Teams = slices.Clone(f.Teams)
	f.Teams[0].Unasked = cs
	return f
}

// The section shows by default, so p does not toggle it.
func TestTheNotRequestedKindHoldsNoReReviewCandidates(t *testing.T) {
	if NotRequested.Rereviews() {
		t.Error("NotRequested.Rereviews() = true, want false")
	}
}

func TestGroupPutsAnUnaskedPullRequestInItsOwnSection(t *testing.T) {
	f := withUnasked(teamAsked(), unaskedPR(by(request("o", "r", 1, 0), "alice")))

	kind, _ := place(t, Group(f, nil), 1)

	if kind != NotRequested {
		t.Errorf("section = %d, want NotRequested", kind)
	}
}

// The default refresh does not look for re-review candidates. The unasked
// rows show all the same.
func TestGroupListsTheUnaskedRowsWithoutReReviewCandidates(t *testing.T) {
	f := withUnasked(teamAsked(), unaskedPR(request("o", "r", 1, 0)), unaskedPR(request("o", "r", 2, 0)))

	list := Group(f, nil)

	if got := numbers(rowsIn(t, list, NotRequested)); len(got) != 2 {
		t.Errorf("unasked rows = %v, want #1 and #2", got)
	}
	if list.Rereview {
		t.Error("Rereview = true, want false, because the refresh did not look for candidates")
	}
}

func TestGroupCarriesTheReviewTimeOntoAnUnaskedRow(t *testing.T) {
	c := unaskedPR(request("o", "r", 1, 0))

	_, row := place(t, Group(withUnasked(teamAsked(), c), nil), 1)

	if row.Changes != c.Changes {
		t.Errorf("changes = %+v, want %+v", row.Changes, c.Changes)
	}
}

// The row names the team whose search listed it, as a team's other rows do.
func TestGroupNamesTheTeamOnAnUnaskedRow(t *testing.T) {
	f := withUnasked(Fetched{Login: me, Teams: []Team{{Slug: "o/one"}, {Slug: "o/two"}}})
	f.Teams[1].Unasked = []Candidate{unaskedPR(request("o", "r", 1, 0))}

	_, row := place(t, Group(f, nil), 1)

	if row.Team != "o/two" || row.AskedMe() {
		t.Errorf("team = %q, want o/two", row.Team)
	}
}

// The screen hides drafts until d. Group keeps them, so the screen can count
// them in the section's heading.
func TestGroupKeepsADraftUnaskedPullRequest(t *testing.T) {
	p := request("o", "r", 1, 0)
	p.IsDraft = true

	kind, row := place(t, Group(withUnasked(teamAsked(), unaskedPR(p)), nil), 1)

	if kind != NotRequested || !row.IsDraft {
		t.Errorf("#1 is in section %d with draft %v, want the unasked section and a draft", kind, row.IsDraft)
	}
}

// A pull request appears once, because marks and the cursor key on it. The
// unasked section wins over the candidate sections, which come after it.
func TestGroupListsAnUnaskedPullRequestThatIsAlsoACandidateOnlyAsUnasked(t *testing.T) {
	for _, inOrg := range []bool{false, true} {
		p := by(request("o", "r", 1, 0), "alice")
		f := withCandidates(withUnasked(teamAsked(), unaskedPR(p)), candidate(p, inOrg))

		kind, row := place(t, Group(f, nil), 1)

		if kind != NotRequested {
			t.Errorf("in org %v: section = %d, want NotRequested", inOrg, kind)
		}
		if row.Changes.Commits != 0 || row.Changes.ForcePushes != 0 {
			t.Errorf("in org %v: changes = %+v, want no count", inOrg, row.Changes)
		}
	}
}

// Every section before it wins over the unasked section.
func TestGroupListsAnUnaskedPullRequestAnEarlierSearchListedOnlyUnderThatSearch(t *testing.T) {
	tests := []struct {
		name string
		f    func(p PR) Fetched
		want Kind
	}{
		{"asked of me", func(p PR) Fetched { return Fetched{Login: me, Mine: []PR{p}} }, Yours},
		{"asked of a team and needing a reviewer", func(p PR) Fetched { return teamAsked(p) }, NeedsReviewer},
		{"asked of a team and covered by a member", func(p PR) Fetched { return teamAsked(assigned(p, "bob")) }, Covered},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := by(request("o", "r", 1, 0), "carol")

			kind, _ := place(t, Group(withUnasked(tt.f(p), unaskedPR(p)), nil), 1)

			if kind != tt.want {
				t.Errorf("section = %d, want %d", kind, tt.want)
			}
		})
	}
}

// enter on a row with an open record resumes it, so the row carries the record
// like every other row. The row stays in its section after the user starts a
// review from it.
func TestGroupAttachesTheOpenRecordToAnUnaskedRow(t *testing.T) {
	p := request("o", "r", 1, 0)
	records := []review.Record{record("rec-1", p.Ref, review.StateReviewing)}

	kind, row := place(t, Group(withUnasked(teamAsked(), unaskedPR(p)), records), 1)

	if kind != NotRequested {
		t.Errorf("section = %s, want NotRequested", kindNames[kind])
	}
	if row.State != review.StateReviewing || row.RecordID != "rec-1" {
		t.Errorf("row = state %q, record %q, want reviewing and rec-1", row.State, row.RecordID)
	}
}

// A team request the user is assigned to goes to Yours, but an unasked one stays
// in its own section, because nobody asked the user to review it again.
func TestGroupKeepsAnUnaskedRowTheUserIsAssignedToInItsSection(t *testing.T) {
	p := assigned(request("o", "r", 1, 0), me)

	kind, _ := place(t, Group(withUnasked(teamAsked(), unaskedPR(p)), nil), 1)

	if kind != NotRequested {
		t.Errorf("section = %s, want NotRequested", kindNames[kind])
	}
}

// Two searches can spell one repository in different letter case, as after a
// rename. The pull request still appears once, in the unasked section.
func TestGroupListsAnUnaskedPullRequestACandidateRespellsOnlyAsUnasked(t *testing.T) {
	p := by(request("o", "r", 1, 0), "alice")
	respelled := p
	respelled.Ref.Org, respelled.Ref.Repo = "O", "R"
	f := withCandidates(withUnasked(teamAsked(), unaskedPR(p)), candidate(respelled, true))

	kind, _ := place(t, Group(f, nil), 1)

	if kind != NotRequested {
		t.Errorf("section = %d, want NotRequested", kind)
	}
}
