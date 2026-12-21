package cloudflare

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yippieskippie24/aps-tools/internal/config"
	"github.com/yippieskippie24/aps-tools/internal/secrets"
)

// fakeAccount is a pretend Cloudflare account whose routing rules,
// destination addresses and list Worker ("lists") all really change, so
// creating, editing and deleting lists can be tested end to end.
type fakeAccount struct {
	rules      []Rule
	bindings   []json.RawMessage
	addrs      []Address
	nextID     int
	saves      int
	noRuleEdit bool // refuse rule changes, like a token without Email Routing Rules: Edit
}

func newAccount(t *testing.T) *fakeAccount {
	f := &fakeAccount{
		bindings: raws(t,
			`{"name":"LIST_NEWS","type":"plain_text","text":"amy@example.com, bo@example.com"}`,
			`{"name":"LIST_PHOTOS","type":"plain_text","text":"amy@example.com"}`,
			`{"name":"SEEN","type":"kv_namespace","namespace_id":"kv1"}`,
		),
		addrs: []Address{{ID: "a1", Email: "amy@example.com", Verified: "2026-01-01"}, {ID: "a2", Email: "bo@example.com"}},
	}
	f.rules = []Rule{f.workerRule("r-news", "news@example.org"), f.workerRule("r-photos", "photos@example.org")}
	return f
}

func (f *fakeAccount) workerRule(id, address string) Rule {
	var r Rule
	_ = json.Unmarshal([]byte(fmt.Sprintf(`{"id":%q,"name":%q,"enabled":true,"matchers":[{"type":"literal","field":"to","value":%q}],"actions":[{"type":"worker","value":["lists"]}]}`, id, address, address)), &r)
	return r
}

func (f *fakeAccount) serve(t *testing.T) *Connector {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ok := func(v any) {
			b, _ := json.Marshal(v)
			fmt.Fprintf(w, `{"success":true,"result":%s,"result_info":{"page":1,"total_pages":1}}`, b)
		}
		refuse := func() {
			w.WriteHeader(http.StatusForbidden)
			w.Write([]byte(`{"success":false,"errors":[{"code":10000,"message":"Authentication error"}]}`))
		}
		rulesPath := "/zones/zone/email/routing/rules"
		switch {
		case r.Method == http.MethodGet && r.URL.Path == rulesPath:
			ok(f.rules)
		case r.Method == http.MethodGet && r.URL.Path == rulesPath+"/catch_all":
			ok(map[string]any{"actions": []map[string]any{{"type": "drop"}}})
		case r.Method == http.MethodPost && r.URL.Path == rulesPath:
			if f.noRuleEdit {
				refuse()
				return
			}
			var body struct {
				Name     string `json:"name"`
				Matchers []struct {
					Value string `json:"value"`
				} `json:"matchers"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.nextID++
			rule := f.workerRule(fmt.Sprint("r", f.nextID), body.Matchers[0].Value)
			f.rules = append(f.rules, rule)
			ok(rule)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, rulesPath+"/"):
			if f.noRuleEdit {
				refuse()
				return
			}
			id := strings.TrimPrefix(r.URL.Path, rulesPath+"/")
			var keep []Rule
			for _, rule := range f.rules {
				if rule.ID != id {
					keep = append(keep, rule)
				}
			}
			f.rules = keep
			ok(map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct/email/routing/addresses":
			ok(f.addrs)
		case r.Method == http.MethodPost && r.URL.Path == "/accounts/acct/email/routing/addresses":
			var body struct{ Email string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			f.nextID++
			a := Address{ID: fmt.Sprint("a", f.nextID+10), Email: body.Email}
			f.addrs = append(f.addrs, a)
			ok(a)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/accounts/acct/email/routing/addresses/"):
			id := strings.TrimPrefix(r.URL.Path, "/accounts/acct/email/routing/addresses/")
			var keep []Address
			for _, a := range f.addrs {
				if a.ID != id {
					keep = append(keep, a)
				}
			}
			f.addrs = keep
			ok(map[string]any{})
		case r.Method == http.MethodGet && r.URL.Path == "/accounts/acct/workers/scripts/lists/settings":
			ok(map[string]any{"bindings": f.bindings})
		case r.Method == http.MethodPatch && r.URL.Path == "/accounts/acct/workers/scripts/lists/settings":
			_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			part, err := multipart.NewReader(r.Body, params["boundary"]).NextPart()
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(part)
			var s struct {
				Bindings []json.RawMessage `json:"bindings"`
			}
			if err := json.Unmarshal(body, &s); err != nil {
				t.Fatal(err)
			}
			f.saves++
			f.bindings = s.Bindings
			ok(map[string]any{})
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

func (f *fakeAccount) text(name string) string {
	for _, raw := range f.bindings {
		var b binding
		_ = json.Unmarshal(raw, &b)
		if b.Name == name {
			return b.Text
		}
	}
	return "(missing)"
}

// One edit adds and removes several people, keeps every other setting, and
// is harmless to repeat.
func TestListEdit(t *testing.T) {
	f := newAccount(t)
	c := f.serve(t)
	ctx := context.Background()

	e, err := c.PlanListEdit(ctx, "news", []string{"Cy@Example.com", "amy@example.com"}, []string{"bo@example.com", "nobody@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(e.Add, ",") != "cy@example.com" || strings.Join(e.Remove, ",") != "bo@example.com" {
		t.Fatalf("plan: add %v remove %v", e.Add, e.Remove)
	}
	if e.Describe() != "news@example.org: add cy@example.com; remove bo@example.com (2 → 2 members)" || f.saves != 0 {
		t.Fatalf("describe %q, %d saves", e.Describe(), f.saves)
	}
	if _, _, err := c.ApplyListEdit(ctx, e); err != nil {
		t.Fatal(err)
	}
	if got := f.text("LIST_NEWS"); got != "amy@example.com, cy@example.com" {
		t.Fatalf("LIST_NEWS = %q", got)
	}
	if f.text("LIST_PHOTOS") != "amy@example.com" || !strings.Contains(string(f.bindings[2]), "kv1") {
		t.Fatalf("other settings changed: %s", f.bindings)
	}
	did, _, err := c.ApplyListEdit(ctx, e)
	if err != nil || f.saves != 1 || !strings.Contains(did, "nothing to change") {
		t.Fatalf("repeat: %q, %v, %d saves", did, err, f.saves)
	}
}

// Undo puts a list back only if nobody has changed it since.
func TestSetListMembers(t *testing.T) {
	f := newAccount(t)
	c := f.serve(t)
	ctx := context.Background()
	before := []string{"amy@example.com", "bo@example.com"}

	if _, err := c.SetListMembers(ctx, "news", []string{"amy@example.com"}, []string{"zed@example.com"}); err == nil || !strings.Contains(err.Error(), "changed since") {
		t.Fatalf("changed list overwritten: %v", err)
	}
	if _, err := c.SetListMembers(ctx, "news", before, []string{"bo@example.com"}); err != nil || f.text("LIST_NEWS") != "bo@example.com" {
		t.Fatalf("set: %v, %q", err, f.text("LIST_NEWS"))
	}
}

// A new list gets its variable first, then its rule; repeating it, or
// using a taken address or variable, is refused or does nothing.
func TestCreateAndDeleteList(t *testing.T) {
	f := newAccount(t)
	c := f.serve(t)
	ctx := context.Background()

	for _, bad := range []string{"-walks", "photo walks", "news", "Photos@example.org"} {
		if _, err := c.PlanCreateList(ctx, bad, nil); err == nil {
			t.Errorf("%q: allowed", bad)
		}
	}
	p, err := c.PlanCreateList(ctx, "Photo-Walks", []string{"amy@example.com"})
	if err != nil || p.Address != "photo-walks@example.org" || p.Variable != "LIST_PHOTO_WALKS" || p.Nothing {
		t.Fatalf("plan %+v, %v", p, err)
	}
	if _, err := c.PlanCreateList(ctx, "photo_walks", nil); err != nil {
		t.Fatalf("unused name refused: %v", err)
	}
	if _, _, err := c.CreateList(ctx, p); err != nil {
		t.Fatal(err)
	}
	if f.text("LIST_PHOTO_WALKS") != "amy@example.com" || len(f.rules) != 3 {
		t.Fatalf("not made: %q, %d rules", f.text("LIST_PHOTO_WALKS"), len(f.rules))
	}
	if did, _, err := c.CreateList(ctx, p); err != nil || !strings.Contains(did, "already exists") {
		t.Fatalf("repeat: %q, %v", did, err)
	}
	if _, err := c.PlanCreateList(ctx, "photo_walks", nil); err == nil || !strings.Contains(err.Error(), "share the LIST_PHOTO_WALKS") {
		t.Fatalf("shared variable allowed: %v", err)
	}

	if _, err := c.PlanDeleteList(ctx, "news"); err == nil {
		t.Fatal("deleting the all-members list was allowed")
	}
	d, err := c.PlanDeleteList(ctx, "photo-walks")
	if err != nil || len(d.Members) != 1 {
		t.Fatalf("delete plan %+v, %v", d, err)
	}
	if _, _, err := c.DeleteList(ctx, d); err != nil {
		t.Fatal(err)
	}
	if f.text("LIST_PHOTO_WALKS") != "(missing)" || len(f.rules) != 2 || f.text("LIST_NEWS") == "(missing)" {
		t.Fatalf("not deleted cleanly: %d rules, %s", len(f.rules), f.bindings)
	}
	if did, _, err := c.DeleteList(ctx, d); err != nil || !strings.Contains(did, "already gone") {
		t.Fatalf("repeat delete: %q, %v", did, err)
	}
}

// Without permission to change rules, creating stops after the variable,
// and trying again (once fixed) finishes the job.
func TestCreateListResumes(t *testing.T) {
	f := newAccount(t)
	f.noRuleEdit = true
	c := f.serve(t)
	ctx := context.Background()

	p, _ := c.PlanCreateList(ctx, "walks", []string{"amy@example.com"})
	if _, _, err := c.CreateList(ctx, p); err == nil || !strings.Contains(err.Error(), "Email Routing Rules: Edit") {
		t.Fatalf("expected a permission error, got %v", err)
	}
	if f.text("LIST_WALKS") != "amy@example.com" || len(f.rules) != 2 {
		t.Fatal("variable should be made, rule not")
	}
	f.noRuleEdit = false
	p, err := c.PlanCreateList(ctx, "walks", []string{"amy@example.com"})
	if err != nil || !p.Partly {
		t.Fatalf("resume plan %+v, %v", p, err)
	}
	if _, _, err := c.CreateList(ctx, p); err != nil || len(f.rules) != 3 {
		t.Fatalf("resume: %v, %d rules", err, len(f.rules))
	}
}

// A destination address is removed only once nothing sends to it.
func TestRemoveDestination(t *testing.T) {
	f := newAccount(t)
	c := f.serve(t)
	ctx := context.Background()

	if _, err := c.RemoveDestination(ctx, "amy@example.com"); err == nil || !strings.Contains(err.Error(), "still on") {
		t.Fatalf("removed while on a list: %v", err)
	}
	if _, err := c.RemoveDestination(ctx, "bo@example.com"); err == nil {
		t.Fatal("removed while on news@")
	}
	e, _ := c.PlanListEdit(ctx, "news", nil, []string{"bo@example.com"})
	if _, _, err := c.ApplyListEdit(ctx, e); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RemoveDestination(ctx, "bo@example.com"); err != nil || len(f.addrs) != 1 {
		t.Fatalf("remove: %v, %d left", err, len(f.addrs))
	}
	if did, err := c.AddDestination(ctx, "amy@example.com"); err != nil || !strings.Contains(did, "already") {
		t.Fatalf("re-adding: %q, %v", did, err)
	}
	if _, err := c.AddDestination(ctx, "new@example.com"); err != nil || len(f.addrs) != 2 {
		t.Fatalf("add: %v", err)
	}
}
