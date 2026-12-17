package newreview

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/haacked/docket/internal/core/config"
)

var levels = config.EffortLevels

// ctrlE is the key that cycles the review's effort.
var ctrlE = tea.KeyPressMsg{Code: 'e', Mod: tea.ModCtrl}

func TestCtrlECyclesTheEffortAndWrapsBackToTheConfig(t *testing.T) {
	m := typed(model(), typedURL)
	if m.Effort != "" {
		t.Fatalf("effort = %q, want the screen to start on the config's level", m.Effort)
	}

	for _, want := range append(levels, "") {
		m, _ = m.Update(ctrlE)
		if m.Effort != want {
			t.Fatalf("effort = %q, want %q", m.Effort, want)
		}
	}
	if m.Input.Value() != typedURL {
		t.Errorf("field = %q, want ctrl+e kept out of it", m.Input.Value())
	}
}

func TestTheEffortReachesTheIntent(t *testing.T) {
	m, _ := typed(model(), typedURL).Update(ctrlE)
	m, _ = m.Update(ctrlE)

	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := sent(t, cmd).Effort; got != "medium" {
		t.Errorf("effort = %q, want medium", got)
	}
}

func TestTheScreenShowsTheEffort(t *testing.T) {
	m := typed(model(), typedURL)
	if view := m.View(); !strings.Contains(view, "by config") || !strings.Contains(view, "ctrl+e") {
		t.Errorf("view does not show the effort or its key:\n%s", view)
	}

	m, _ = m.Update(ctrlE)
	if view := m.View(); !strings.Contains(view, "Effort low") {
		t.Errorf("view does not show the chosen level:\n%s", view)
	}
}

// The override belongs to one review, so the next review starts on the
// config's level again.
func TestResetDropsTheEffort(t *testing.T) {
	m, _ := typed(model(), typedURL).Update(ctrlE)

	if m = m.Reset(); m.Effort != "" {
		t.Errorf("effort after a reset = %q, want the config's level", m.Effort)
	}
}

// The screen keeps the override while it asks what to do with an existing
// review, so append and overwrite run at the chosen level.
func TestTheEffortCarriesThroughTheChoiceStep(t *testing.T) {
	m, _ := typed(model(), typedURL).Update(ctrlE)
	m = m.SetExisting(*choosing().Existing)

	m, _ = m.Update(ctrlE)
	if view := m.View(); !strings.Contains(view, "Effort medium") {
		t.Errorf("the choice step does not show the chosen level:\n%s", view)
	}
	_, cmd := m.Update(press("a"))
	if got := sent(t, cmd).Effort; got != "medium" {
		t.Errorf("effort = %q, want medium", got)
	}
}

// A re-review takes its level from config.toml, so the screen offers no
// override for one.
func TestAReReviewOffersNoEffort(t *testing.T) {
	m, _ := rereviewing().Update(ctrlE)

	if m.Effort != "" {
		t.Errorf("effort = %q, want ctrl+e ignored on a re-review", m.Effort)
	}
	if view := m.View(); strings.Contains(view, "ctrl+e") {
		t.Errorf("a re-review offers an effort it would not use:\n%s", view)
	}
	_, cmd := m.Update(press("o"))
	if got := sent(t, cmd).Effort; got != "" {
		t.Errorf("effort = %q, want none sent for a re-review", got)
	}
}

// open starts a session about the notes, which runs at the ask level.
func TestOpenSaysItIgnoresTheOverride(t *testing.T) {
	m, _ := typed(model(), typedURL).Update(ctrlE)
	m = m.SetExisting(*choosing().Existing)

	if view := m.View(); !strings.Contains(view, "open runs at the ask level") {
		t.Errorf("the choice step does not say open ignores the override:\n%s", view)
	}
}

// codex's reviewers read their effort from their own agent files, so the screen
// neither offers the key nor sends a level for codex. A move back to claude
// sends the chosen level again, the way the background choice comes back.
func TestCodexTakesNoEffort(t *testing.T) {
	m, _ := typed(model(), typedURL).Update(ctrlE)
	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	if m.Engine != "codex" {
		t.Fatalf("engine = %q, want codex", m.Engine)
	}

	if view := m.View(); !strings.Contains(view, "codex takes no effort") {
		t.Errorf("view does not say codex takes no effort:\n%s", view)
	}
	m, _ = m.Update(ctrlE)
	if m.Effort != "low" {
		t.Errorf("effort = %q, want ctrl+e refused for codex", m.Effort)
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := sent(t, cmd).Effort; got != "" {
		t.Errorf("effort sent for codex = %q, want none", got)
	}

	m, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyTab})
	_, cmd = m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := sent(t, cmd).Effort; got != "low" {
		t.Errorf("effort sent after moving back to claude = %q, want low", got)
	}
}
