package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/auth"
	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/store"
)

// Runs in the PostgreSQL CI job. How the catalog groups and counts is the
// store's business and is tested there; this follows requests through the
// router to check what only the HTTP layer decides: who may ask, which ?kind=
// is accepted, and that a ?scope= filter is checked against the caller before
// it is used.
func TestSoftwareCatalogAPIIntegration(t *testing.T) {
	f := newBulkFixture(t)
	inventory := func(agentID, software string) {
		t.Helper()
		if err := f.st.UpsertInventory(f.ctx, agentID, []byte(`{"software":`+software+`}`)); err != nil {
			t.Fatal(err)
		}
	}
	// Company A: two machines, nginx at two versions, and one distribution
	// library. Company B: one machine, nginx and something only it has.
	inventory(f.a1, `[{"name":"nginx","version":"1.25.0","manufacturer":"nginx"},
		{"name":"libssl3","version":"3.0.2","manufacturer":"Ubuntu Developers"}]`)
	inventory(f.a2, `[{"name":"nginx","version":"1.24.0","manufacturer":"nginx"}]`)
	inventory(f.b1, `[{"name":"nginx","version":"1.25.0","manufacturer":"nginx"},
		{"name":"tailscale","version":"1.80.0","manufacturer":"Tailscale Inc."}]`)

	type catalog struct {
		Software []store.SoftwareApp    `json:"software"`
		Counts   map[string]int         `json:"counts"`
		Coverage store.SoftwareCoverage `json:"coverage"`
	}
	list := func(token, query string) catalog {
		t.Helper()
		rr := f.do(token, http.MethodGet, "/api/software"+query, nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("GET /api/software%s: %d %s", query, rr.Code, rr.Body.String())
		}
		var out catalog
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	names := func(c catalog) []string {
		out := make([]string, 0, len(c.Software))
		for _, app := range c.Software {
			out = append(out, app.Name)
		}
		return out
	}
	same := func(got, want []string) bool {
		if len(got) != len(want) {
			return false
		}
		for i := range got {
			if got[i] != want[i] {
				return false
			}
		}
		return true
	}

	// The default is applications only, most installed first, with the count of
	// what was left out beside it.
	all := list(f.admin, "")
	if !same(names(all), []string{"nginx", "tailscale"}) {
		t.Fatalf("default listing = %v, want applications only", names(all))
	}
	if all.Counts[store.SoftwareApplication] != 2 || all.Counts[store.SoftwareComponent] != 1 {
		t.Fatalf("counts = %v, want 2 applications and 1 component", all.Counts)
	}
	if all.Coverage != (store.SoftwareCoverage{Devices: 3, Reporting: 3}) {
		t.Fatalf("coverage = %+v", all.Coverage)
	}
	nginx := all.Software[0]
	if nginx.Devices != 3 || len(nginx.Versions) != 2 ||
		nginx.Versions[0] != (store.SoftwareVersion{Version: "1.25.0", Devices: 2}) ||
		nginx.Versions[1] != (store.SoftwareVersion{Version: "1.24.0", Devices: 1}) {
		t.Fatalf("nginx = %+v", nginx)
	}

	if got := list(f.admin, "?kind=component"); !same(names(got), []string{"libssl3"}) || got.Counts[store.SoftwareApplication] != 2 {
		t.Fatalf("kind=component = %v %v", names(got), got.Counts)
	}
	if got := list(f.admin, "?kind=all"); len(got.Software) != 3 {
		t.Fatalf("kind=all = %v", names(got))
	}
	// A typo is refused, not read as "everything".
	if rr := f.do(f.admin, http.MethodGet, "/api/software?kind=apps", nil); rr.Code != http.StatusBadRequest {
		t.Fatalf("unknown kind: %d %s", rr.Code, rr.Body.String())
	}

	// A caller confined to company A is counted against company A alone: the
	// other company's machine adds neither an install nor a row.
	mine := list(f.scoped, "")
	if !same(names(mine), []string{"nginx"}) || mine.Software[0].Devices != 2 {
		t.Fatalf("scoped listing = %+v", mine.Software)
	}
	if mine.Coverage != (store.SoftwareCoverage{Devices: 2, Reporting: 2}) {
		t.Fatalf("scoped coverage = %+v", mine.Coverage)
	}
	// Naming another company in the filter is refused outright rather than
	// answered with an empty list, the same as the reports.
	other := "?scope=client&id=" + f.siteB.ClientID
	if rr := f.do(f.scoped, http.MethodGet, "/api/software"+other, nil); rr.Code != http.StatusForbidden {
		t.Fatalf("filter outside scope: %d %s", rr.Code, rr.Body.String())
	}
	if got := list(f.admin, other); !same(names(got), []string{"nginx", "tailscale"}) || got.Software[0].Devices != 1 {
		t.Fatalf("admin filtered to company B = %+v", got.Software)
	}

	// The data is the software report's, so the permission is too.
	readonly, err := f.st.CreateUser(f.ctx, "readonly-"+uuid.NewString(), "hash", models.RoleReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	viewer := auth.NewToken()
	if err := f.st.CreateSession(f.ctx, readonly.ID, auth.Hash(viewer), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/software", "/api/software/installs?name=nginx"} {
		if rr := f.do(viewer, http.MethodGet, path, nil); rr.Code != http.StatusForbidden {
			t.Fatalf("%s without reports.view: %d %s", path, rr.Code, rr.Body.String())
		}
		if rr := f.do("", http.MethodGet, path, nil); rr.Code != http.StatusUnauthorized {
			t.Fatalf("%s without a session: %d %s", path, rr.Code, rr.Body.String())
		}
	}

	// Who has it.
	installs := func(token string, q url.Values, status int) []store.SoftwareInstall {
		t.Helper()
		rr := f.do(token, http.MethodGet, "/api/software/installs?"+q.Encode(), nil)
		if rr.Code != status {
			t.Fatalf("GET installs %v: %d %s, want %d", q, rr.Code, rr.Body.String(), status)
		}
		var out struct {
			Installs []store.SoftwareInstall `json:"installs"`
		}
		if status == http.StatusOK {
			if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Installs == nil {
				t.Fatalf("installs must be [] and never null: %s", rr.Body.String())
			}
		}
		return out.Installs
	}
	app := url.Values{"name": {"nginx"}, "publisher": {"nginx"}}
	if got := installs(f.admin, app, http.StatusOK); len(got) != 3 {
		t.Fatalf("installs for admin = %+v", got)
	}
	got := installs(f.scoped, app, http.StatusOK)
	if len(got) != 2 {
		t.Fatalf("installs for the scoped user = %+v", got)
	}
	for _, row := range got {
		if row.DeviceID != f.a1 && row.DeviceID != f.a2 {
			t.Fatalf("install outside the caller's scope: %+v", row)
		}
		if row.Hostname == "" || row.Site != "a1" || row.Version == "" || row.CollectedAt == nil {
			t.Fatalf("install row is missing what the screen shows: %+v", row)
		}
	}
	// An application nobody has is an empty list, not an error.
	if got := installs(f.admin, url.Values{"name": {"nginx"}, "publisher": {"someone else"}}, http.StatusOK); len(got) != 0 {
		t.Fatalf("installs under another publisher = %+v", got)
	}
	// Leaving the publisher out asks under any; sending it empty asks for the
	// entries that report none, which is a different question.
	if got := installs(f.admin, url.Values{"name": {"nginx"}}, http.StatusOK); len(got) != 3 {
		t.Fatalf("installs under any publisher = %+v", got)
	}
	if got := installs(f.admin, url.Values{"name": {"nginx"}, "publisher": {""}}, http.StatusOK); len(got) != 0 {
		t.Fatalf("installs with no publisher = %+v", got)
	}
	// ?kind= keeps the list to the machines one catalog row counted.
	if got := installs(f.admin, url.Values{"name": {"nginx"}, "kind": {"application"}}, http.StatusOK); len(got) != 3 {
		t.Fatalf("nginx as an application = %+v", got)
	}
	if got := installs(f.admin, url.Values{"name": {"nginx"}, "kind": {"component"}}, http.StatusOK); len(got) != 0 {
		t.Fatalf("nginx as a component = %+v", got)
	}
	installs(f.admin, url.Values{"name": {"nginx"}, "kind": {"apps"}}, http.StatusBadRequest)
	installs(f.admin, url.Values{"publisher": {"nginx"}}, http.StatusBadRequest)
	installs(f.scoped, url.Values{"name": {"nginx"}, "scope": {"client"}, "id": {f.siteB.ClientID}}, http.StatusForbidden)
}
