package accounts

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/haacked/docket/internal/tui/msg"
)

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	}
	return tea.KeyPressMsg{Code: rune(s[0]), Text: s}
}

func sent(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		t.Fatal("the key sent nothing")
	}
	return cmd()
}

// loaded is the screen showing max at the head, over its limit, with the next
// review under automation, and claude's default login last.
func loaded() Model {
	return New(Styles{}).Load().SetRotation([]Row{
		{Dir: "/opt/claude-max", Label: "me@home.example Max", Until: time.Date(2026, 12, 19, 3, 0, 0, 0, time.Local)},
		{Dir: "/opt/claude-automation", Next: true},
		{Dir: ""},
	}, nil)
}

func TestEnterMakesTheSelectedAccountTheDefault(t *testing.T) {
	m := loaded()
	m, _ = m.Update(key("j"))

	m, cmd := m.Update(key("enter"))

	if got, ok := sent(t, cmd).(msg.UseAccount); !ok || got.Dir != "/opt/claude-automation" {
		t.Errorf("sent %#v, want UseAccount for the automation account", got)
	}
	if !m.Busy {
		t.Error("the screen is not waiting on the save")
	}
}

// claude's default login has no config dir, and the root resolves the empty
// dir to it.
func TestEnterOnClaudesDefaultLoginSendsAnEmptyDir(t *testing.T) {
	m := loaded()
	m, _ = m.Update(key("G"))

	_, cmd := m.Update(key("enter"))

	if got, ok := sent(t, cmd).(msg.UseAccount); !ok || got.Dir != "" {
		t.Errorf("sent %#v, want UseAccount with no dir", got)
	}
}

func TestASecondEnterWhileSavingSendsNothing(t *testing.T) {
	m := loaded()
	m, _ = m.Update(key("enter"))

	_, cmd := m.Update(key("enter"))

	if cmd != nil {
		t.Errorf("a second enter sent %#v while the first saves", cmd())
	}
}

func TestEnterBeforeTheRotationLoadsSendsNothing(t *testing.T) {
	m := New(Styles{}).Load()

	m, cmd := m.Update(key("enter"))

	if cmd != nil || m.Busy {
		t.Errorf("enter on an empty screen sent %v and left busy = %v", cmd, m.Busy)
	}
}

func TestEscGoesBackToTheDashboard(t *testing.T) {
	_, cmd := loaded().Update(key("esc"))

	if got, ok := sent(t, cmd).(msg.Goto); !ok || got.Screen != msg.Dashboard {
		t.Errorf("sent %#v, want Goto the dashboard", got)
	}
}

func TestTheCursorStaysOnTheRows(t *testing.T) {
	m := loaded()
	for range 5 {
		m, _ = m.Update(key("j"))
	}
	if m.Cursor != 2 {
		t.Errorf("cursor = %d after moving past the end, want 2", m.Cursor)
	}
	for range 5 {
		m, _ = m.Update(key("k"))
	}
	if m.Cursor != 0 {
		t.Errorf("cursor = %d after moving past the top, want 0", m.Cursor)
	}
}

// A reload with fewer accounts keeps the cursor on a row.
func TestAShorterRotationPullsTheCursorBack(t *testing.T) {
	m := loaded()
	m, _ = m.Update(key("G"))

	m = m.SetRotation([]Row{{Dir: "/opt/claude-max"}}, nil)

	if m.Cursor != 0 {
		t.Errorf("cursor = %d, want 0", m.Cursor)
	}
}

func TestTheRowsSayWhichAccountIsTheDefaultWhichRunsNextAndWhichIsLimited(t *testing.T) {
	m := loaded()
	m.Width = 200

	view := ansi.Strip(m.View())

	for _, want := range []string{
		"> 1. /opt/claude-max (me@home.example Max) default · over its usage limit until Dec 19 3:00 AM",
		"  2. /opt/claude-automation next review",
		"  3. default (claude's own login)",
	} {
		if !strings.Contains(view, want) {
			t.Errorf("view lacks %q:\n%s", want, view)
		}
	}
}

func TestAFailedReadShowsOnTheScreen(t *testing.T) {
	m := New(Styles{}).Load().SetRotation(nil, errors.New("read limits.jsonl: permission denied"))

	if view := ansi.Strip(m.View()); !strings.Contains(view, "read limits.jsonl: permission denied") {
		t.Errorf("view lacks the error:\n%s", view)
	}
}
