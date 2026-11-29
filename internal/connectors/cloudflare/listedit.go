package cloudflare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// This file adds members to (and removes them from) a mailing list, by
// changing that list's LIST_ variable on the list Worker. See
// docs/decisions/0020-adding-members-to-mailing-lists.md.
//
// Cloudflare has no "change one variable" call: saving a Worker's settings
// replaces ALL of its variables and other bindings at once. So, to be safe:
//  1. everything is read fresh, exactly as Cloudflare sends it;
//  2. only the one LIST_ variable is changed, and every other binding is
//     sent back byte for byte;
//  3. a Worker with a Secret is refused, because a secret's value can't be
//     read back, so it couldn't be sent back and would be lost;
//  4. afterwards everything is read again, and any difference other than
//     the one intended change is reported loudly.

// maxListBytes is the most a list variable may hold. Cloudflare limits each
// Text variable to 5 KB; staying a little under leaves room for one more.
const maxListBytes = 5000

// ErrListSecret means the list Worker has a Secret, so the tool won't save
// its settings (see the file comment).
var ErrListSecret = errors.New("the list Worker has a Secret, so the tool won't change its settings: a secret's value can't be read back, and saving would lose it")

// ListChange is a planned (or made) change to one list.
type ListChange struct {
	List     MailingList // the list, as it was before
	Email    string
	Add      bool   // true to add, false to remove
	Nothing  bool   // already the way it should be: nothing to do
	NewValue string // the variable's new value
}

// Describe says what the change does, e.g. "Add them to news@example.org
// (45 → 46 members)".
func (ch ListChange) Describe() string {
	if ch.Nothing {
		if ch.Add {
			return "Already on " + ch.List.Address + "; nothing to do."
		}
		return "Not on " + ch.List.Address + "; nothing to do."
	}
	n := len(ch.List.Members)
	if ch.Add {
		return fmt.Sprintf("Add them to %s (%d → %d members)", ch.List.Address, n, n+1)
	}
	return fmt.Sprintf("Remove them from %s (%d → %d members)", ch.List.Address, n, n-1)
}

// PlanListChange works out how to add email to (or remove it from) the list
// called name ("news" or "news@example.org"). READ-ONLY: it changes nothing.
func (c *Connector) PlanListChange(ctx context.Context, name, email string, add bool) (ListChange, error) {
	email = strings.ToLower(strings.TrimSpace(email))
	lists, err := c.client.LoadLists(ctx, c.cfg.AccountID, c.cfg.ZoneID)
	if err != nil {
		return ListChange{}, errors.New("couldn't read the mailing lists: " + err.Error())
	}
	l, ok := FindList(lists, name)
	switch {
	case !ok:
		return ListChange{}, fmt.Errorf("there's no %s@ mailing list in Cloudflare (no routing rule sends it to a Worker)", strings.TrimSuffix(name, "@"))
	case l.Secret:
		return ListChange{}, fmt.Errorf("%s is a Secret on the %q Worker, so the tool can't read or change it: make it a Text variable", l.Variable, l.Worker)
	case !l.Defined:
		return ListChange{}, fmt.Errorf("the %q Worker has no %s variable yet: add it in the Worker's settings (Variables and Secrets) first", l.Worker, l.Variable)
	}
	ch := ListChange{List: l, Email: email, Add: add}
	if l.Has(email) == add {
		ch.Nothing = true
		return ch, nil
	}
	var members []string
	if add {
		members = append(append(members, l.Members...), email)
	} else {
		for _, m := range l.Members {
			if m != email {
				members = append(members, m)
			}
		}
	}
	ch.NewValue = strings.Join(members, ", ")
	if len(ch.NewValue) > maxListBytes {
		return ch, fmt.Errorf("%s would be %d characters, over Cloudflare's limit of about 5,000 for one variable: the list needs splitting (see docs/decisions/0007-mailing-lists-in-worker-variables.md)", l.Variable, len(ch.NewValue))
	}
	return ch, nil
}

// ApplyListChange makes a planned change, then reads the Worker back to
// confirm it. It checks the list again first, so it never repeats or
// undoes anything. This CHANGES the list Worker.
func (c *Connector) ApplyListChange(ctx context.Context, ch ListChange) (string, error) {
	fresh, err := c.PlanListChange(ctx, ch.List.Address, ch.Email, ch.Add)
	if err != nil {
		return "", err
	}
	if fresh.Nothing {
		return fresh.Describe(), nil
	}
	ch = fresh
	worker, variable := ch.List.Worker, ch.List.Variable

	before, err := c.client.GetWorkerBindingsRaw(ctx, c.cfg.AccountID, worker)
	if err != nil {
		return "", err
	}
	after, err := replaceVariable(before, variable, ch.NewValue)
	if err != nil {
		return "", err
	}
	if err := c.client.PatchWorkerBindings(ctx, c.cfg.AccountID, worker, after); err != nil {
		if strings.Contains(err.Error(), "missing a permission") {
			return "", errors.New("Cloudflare refused to change the list Worker: the API token needs Workers Scripts: Edit (see docs/setup/cloudflare.md, step 1)")
		}
		return "", fmt.Errorf("couldn't change %s: %w", variable, err)
	}

	// Read it back: the list must have the change, and nothing else may
	// have changed.
	check, err := c.client.GetWorkerBindingsRaw(ctx, c.cfg.AccountID, worker)
	if err != nil {
		return "", fmt.Errorf("%s was saved, but it couldn't be read back to check it (%v): look at the %q Worker's Variables and Secrets in Cloudflare", variable, err, worker)
	}
	if problem := compareBindings(after, check); problem != "" {
		return "", fmt.Errorf("%s was saved, but the Worker doesn't look as expected: %s. Check the %q Worker's Variables and Secrets in Cloudflare", variable, problem, worker)
	}
	verb := "Added them to "
	if !ch.Add {
		verb = "Removed them from "
	}
	n := len(parseMembers(ch.NewValue))
	return fmt.Sprintf("%s%s (%s on the %q Worker, now %d members).", verb, ch.List.Address, variable, worker, n), nil
}

// binding is the part of a raw binding this file needs to look at.
type binding struct {
	Name string `json:"name"`
	Type string `json:"type"`
	Text string `json:"text"`
}

// replaceVariable returns bindings with variable's text set to value.
// Every other binding is returned exactly as it was. It refuses a Worker
// with a secret (see ErrListSecret).
func replaceVariable(bindings []json.RawMessage, variable, value string) ([]json.RawMessage, error) {
	out := make([]json.RawMessage, 0, len(bindings))
	found := false
	for _, raw := range bindings {
		var b binding
		if err := json.Unmarshal(raw, &b); err != nil {
			return nil, fmt.Errorf("couldn't understand the Worker's settings: %w", err)
		}
		if strings.Contains(b.Type, "secret") {
			return nil, ErrListSecret
		}
		if b.Name != variable {
			out = append(out, raw)
			continue
		}
		if b.Type != "plain_text" {
			return nil, fmt.Errorf("%s isn't a Text variable (it's %q), so the tool won't change it", variable, b.Type)
		}
		// Keep every other field of the binding; change only its text.
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, err
		}
		text, _ := json.Marshal(value)
		fields["text"] = text
		changed, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		out = append(out, changed)
		found = true
	}
	if !found {
		return nil, fmt.Errorf("the Worker has no %s variable", variable)
	}
	return out, nil
}

// compareBindings says how got differs from want (by name, type and, for
// Text variables, value), or "" when they match.
func compareBindings(want, got []json.RawMessage) string {
	index := func(raws []json.RawMessage) map[string]binding {
		m := map[string]binding{}
		for _, raw := range raws {
			var b binding
			if json.Unmarshal(raw, &b) == nil {
				m[b.Name] = b
			}
		}
		return m
	}
	w, g := index(want), index(got)
	var problems []string
	for name, wb := range w {
		gb, ok := g[name]
		switch {
		case !ok:
			problems = append(problems, name+" is missing")
		case gb.Type != wb.Type:
			problems = append(problems, fmt.Sprintf("%s is now %s, not %s", name, gb.Type, wb.Type))
		case wb.Type == "plain_text" && gb.Text != wb.Text:
			problems = append(problems, name+" doesn't have the expected value")
		}
	}
	for name := range g {
		if _, ok := w[name]; !ok {
			problems = append(problems, name+" appeared unexpectedly")
		}
	}
	return strings.Join(problems, "; ")
}
