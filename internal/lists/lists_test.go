package lists

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/yippieskippie24/aps-tools/internal/activity"
	"github.com/yippieskippie24/aps-tools/internal/connectors"
	"github.com/yippieskippie24/aps-tools/internal/connectors/cloudflare"
	"github.com/yippieskippie24/aps-tools/internal/lists/liststest"
)

func texts(p Plan) string {
	var out []string
	for _, s := range p.Steps {
		out = append(out, s.Text)
	}
	return strings.Join(out, " | ")
}

func logs(t *testing.T) (*activity.Log, *History) {
	dir := t.TempDir()
	return activity.Open(filepath.Join(dir, "activity.log")), OpenHistory(filepath.Join(dir, HistoryFile))
}

// Adding someone new to a list adds their destination address first; an
// unverified member gets a note.
func TestPlanMembers(t *testing.T) {
	svc := liststest.New()
	ctx := context.Background()
	p, err := PlanMembers(ctx, svc, "photos", []string{"new@example.com", "bo@example.com", "amy@example.com"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(p); got != "Add new@example.com as a destination address (Cloudflare emails them a link to verify it) | photos@example.org: add new@example.com, bo@example.com (1 → 3 members)" {
		t.Fatalf("steps: %s", got)
	}
	if p.Title != "Add 2 people to photos@example.org" {
		t.Fatalf("title %q", p.Title)
	}
	if len(p.Notes) != 2 || !strings.Contains(p.Notes[1], "bo@example.com hasn't verified") {
		t.Fatalf("notes %q", p.Notes)
	}
	log, hist := logs(t)
	if err := Run(ctx, svc, &p, log, hist); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(svc.ListMembers["photos"], "new@example.com") || p.Summary() != "2 changes made" {
		t.Fatalf("not run: %v, %s", svc.ListMembers["photos"], p.Summary())
	}
	lines, _ := log.Recent(10)
	if len(lines) != 2 {
		t.Fatalf("activity log: %q", lines)
	}

	nothing, _ := PlanMembers(ctx, svc, "photos", []string{"amy@example.com"}, nil)
	if nothing.Changes() != 0 {
		t.Fatalf("nothing to do, but: %s", texts(nothing))
	}
}

// A member's lists: tick boxes become additions and removals.
func TestPlanMemberLists(t *testing.T) {
	svc := liststest.New()
	p, err := PlanMemberLists(context.Background(), svc, "Amy@Example.com", []string{"news@example.org"})
	if err != nil || texts(p) != "Remove amy@example.com from photos@example.org" {
		t.Fatalf("%s, %v", texts(p), err)
	}
	p, _ = PlanMemberLists(context.Background(), svc, "cy@example.com", []string{"photos"})
	if !strings.HasPrefix(texts(p), "Add cy@example.com as a destination address") || !strings.HasSuffix(texts(p), "Add cy@example.com to photos@example.org") {
		t.Fatalf("new member: %s", texts(p))
	}
	if _, err := PlanMemberLists(context.Background(), svc, "amy@example.com", []string{"nope"}); err == nil {
		t.Fatal("unknown list allowed")
	}
}

// Offboarding takes them off everything, and their address if asked.
func TestPlanOffboard(t *testing.T) {
	svc := liststest.New()
	p, err := PlanOffboard(context.Background(), svc, "amy@example.com", true)
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(p); got != "Remove amy@example.com from news@example.org | Remove amy@example.com from photos@example.org | Remove amy@example.com as a destination address" {
		t.Fatalf("steps: %s", got)
	}
	log, hist := logs(t)
	if err := Run(context.Background(), svc, &p, log, hist); err != nil {
		t.Fatal(err)
	}
	if _, ok := svc.Dests["amy@example.com"]; ok || slices.Contains(svc.ListMembers["news"], "amy@example.com") {
		t.Fatal("not offboarded")
	}
}

// A new address replaces the old one on every list, after being added.
func TestPlanAddressChange(t *testing.T) {
	svc := liststest.New()
	p, err := PlanAddressChange(context.Background(), svc, "amy@example.com", "amy@new.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if got := texts(p); !strings.HasPrefix(got, "Add amy@new.example.com as a destination") || !strings.Contains(got, "On news@example.org, replace amy@example.com with amy@new.example.com") {
		t.Fatalf("steps: %s", got)
	}
	if _, err := PlanAddressChange(context.Background(), svc, "amy@example.com", "amy@example.com"); err == nil {
		t.Fatal("same address allowed")
	}
	none, _ := PlanAddressChange(context.Background(), svc, "zed@example.com", "z@example.com")
	if none.Changes() != 0 || len(none.Notes) != 1 {
		t.Fatalf("not on any list: %s %q", texts(none), none.Notes)
	}
}

// A failing step stops the run, and the rest are skipped and logged as
// not done.
func TestRunStopsAtFailure(t *testing.T) {
	svc := liststest.New()
	svc.Fail = "address"
	p, _ := PlanMembers(context.Background(), svc, "photos", []string{"new@example.com"}, nil)
	log, hist := logs(t)
	if err := Run(context.Background(), svc, &p, log, hist); err == nil {
		t.Fatal("expected a failure")
	}
	if p.Steps[0].Outcome != Failed || p.Steps[1].Outcome != Skipped || slices.Contains(svc.ListMembers["photos"], "new@example.com") {
		t.Fatalf("outcomes %v %v", p.Steps[0].Outcome, p.Steps[1].Outcome)
	}
	lines, _ := log.Recent(5)
	if len(lines) != 1 || !strings.Contains(lines[0], "FAILED") {
		t.Fatalf("log %q", lines)
	}
}

// Every change can be undone, and undoing again redoes it; a list changed
// since isn't touched.
func TestUndo(t *testing.T) {
	svc := liststest.New()
	ctx := context.Background()
	log, hist := logs(t)
	run := func(p Plan, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		if err := Run(ctx, svc, &p, log, hist); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := PlanUndo(ctx, svc, hist, "photos@example.org"); err == nil {
		t.Fatal("undo with no history")
	}
	run(PlanMembers(ctx, svc, "photos", []string{"bo@example.com"}, []string{"amy@example.com"}))
	run(PlanUndo(ctx, svc, hist, "photos@example.org"))
	if !slices.Equal(svc.ListMembers["photos"], []string{"amy@example.com"}) {
		t.Fatalf("undo: %v", svc.ListMembers["photos"])
	}
	run(PlanUndo(ctx, svc, hist, "photos@example.org")) // redo
	if !slices.Equal(svc.ListMembers["photos"], []string{"bo@example.com"}) {
		t.Fatalf("redo: %v", svc.ListMembers["photos"])
	}
	svc.ListMembers["photos"] = []string{"someone@example.com"} // changed by hand
	if _, err := PlanUndo(ctx, svc, hist, "photos@example.org"); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("overwrote a later change: %v", err)
	}

	// Deleting, then undoing, makes the list again with its members.
	run(PlanDelete(ctx, svc, "photos"))
	if _, ok := svc.ListMembers["photos"]; ok {
		t.Fatal("not deleted")
	}
	run(PlanUndo(ctx, svc, hist, "photos@example.org"))
	if !slices.Equal(svc.ListMembers["photos"], []string{"someone@example.com"}) {
		t.Fatalf("not made again: %v", svc.ListMembers["photos"])
	}

	// A new, empty list: undo deletes it.
	run(PlanCreate(ctx, svc, "walks", nil))
	if got, ok := svc.ListMembers["walks"]; !ok || len(got) != 0 {
		t.Fatalf("create: %v %v", got, ok)
	}
	run(PlanUndo(ctx, svc, hist, "walks@example.org"))
	if _, ok := svc.ListMembers["walks"]; ok {
		t.Fatal("undo of create didn't delete")
	}
}

// Deleting a list with members needs its name typed.
func TestPlanDelete(t *testing.T) {
	svc := liststest.New()
	p, err := PlanDelete(context.Background(), svc, "photos")
	if err != nil || p.Confirm != "photos" || p.Changes() != 1 {
		t.Fatalf("%+v, %v", p, err)
	}
	if _, err := PlanDelete(context.Background(), svc, "news"); err == nil {
		t.Fatal("all-members list deleted")
	}
}

// Pasted addresses in any form are understood.
func TestParseAddresses(t *testing.T) {
	good, bad := ParseAddresses("Amy Example <Amy@Example.com>, bo@example.com;\nnot-an@address, bo@example.com")
	if !slices.Equal(good, []string{"amy@example.com", "bo@example.com"}) || !slices.Equal(bad, []string{"not-an@address"}) {
		t.Fatalf("good %v bad %v", good, bad)
	}
}

// The overview names members from the sheet and counts who won't get mail.
func TestBuild(t *testing.T) {
	raw := []cloudflare.MailingList{
		{Address: "photos@example.org", Name: "photos", Members: []string{"zed@example.com", "amy@example.com"}, Defined: true},
		{Address: "news@example.org", Name: "news", Members: []string{"amy@example.com"}, Defined: true},
	}
	people := []connectors.DirectoryEntry{{Person: connectors.Person{Email: "amy@example.com", FirstName: "Amy", LastName: "Example"}}}
	out := build(raw, map[string]Status{"amy@example.com": Verified}, people, "news")
	if out[0].Name != "news" || !out[0].AllMembers {
		t.Fatalf("all-members list not first: %v", out[0].Name)
	}
	ph := out[1]
	if ph.Rows[0].Name != "Amy Example" || ph.Rows[1].Email != "zed@example.com" || ph.NotOnSheet != 1 || ph.Unverified != 1 {
		t.Fatalf("photos: %+v", ph)
	}
	if off := ph.OffSheet(); len(off) != 1 || off[0].Status != NotAdded {
		t.Fatalf("off sheet: %+v", off)
	}
}
