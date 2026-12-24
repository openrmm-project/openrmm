package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/auth"
	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/protocol"
	"github.com/p1ngu/rmm/internal/store"
)

// A Windows feature update is approved for one client: the console lists whom
// a decision reaches, the decision stays inside that client, and the audit log
// says whom it was for. A restricted user sees and decides within its own
// scopes only.
func TestPatchDecisionForOneClientIntegration(t *testing.T) {
	f := newPolicyAPIFixture(t)
	ctx := context.Background()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	kb := "KB" + uuid.NewString()[:8]
	type place struct {
		client *models.Client
		site   *models.Site
		agent  *models.Agent
	}
	add := func(name string) place {
		client, err := f.store.CreateClient(ctx, name+"-"+uuid.NewString()[:8])
		must(err)
		site, err := f.store.CreateSite(ctx, client.ID, "Main")
		must(err)
		agent, err := f.store.CreateAgent(ctx, name+"-"+uuid.NewString()[:8], "windows", "amd64", "0.15.0", "tok-"+uuid.NewString(), &site.ID, nil)
		must(err)
		must(f.store.UpsertPatchReport(ctx, agent.ID, &protocol.PatchReportMsg{OS: "windows", Patches: []protocol.PatchItem{
			{Identifier: kb, Title: "Windows 11, version 25H2", Classification: protocol.PatchUpgrade},
		}}))
		return place{client, site, agent}
	}
	here, there := add("here"), add("there")
	rows, err := f.store.ListAgentPatches(ctx, here.agent.ID)
	must(err)
	if len(rows) != 1 {
		t.Fatalf("patches = %+v", rows)
	}
	target := "/api/patches/" + rows[0].PatchID

	as := func(scopes ...models.UserScope) func(method, target, body string) *httptest.ResponseRecorder {
		u, err := f.store.CreateUserWithScopes(ctx, "patch-tech-"+uuid.NewString(), "hash", models.RoleTech, scopes)
		must(err)
		token := auth.NewToken()
		must(f.store.CreateSession(ctx, u.ID, auth.Hash(token), time.Now().Add(time.Hour)))
		return func(method, target, body string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(method, target, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			f.handler.ServeHTTP(rec, req)
			return rec
		}
	}
	type listing struct {
		Devices     []store.PatchDeviceRow `json:"devices"`
		DecideFleet bool                   `json:"decide_fleet"`
	}
	list := func(do func(string, string, string) *httptest.ResponseRecorder) listing {
		t.Helper()
		rec := do(http.MethodGet, target+"/devices", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("devices: %d %s", rec.Code, rec.Body)
		}
		var out listing
		must(json.Unmarshal(rec.Body.Bytes(), &out))
		return out
	}

	all := list(f.do)
	if !all.DecideFleet || len(all.Devices) != 2 {
		t.Fatalf("an administrator sees %+v", all)
	}
	for _, d := range all.Devices {
		want := here
		if d.AgentID == there.agent.ID {
			want = there
		}
		if d.AgentID != want.agent.ID || d.Hostname != want.agent.Hostname || d.ClientID != want.client.ID || d.Client != want.client.Name ||
			d.SiteID != want.site.ID || d.Site != "Main" || d.Status != models.PatchStatusMissing || !d.DecideClient || !d.DecideSite {
			t.Errorf("device = %+v", d)
		}
	}

	rec := f.do(http.MethodPost, target+"/approve", `{"scope_type":"client","scope_id":"`+here.client.ID+`","decision":"approve"}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"devices":1`) {
		t.Fatalf("approve for one client: %d %s", rec.Code, rec.Body)
	}
	for _, d := range list(f.do).Devices {
		want := models.PatchStatusMissing
		if d.AgentID == here.agent.ID {
			want = models.PatchStatusApproved
		}
		if d.Status != want {
			t.Errorf("%s is %s, want %s", d.Hostname, d.Status, want)
		}
	}
	entry := f.audit("patch.approve")
	var detail struct {
		Scope, Name string
		Devices     int
	}
	if entry == nil {
		t.Fatal("the approval was not audited")
	}
	must(json.Unmarshal(entry.Detail, &detail))
	if detail.Scope != "client" || detail.Name != here.client.Name || detail.Devices != 1 {
		t.Errorf("audit detail = %s", entry.Detail)
	}

	// Restricted to one site: its device alone, and no decision for the client.
	siteUser := as(models.UserScope{ScopeType: models.ScopeSite, ScopeID: there.site.ID})
	mine := list(siteUser)
	if mine.DecideFleet || len(mine.Devices) != 1 || mine.Devices[0].AgentID != there.agent.ID || mine.Devices[0].DecideClient || !mine.Devices[0].DecideSite {
		t.Fatalf("a site user sees %+v", mine)
	}
	for _, body := range []string{
		`{"scope_type":"","scope_id":"","decision":"approve"}`,
		`{"scope_type":"client","scope_id":"` + there.client.ID + `","decision":"approve"}`,
		`{"scope_type":"site","scope_id":"` + here.site.ID + `","decision":"decline"}`,
	} {
		if rec := siteUser(http.MethodPost, target+"/approve", body); rec.Code != http.StatusForbidden {
			t.Errorf("a site user sent %s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := siteUser(http.MethodPost, target+"/approve", `{"scope_type":"site","scope_id":"`+there.site.ID+`","decision":"approve"}`); rec.Code != http.StatusOK {
		t.Errorf("a site user approves for its site: %d %s", rec.Code, rec.Body)
	}

	// Restricted to the client: it may decide for the client and its sites.
	clientUser := as(models.UserScope{ScopeType: models.ScopeClient, ScopeID: here.client.ID})
	mine = list(clientUser)
	if mine.DecideFleet || len(mine.Devices) != 1 || mine.Devices[0].AgentID != here.agent.ID || !mine.Devices[0].DecideClient || !mine.Devices[0].DecideSite {
		t.Fatalf("a client user sees %+v", mine)
	}

	// Someone who sees none of its devices does not see the patch.
	empty, err := f.store.CreateClient(ctx, "elsewhere-"+uuid.NewString()[:8])
	must(err)
	outsider := as(models.UserScope{ScopeType: models.ScopeClient, ScopeID: empty.ID})
	if rec := outsider(http.MethodGet, target+"/devices", ""); rec.Code != http.StatusForbidden {
		t.Errorf("an outsider lists the devices: %d %s", rec.Code, rec.Body)
	}
}
