package tui

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/yippieskippie24/aps-tools/internal/activity"
	"github.com/yippieskippie24/aps-tools/internal/config"
	"github.com/yippieskippie24/aps-tools/internal/connectors"
	"github.com/yippieskippie24/aps-tools/internal/lists"
	"github.com/yippieskippie24/aps-tools/internal/lists/liststest"
	"github.com/yippieskippie24/aps-tools/internal/secrets"
)

// listsDeps connects the app to the pretend sheet (Amy Able, Ned New) and
// a pretend Cloudflare with news@ and photos@, logging to a temporary
// folder.
func listsDeps(t *testing.T) (deps func() App, svc *liststest.Service, dir string) {
	t.Helper()
	svc = liststest.New()
	d := testDeps()
	dir = t.TempDir()
	d.ConfigPath = func() (string, error) { return filepath.Join(dir, "config.toml"), nil }
	d.Connectors = func(*config.Config, secrets.Store) []connectors.Connector {
		return []connectors.Connector{rosterSheet{fakeSheet{connectors.MemberStatus{State: connectors.StateOK, Summary: "Vetted."}}}, svc}
	}
	return func() App { return tall(t, New(d)) }, svc, dir
}

// do presses keys in order, running any background work each starts.
func do(t *testing.T, a App, keys ...string) App {
	t.Helper()
	for _, k := range keys {
		var cmd tea.Cmd
		a, cmd = press(t, a, k)
		a = settle(t, a, cmd)
	}
	return a
}

func TestListsScreen(t *testing.T) {
	app, svc, dir := listsDeps(t)
	a := do(t, app(), "5")
	if a.screen != screenLists || a.lists.ov == nil {
		t.Fatalf("5 should open the lists: screen %v, err %q", a.screen, a.lists.err)
	}
	view := a.View().Content
	for _, want := range []string{"Mailing lists", "news@", " all", "photos@", "Amy Able", "bo@example.com", "not on the sheet"} {
		if !strings.Contains(view, want) {
			t.Errorf("screen is missing %q:\n%s", want, view)
		}
	}

	// photos@ → Add people… → tick Ned → see the plan → make it.
	a = do(t, a, "down", "enter")
	if a.pop == nil || a.pop.title != "photos@example.org" {
		t.Fatalf("enter should open photos@'s actions: %+v", a.pop)
	}
	a = do(t, a, "1")
	if a.pop == nil || len(a.pop.checks) != 1 || a.pop.checks[0].label != "Ned New" {
		t.Fatalf("Add people should offer Ned (Amy's already on it): %+v", a.pop)
	}
	a = do(t, a, "x", "enter", "enter")
	if a.pop == nil || !strings.HasPrefix(a.pop.title, "Add 1 person to photos@") || !strings.Contains(strings.Join(a.pop.lines, "\n"), "destination address") {
		t.Fatalf("expected the plan: %+v", a.pop)
	}
	if slices.Contains(svc.ListMembers["photos"], "ned@example.com") {
		t.Fatal("changed before confirming")
	}
	a = do(t, a, "enter")
	if !slices.Contains(svc.ListMembers["photos"], "ned@example.com") || !strings.HasPrefix(a.flash, "✓") {
		t.Fatalf("not added: %v, flash %q", svc.ListMembers["photos"], a.flash)
	}
	log := activity.Open(filepath.Join(dir, activity.FileName))
	if lines, _ := log.Recent(5); len(lines) != 2 {
		t.Fatalf("activity log: %q", lines)
	}

	// Undo it from the same popup.
	a = do(t, a, "esc", "enter")
	if a.pop == nil || !strings.Contains(a.pop.items[3].label, "Undo the last change") || a.pop.items[3].off != "" {
		t.Fatalf("undo should be offered: %+v", a.pop.items[3])
	}
	a = do(t, a, "4", "enter")
	if !slices.Equal(svc.ListMembers["photos"], []string{"amy@example.com"}) {
		t.Fatalf("undo: %v (flash %q)", svc.ListMembers["photos"], a.flash)
	}
	if _, ok, _ := lists.HistoryNextTo(filepath.Join(dir, "x")).Last("photos@example.org"); !ok {
		t.Error("no list history")
	}
}

// Deleting a list with people on it needs its name typed.
func TestListsDeleteNeedsName(t *testing.T) {
	app, svc, _ := listsDeps(t)
	a := do(t, app(), "5", "down", "enter", "6")
	if a.pop == nil || a.pop.input == nil {
		t.Fatalf("expected the typed confirmation: %+v", a.pop)
	}
	a.pop.input.SetValue("wrong")
	a = do(t, a, "enter")
	if a.pop == nil || a.pop.inputErr == "" || svc.ListMembers["photos"] == nil {
		t.Fatal("deleted without the right name")
	}
	a.pop.input.SetValue("photos")
	a = do(t, a, "enter")
	if _, ok := svc.ListMembers["photos"]; ok {
		t.Fatalf("not deleted (flash %q)", a.flash)
	}

	// The all-members list can't be deleted.
	a = do(t, a, "esc", "up", "enter")
	if a.pop == nil || a.pop.items[5].off == "" {
		t.Fatal("deleting news@ should be off")
	}
}

// A member's popup shows their lists as tick boxes; unticking every one
// takes them off everything.
func TestMemberListsPopup(t *testing.T) {
	app, svc, _ := listsDeps(t)
	a := do(t, app(), "5", "right", "enter")
	if a.pop == nil || !strings.Contains(a.pop.title, "Amy Able") {
		t.Fatalf("enter on a member should open their popup: %+v", a.pop)
	}
	a = do(t, a, "2") // Mailing lists…
	if a.pop == nil || len(a.pop.checks) != 2 || !a.pop.checks[0].on || !a.pop.checks[1].on {
		t.Fatalf("expected both lists ticked: %+v", a.pop)
	}
	a = do(t, a, "a", "enter") // untick all, then on to Save
	if a.pop.items[0].off != "" || !strings.Contains(a.pop.items[0].label, "Take off 2 lists") {
		t.Fatalf("save: %+v", a.pop.items[0])
	}
	a = do(t, a, "enter", "enter")
	if slices.Contains(svc.ListMembers["news"], "amy@example.com") || slices.Contains(svc.ListMembers["photos"], "amy@example.com") {
		t.Fatalf("still on: %v", svc.ListMembers)
	}
}

// A pasted list of addresses (as Mail copies them) is understood.
func TestListsPaste(t *testing.T) {
	app, svc, _ := listsDeps(t)
	a := do(t, app(), "5", "down", "enter", "1")
	a = do(t, a, "down", "enter") // past Ned (and "Add", off until someone's ticked) to "Type or paste…"
	if a.pop == nil || a.pop.input == nil {
		t.Fatalf("expected the text box: %+v", a.pop)
	}
	m, _ := a.Update(tea.PasteMsg{Content: "Cy Example <cy@example.com>, dee@example.com"})
	a = m.(App)
	a = do(t, a, "enter")
	if a.pop == nil || !strings.HasPrefix(a.pop.title, "Add 2 people") {
		t.Fatalf("plan: %+v", a.pop)
	}
	a = do(t, a, "enter")
	if !slices.Contains(svc.ListMembers["photos"], "dee@example.com") {
		t.Fatalf("not added: %v", svc.ListMembers["photos"])
	}
}

// The member popup elsewhere has the list actions too.
func TestMemberActionsIncludeLists(t *testing.T) {
	a := New(testDeps())
	labels := []string{}
	for _, it := range a.memberActions(memberView{person: connectors.Person{Email: "amy@example.com"}}) {
		labels = append(labels, it.label)
	}
	got := strings.Join(labels, " | ")
	for _, want := range []string{"Mailing lists…", "Change their email address on every list…", "They've left APS"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
}
