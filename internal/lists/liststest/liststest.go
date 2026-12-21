// Package liststest is a pretend Cloudflare for testing code that manages
// mailing lists (internal/lists and the app), without the network.
package liststest

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/yippieskippie24/aps-tools/internal/connectors"
	"github.com/yippieskippie24/aps-tools/internal/connectors/cloudflare"
)

// Service is a pretend Cloudflare: lists by name, and destination
// addresses (true = verified). It does the arithmetic the real connector
// does, without the network. It's also a connectors.Connector (with the
// Cloudflare connector's ID), so lists.Find finds it.
type Service struct {
	// ListMembers holds each list's members, by name ("news").
	ListMembers map[string][]string
	// Dests holds the destination addresses: true when verified.
	Dests map[string]bool
	// Fail makes a step fail when it's about this list name, "create" or
	// "address".
	Fail string
}

// New is a pretend account with news@ (amy, verified; bo, not verified)
// and photos@ (amy).
func New() *Service {
	return &Service{
		ListMembers: map[string][]string{
			"news":   {"amy@example.com", "bo@example.com"},
			"photos": {"amy@example.com"},
		},
		Dests: map[string]bool{"amy@example.com": true, "bo@example.com": false},
	}
}

// Name, MembersList and Domain are as the real connector reports them.
func (f *Service) Name() string        { return "Mailing list (Cloudflare)" }
func (f *Service) MembersList() string { return "news" }
func (f *Service) Domain() string      { return "example.org" }

// Lists returns every list, sorted by name.
func (f *Service) Lists(context.Context) ([]cloudflare.MailingList, error) {
	var names []string
	for n := range f.ListMembers {
		names = append(names, n)
	}
	slices.Sort(names)
	var out []cloudflare.MailingList
	for _, n := range names {
		out = append(out, f.list(n))
	}
	return out, nil
}

func (f *Service) list(n string) cloudflare.MailingList {
	return cloudflare.MailingList{Address: n + "@example.org", Name: n, Worker: "lists", Variable: cloudflare.ListVariable(n),
		Members: slices.Clone(f.ListMembers[n]), Defined: true, Enabled: true}
}

// Destinations returns the destination addresses.
func (f *Service) Destinations(context.Context) ([]cloudflare.Address, error) {
	var out []cloudflare.Address
	for e, v := range f.Dests {
		a := cloudflare.Address{ID: e, Email: e}
		if v {
			a.Verified = "2026-01-01"
		}
		out = append(out, a)
	}
	return out, nil
}

// PlanListEdit plans adding and removing members, like the real one.
func (f *Service) PlanListEdit(_ context.Context, name string, add, remove []string) (cloudflare.ListEdit, error) {
	name = strings.SplitN(name, "@", 2)[0]
	if _, ok := f.ListMembers[name]; !ok {
		return cloudflare.ListEdit{}, errors.New("no such list")
	}
	l := f.list(name)
	e := cloudflare.ListEdit{List: l}
	for _, m := range l.Members {
		if slices.Contains(remove, m) {
			e.Remove = append(e.Remove, m)
		} else {
			e.Members = append(e.Members, m)
		}
	}
	for _, a := range add {
		if !slices.Contains(e.Members, a) {
			e.Add = append(e.Add, a)
			e.Members = append(e.Members, a)
		}
	}
	return e, nil
}

func (f *Service) failing(what string) error {
	if f.Fail != "" && strings.Contains(what, f.Fail) {
		return errors.New("Cloudflare said no")
	}
	return nil
}

// ApplyListEdit plans again, then changes the list (unless Fail says no).
func (f *Service) ApplyListEdit(ctx context.Context, e cloudflare.ListEdit) (string, cloudflare.ListEdit, error) {
	fresh, err := f.PlanListEdit(ctx, e.List.Name, e.Add, e.Remove)
	if err == nil {
		err = f.failing(e.List.Name)
	}
	if err != nil {
		return "", fresh, err
	}
	f.ListMembers[e.List.Name] = fresh.Members
	return "Changed " + fresh.Describe(), fresh, nil
}

// SetListMembers puts a list back, if it still holds expect.
func (f *Service) SetListMembers(_ context.Context, name string, expect, want []string) (string, error) {
	name = strings.SplitN(name, "@", 2)[0]
	if !sameSet(f.ListMembers[name], expect) {
		return "", errors.New("changed since")
	}
	f.ListMembers[name] = slices.Clone(want)
	return "Put it back.", nil
}

// PlanCreateList refuses a name already in use.
func (f *Service) PlanCreateList(_ context.Context, name string, members []string) (cloudflare.ListPlan, error) {
	if _, ok := f.ListMembers[name]; ok {
		return cloudflare.ListPlan{}, errors.New("already in use")
	}
	return cloudflare.ListPlan{Name: name, Address: name + "@example.org", Worker: "lists", Variable: cloudflare.ListVariable(name), Members: members}, nil
}

// CreateList makes the list (unless Fail is "create").
func (f *Service) CreateList(_ context.Context, p cloudflare.ListPlan) (string, cloudflare.ListPlan, error) {
	if err := f.failing("create"); err != nil {
		return "", p, err
	}
	f.ListMembers[p.Name] = nonNil(p.Members)
	return "Made " + p.Address, p, nil
}

// PlanDeleteList refuses the all-members list.
func (f *Service) PlanDeleteList(_ context.Context, name string) (cloudflare.ListPlan, error) {
	name = strings.SplitN(name, "@", 2)[0]
	if name == "news" {
		return cloudflare.ListPlan{}, errors.New("all-members list")
	}
	m, ok := f.ListMembers[name]
	return cloudflare.ListPlan{Name: name, Address: name + "@example.org", Worker: "lists", Variable: cloudflare.ListVariable(name), Members: m, Nothing: !ok}, nil
}

// DeleteList deletes the list.
func (f *Service) DeleteList(_ context.Context, p cloudflare.ListPlan) (string, cloudflare.ListPlan, error) {
	delete(f.ListMembers, p.Name)
	return "Deleted " + p.Address, p, nil
}

// AddDestination adds an unverified address (unless Fail is "address").
func (f *Service) AddDestination(_ context.Context, email string) (string, error) {
	if err := f.failing("address"); err != nil {
		return "", err
	}
	f.Dests[email] = false
	return "Added " + email, nil
}

// RemoveDestination removes an address.
func (f *Service) RemoveDestination(_ context.Context, email string) (string, error) {
	delete(f.Dests, email)
	return "Removed " + email, nil
}

// ID implements connectors.Connector: it stands in for Cloudflare.
func (f *Service) ID() string { return cloudflare.ID }

// Missing implements connectors.Connector: always set up.
func (f *Service) Missing() []string { return nil }

// TestConnection implements connectors.Connector.
func (f *Service) TestConnection(context.Context) error { return nil }

// CheckMember implements connectors.Connector, roughly as Cloudflare does.
func (f *Service) CheckMember(_ context.Context, email string) (connectors.MemberStatus, error) {
	v, ok := f.Dests[email]
	switch {
	case !ok:
		return connectors.MemberStatus{State: connectors.StateMissing, Summary: "Not a destination address."}, nil
	case !v:
		return connectors.MemberStatus{State: connectors.StatePending, Summary: "Hasn't verified."}, nil
	}
	return connectors.MemberStatus{State: connectors.StateOK, Summary: "Verified."}, nil
}

func nonNil(a []string) []string {
	if a == nil {
		return []string{}
	}
	return slices.Clone(a)
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for _, x := range a {
		if !slices.Contains(b, x) {
			return false
		}
	}
	return true
}
