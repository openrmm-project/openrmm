package api

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/auth"
	"github.com/p1ngu/rmm/internal/models"
)

// Runs in the PostgreSQL CI job. The library is global and tasks and checks are
// not, so a script converted from a task's or check's own code starts hidden
// from users restricted to a scope (migration 057, #349):
//   - it is not listed, opened, run, signed from or counted in a category for
//     them, and its id answers 404 as if it did not exist;
//   - the tasks and checks that already run it keep running and can be edited,
//     but they cannot name it for anything else;
//   - only an unrestricted administrator shows it again, and that is audited.
func TestHiddenLibraryScriptsAreHiddenFromScopedUsersE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	client, err := f.store.CreateClient(ctx, "Hidden "+uuid.NewString()[:8])
	if err != nil {
		t.Fatal(err)
	}
	site, err := f.store.CreateSite(ctx, client.ID, "HQ")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := f.store.CreateAgent(ctx, "HID-"+uuid.NewString()[:6], "linux", "amd64", "0.15.0", "tok-"+uuid.NewString(), &site.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	category := "Converted " + uuid.NewString()[:6]
	mk := func(name string, hidden bool) string {
		t.Helper()
		sc, err := f.store.CreateScript(ctx, &models.Script{Name: name + "-" + uuid.NewString()[:6], Shell: "bash", Body: "echo " + name, Category: category, ExecutionMode: models.ExecSandboxed})
		if err != nil {
			t.Fatal(err)
		}
		if hidden {
			if err := f.store.SetScriptVisibility(ctx, sc.ID, true); err != nil {
				t.Fatal(err)
			}
		}
		return sc.ID
	}
	secret, other, open := mk("secret", true), mk("other-secret", true), mk("open", false)

	adminToken := f.token
	as := func(token string) { f.token = token }
	scoped, err := f.store.CreateUserWithScopes(ctx, "hidden-scoped-"+uuid.NewString()[:6], "hash", models.RoleAdmin,
		[]models.UserScope{{ScopeType: models.ScopeAgent, ScopeID: agent.ID}})
	if err != nil {
		t.Fatal(err)
	}
	scopedToken := auth.NewToken()
	if err := f.store.CreateSession(ctx, scoped.ID, auth.Hash(scopedToken), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	expect := func(method, path, body string, code int, contains string) string {
		t.Helper()
		rec := f.do(method, path, body)
		if rec.Code != code || !strings.Contains(rec.Body.String(), contains) {
			t.Fatalf("%s %s = %d %s, want %d containing %q", method, path, rec.Code, rec.Body.String(), code, contains)
		}
		return rec.Body.String()
	}
	ids := func(body string) map[string]bool {
		t.Helper()
		var out struct {
			Scripts []struct {
				ID string `json:"id"`
			} `json:"scripts"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		got := map[string]bool{}
		for _, s := range out.Scripts {
			got[s.ID] = true
		}
		return got
	}
	count := func(body string) int {
		t.Helper()
		var out struct {
			Categories []struct {
				Name  string `json:"name"`
				Count int    `json:"count"`
			} `json:"categories"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil {
			t.Fatal(err)
		}
		for _, c := range out.Categories {
			if c.Name == category {
				return c.Count
			}
		}
		return 0
	}

	// ---- An administrator sees every script, and which are hidden ----
	listed := ids(expect("GET", "/api/scripts?category="+url.QueryEscape(category), "", 200, `"hidden_from_scoped":true`))
	if !listed[secret] || !listed[other] || !listed[open] {
		t.Fatalf("an unrestricted administrator must see every script: %v", listed)
	}
	if n := count(expect("GET", "/api/script-categories", "", 200, category)); n != 3 {
		t.Fatalf("administrator's category count = %d, want 3", n)
	}

	// An administrator also gives the scoped user a task that runs the hidden script.
	taskBody := func(script string) string {
		return `{"agent_id":"` + agent.ID + `","name":"nightly-` + uuid.NewString()[:6] + `","schedule_kind":"interval","interval_sec":3600,"script_id":"` + script + `"}`
	}
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(expect("POST", "/api/tasks", taskBody(secret), 201, `"script_id":"`+secret+`"`)), &created); err != nil {
		t.Fatal(err)
	}

	// ---- A scoped user: not listed, not opened, not run, not counted ----
	as(scopedToken)
	if got := ids(expect("GET", "/api/scripts?category="+url.QueryEscape(category), "", 200, "")); got[secret] || got[other] || !got[open] {
		t.Fatalf("a scoped user must see only the visible script: %v", got)
	}
	if n := count(expect("GET", "/api/script-categories", "", 200, "")); n != 1 {
		t.Fatalf("scoped category count = %d, want 1", n)
	}
	expect("GET", "/api/scripts/"+secret, "", 404, "")
	expect("GET", "/api/scripts/"+open, "", 200, `"id":"`+open+`"`)
	expect("GET", "/api/scripts/"+secret+"/signing-payload", "", 404, "")
	expect("POST", "/api/devices/"+agent.ID+"/run-script", `{"script_id":"`+secret+`"}`, 404, "")
	// The wrong id answers the same, so nothing says the script is there.
	expect("GET", "/api/scripts/"+uuid.NewString(), "", 404, "")

	// ---- A scoped user keeps and edits the task, but cannot hand the script on ----
	body := func(script string) string {
		return `{"name":"nightly","script_id":"` + script + `","schedule_kind":"interval","interval_sec":3600,"enabled":true}`
	}
	expect("PUT", "/api/tasks/"+created.ID, body(secret), 200, `"script_id":"`+secret+`"`)
	expect("PUT", "/api/tasks/"+created.ID, `{"name":"renamed","schedule_kind":"interval","interval_sec":3600,"enabled":true}`, 200, `"script_id":"`+secret+`"`)
	expect("PUT", "/api/tasks/"+created.ID, body(other), 400, "no such library script")
	expect("POST", "/api/tasks", taskBody(other), 400, "no such library script")
	expect("POST", "/api/tasks", taskBody(secret), 400, "no such library script")
	expect("POST", "/api/tasks", taskBody(open), 201, `"script_id":"`+open+`"`)
	expect("POST", "/api/checks", `{"agent_id":"`+agent.ID+`","type":"script","name":"probe","interval_sec":300,"config":{"script_id":"`+secret+`"}}`, 400, "no such library script")

	// ---- Only an unrestricted administrator changes who sees it ----
	expect("PUT", "/api/scripts/"+secret+"/visibility", `{"hidden_from_scoped":false}`, 403, "restricted principals")
	as(adminToken)
	expect("PUT", "/api/scripts/"+secret+"/visibility", `{}`, 400, "hidden_from_scoped")
	expect("PUT", "/api/scripts/"+uuid.NewString()+"/visibility", `{"hidden_from_scoped":false}`, 404, "")
	expect("PUT", "/api/scripts/"+secret+"/visibility", `{"hidden_from_scoped":false}`, 200, `"hidden_from_scoped":false`)
	var detail map[string]any
	if e := f.audit("script.visibility"); e == nil || e.Target != secret || json.Unmarshal(e.Detail, &detail) != nil || detail["hidden_from_scoped"] != false {
		t.Fatalf("showing a script is not audited: %+v", e)
	}
	// Saving the script as it is never changes who sees it.
	expect("PUT", "/api/scripts/"+other, `{"name":"other-renamed","shell":"bash","body":"echo other","category":"`+category+`"}`, 200, `"hidden_from_scoped":true`)
	as(scopedToken)
	expect("GET", "/api/scripts/"+secret, "", 200, `"id":"`+secret+`"`)
	expect("GET", "/api/scripts/"+other, "", 404, "")
}
