package cloudflare

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yippieskippie24/aps-tools/internal/config"
	"github.com/yippieskippie24/aps-tools/internal/connectors"
	"github.com/yippieskippie24/aps-tools/internal/secrets"
)

// fakeWorker is a pretend Cloudflare account with a list Worker ("lists")
// that handles news@ and photos@. Saving its settings really replaces its
// bindings, like Cloudflare does.
type fakeWorker struct {
	bindings []json.RawMessage
	patches  int
	forbid   bool // refuse changes, like a read-only token
	lose     bool // drop the last binding when saving, to test the check
	addrs    string
}

func (f *fakeWorker) serve(t *testing.T) *Connector {
	t.Helper()
	rules := `[{"name":"news","enabled":true,"matchers":[{"type":"literal","field":"to","value":"news@example.org"}],"actions":[{"type":"worker","value":["lists"]}]},
		{"name":"photos","enabled":true,"matchers":[{"type":"literal","field":"to","value":"photos@example.org"}],"actions":[{"type":"worker","value":["lists"]}]}]`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok := func(result string) {
			w.Write([]byte(`{"success":true,"result":` + result + `,"result_info":{"page":1,"total_pages":1}}`))
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/zones/zone/email/routing/rules":
			ok(rules)
		case r.Method == http.MethodGet && r.URL.Path == "/zones/zone/email/routing":
			ok(`{"enabled":true}`)
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct/email/routing/addresses":
			ok(f.addrs)
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acct/email/routing/addresses":
			ok(`{"id":"n1","email":"new@example.com"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct/workers/scripts/lists/settings":
			b, _ := json.Marshal(map[string]any{"bindings": f.bindings, "compatibility_date": "2026-01-01"})
			ok(string(b))
		case r.Method == http.MethodPatch && r.URL.Path == "/accounts/acct/workers/scripts/lists/settings":
			if f.forbid {
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`))
				return
			}
			_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			part, err := multipart.NewReader(r.Body, params["boundary"]).NextPart()
			if err != nil || part.FormName() != "settings" {
				t.Fatalf("settings part: %v", err)
			}
			body, _ := io.ReadAll(part)
			var s struct {
				Bindings []json.RawMessage `json:"bindings"`
			}
			if err := json.Unmarshal(body, &s); err != nil {
				t.Fatal(err)
			}
			f.patches++
			f.bindings = s.Bindings
			if f.lose {
				f.bindings = f.bindings[:len(f.bindings)-1]
			}
			ok(`{}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	store := secrets.NewMemory()
	_ = store.Set(secrets.CloudflareAPIToken, "test-token")
	c := New(config.Cloudflare{AccountID: "acct", ZoneID: "zone", ZoneName: "example.org"}, store)
	c.client.baseURL = srv.URL
	return c
}

func raws(t *testing.T, items ...string) []json.RawMessage {
	t.Helper()
	var out []json.RawMessage
	for _, s := range items {
		out = append(out, json.RawMessage(s))
	}
	return out
}

func newWorker(t *testing.T) *fakeWorker {
	return &fakeWorker{addrs: `[]`, bindings: raws(t,
		`{"name":"LIST_NEWS","type":"plain_text","text":"amy@example.com,\nbo@example.com"}`,
		`{"name":"LIST_PHOTOS","type":"plain_text","text":"amy@example.com"}`,
		`{"name":"SEEN","type":"kv_namespace","namespace_id":"kv1"}`,
	)}
}

func textOf(t *testing.T, f *fakeWorker, name string) string {
	t.Helper()
	for _, raw := range f.bindings {
		var b binding
		_ = json.Unmarshal(raw, &b)
		if b.Name == name {
			return b.Text
		}
	}
	return "(missing)"
}

// Adding changes only that list, leaves every other setting exactly as it
// was, and is safe to repeat.
func TestAddToList(t *testing.T) {
	f := newWorker(t)
	c := f.serve(t)
	ctx := context.Background()

	ch, err := c.PlanListChange(ctx, "news", "New@Example.com", true)
	if err != nil || ch.Nothing || ch.Describe() != "Add them to news@example.org (2 → 3 members)" || f.patches != 0 {
		t.Fatalf("plan %q, %v, %d saves", ch.Describe(), err, f.patches)
	}
	did, err := c.ApplyListChange(ctx, ch)
	if err != nil || !strings.Contains(did, "now 3 members") {
		t.Fatalf("did %q, %v", did, err)
	}
	if got := textOf(t, f, "LIST_NEWS"); got != "amy@example.com, bo@example.com, new@example.com" {
		t.Errorf("LIST_NEWS = %q", got)
	}
	if textOf(t, f, "LIST_PHOTOS") != "amy@example.com" || !strings.Contains(string(f.bindings[2]), `"namespace_id":"kv1"`) {
		t.Errorf("other settings changed: %s", f.bindings)
	}

	// Again: nothing to do, nothing saved.
	again, err := c.PlanListChange(ctx, "news", "new@example.com", true)
	if err != nil || !again.Nothing {
		t.Fatalf("second plan: %+v, %v", again, err)
	}
	if did, _ := c.ApplyListChange(ctx, ch); !strings.Contains(did, "nothing to do") || f.patches != 1 {
		t.Errorf("repeat: %q, %d saves", did, f.patches)
	}

	// Removing works too.
	rm, _ := c.PlanListChange(ctx, "news@example.org", "bo@example.com", false)
	if _, err := c.ApplyListChange(ctx, rm); err != nil || textOf(t, f, "LIST_NEWS") != "amy@example.com, new@example.com" {
		t.Errorf("remove: %v, %q", err, textOf(t, f, "LIST_NEWS"))
	}
}

// A Worker with a Secret is never saved: its value can't be read back, so
// saving would lose it.
func TestAddToListRefusesAWorkerWithASecret(t *testing.T) {
	f := newWorker(t)
	f.bindings = append(f.bindings, json.RawMessage(`{"name":"TOKEN","type":"secret_text"}`))
	c := f.serve(t)
	ch, err := c.PlanListChange(context.Background(), "news", "new@example.com", true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.ApplyListChange(context.Background(), ch); err == nil || !strings.Contains(err.Error(), "Secret") || f.patches != 0 {
		t.Errorf("err %v, %d saves", err, f.patches)
	}
}

// If the Worker doesn't come back exactly as saved, it says so.
func TestAddToListChecksWhatWasSaved(t *testing.T) {
	f := newWorker(t)
	f.lose = true
	c := f.serve(t)
	ch, _ := c.PlanListChange(context.Background(), "news", "new@example.com", true)
	if _, err := c.ApplyListChange(context.Background(), ch); err == nil || !strings.Contains(err.Error(), "SEEN is missing") {
		t.Errorf("err = %v", err)
	}
}

// A read-only token gets a plain explanation of the permission needed.
func TestAddToListExplainsAReadOnlyToken(t *testing.T) {
	f := newWorker(t)
	f.forbid = true
	c := f.serve(t)
	ch, _ := c.PlanListChange(context.Background(), "news", "new@example.com", true)
	if _, err := c.ApplyListChange(context.Background(), ch); err == nil || !strings.Contains(err.Error(), "Workers Scripts: Edit") {
		t.Errorf("err = %v", err)
	}
}

// Onboarding adds the destination address, then puts them on news@.
func TestOnboardAddsToTheMembersList(t *testing.T) {
	f := newWorker(t)
	c := f.serve(t)
	p := connectors.Person{Email: "new@example.com"}
	plan, err := c.PlanOnboard(context.Background(), p, connectors.MemberStatus{State: connectors.StateMissing})
	if err != nil || !strings.Contains(plan, "destination address") || !strings.Contains(plan, "then add them to news@example.org") {
		t.Fatalf("plan = %q, %v", plan, err)
	}
	did, err := c.Onboard(context.Background(), p)
	if err != nil || !strings.Contains(did, "verification link") || !strings.Contains(did, "Added them to news@example.org") {
		t.Fatalf("did %q, %v", did, err)
	}
	if !strings.Contains(textOf(t, f, "LIST_NEWS"), "new@example.com") {
		t.Errorf("LIST_NEWS = %q", textOf(t, f, "LIST_NEWS"))
	}
}
