package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/models"
)

// Runs in the PostgreSQL CI job. Tasks and script checks run a library script
// and nothing else (#349), through the REST API:
//   - script text of their own is refused, with the way out; so is a script
//     that does not exist;
//   - a script nobody has reviewed cannot be behind something switched on, and
//     approving the script is what lets it be switched on;
//   - a script a task or check runs cannot be deleted;
//   - an edit that names no script keeps the one the check runs;
//   - a task left over from before, with a script of its own, does not run.
func TestTasksAndChecksRunOnlyLibraryScriptsE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	client, err := f.store.CreateClient(ctx, "Library "+uuid.NewString()[:8])
	if err != nil {
		t.Fatal(err)
	}
	site, err := f.store.CreateSite(ctx, client.ID, "HQ")
	if err != nil {
		t.Fatal(err)
	}
	agent, err := f.store.CreateAgent(ctx, "LIB-"+uuid.NewString()[:6], "linux", "amd64", "0.15.0", "tok-"+uuid.NewString(), &site.ID, nil)
	if err != nil {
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
	idOf := func(body string) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(body), &out); err != nil || out.ID == "" {
			t.Fatalf("no id in %s", body)
		}
		return out.ID
	}
	approved := f.libraryScript()
	proposed := f.pendingLibraryScript()
	withVar, err := f.store.CreateScript(ctx, &models.Script{Name: "var-" + uuid.NewString()[:6], Shell: "bash", Body: "echo $SOME_KEY", Category: "Tests", Variables: []string{"SOME_KEY"}})
	if err != nil {
		t.Fatal(err)
	}
	taskBody := func(extra string) string {
		return `{"agent_id":"` + agent.ID + `","name":"nightly-` + uuid.NewString()[:6] + `","schedule_kind":"interval","interval_sec":3600` + extra + `}`
	}
	checkBody := func(config, extra string) string {
		return `{"agent_id":"` + agent.ID + `","type":"script","name":"probe-` + uuid.NewString()[:6] + `","interval_sec":300,"config":` + config + extra + `}`
	}

	// ---- Tasks ----
	expect("POST", "/api/tasks", taskBody(`,"shell":"bash","script":"echo hi"`), 400, "library")
	expect("POST", "/api/tasks", taskBody(`,"script_id":"`+approved+`","script":"echo hi"`), 400, "library")
	expect("POST", "/api/tasks", taskBody(``), 400, "script_id is required")
	expect("POST", "/api/tasks", taskBody(`,"script_id":"not-an-id"`), 400, "script_id")
	expect("POST", "/api/tasks", taskBody(`,"script_id":"00000000-0000-4000-8000-00000000dead"`), 400, "no such library script")
	task := idOf(expect("POST", "/api/tasks", taskBody(`,"script_id":"`+approved+`"`), 201, `"script_id":"`+approved+`"`))

	// A proposal's script awaits review: nothing that runs it can be switched on.
	expect("POST", "/api/tasks", taskBody(`,"script_id":"`+proposed+`"`), 409, "awaiting review")
	waiting := idOf(expect("POST", "/api/tasks", taskBody(`,"script_id":"`+proposed+`","enabled":false`), 201, `"enabled":false`))
	switchOn := func() string {
		return `{"name":"waiting","script_id":"` + proposed + `","schedule_kind":"interval","interval_sec":3600,"enabled":true}`
	}
	expect("PUT", "/api/tasks/"+waiting, switchOn(), 409, "awaiting review")
	expect("POST", "/api/scripts/"+proposed+"/approve", f.reviewed(proposed), 200, `"pending":false`)
	expect("PUT", "/api/tasks/"+waiting, switchOn(), 200, `"enabled":true`)

	// Pointing a task at another script is an edit of its script_id, recorded.
	expect("PUT", "/api/tasks/"+task, `{"name":"nightly","script_id":"`+proposed+`","schedule_kind":"interval","interval_sec":3600,"enabled":true}`, 200, `"script_id":"`+proposed+`"`)
	// An edit that names no script keeps the one the task runs.
	got := expect("PUT", "/api/tasks/"+task, `{"name":"nightly","schedule_kind":"interval","interval_sec":3600,"enabled":true}`, 200, `"script_id":"`+proposed+`"`)
	if strings.Contains(got, `"script":"`) && !strings.Contains(got, `"script":""`) {
		t.Fatalf("the task carries script text of its own: %s", got)
	}

	// ---- Script checks ----
	expect("POST", "/api/checks", checkBody(`{"shell":"bash","script":"echo hi"}`, ``), 400, "library")
	expect("POST", "/api/checks", checkBody(`{}`, ``), 400, "script_id")
	expect("POST", "/api/checks", checkBody(`{"script_id":"00000000-0000-4000-8000-00000000dead"}`, ``), 400, "no such library script")
	expect("POST", "/api/checks", checkBody(`{"script_id":"`+withVar.ID+`"}`, ``), 400, "script variables")
	pending2 := f.pendingLibraryScript()
	expect("POST", "/api/checks", checkBody(`{"script_id":"`+pending2+`"}`, ``), 409, "awaiting review")
	waitingCheck := idOf(expect("POST", "/api/checks", checkBody(`{"script_id":"`+pending2+`"}`, `,"enabled":false`), 201, `"enabled":false`))
	check := idOf(expect("POST", "/api/checks", checkBody(`{"script_id":"`+approved+`","network":"none","shell":"bash"}`, ``), 201, `"script_id":"`+approved+`"`))
	// The stored config keeps the script and the sandbox options only.
	stored, err := f.store.GetCheck(ctx, check)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(stored.Config, &cfg); err != nil || len(cfg) != 2 || cfg["script_id"] != approved || cfg["network"] != "none" {
		t.Fatalf("stored check config = %s %v", stored.Config, err)
	}
	// An edit with no config keeps the check's script.
	expect("PUT", "/api/checks/"+check, `{"type":"script","name":"renamed","interval_sec":300,"timeout_sec":30,"failure_count":2,"recovery_count":2}`, 200, `"script_id":"`+approved+`"`)
	expect("PUT", "/api/checks/"+waitingCheck, `{"type":"script","name":"waiting","interval_sec":300,"timeout_sec":30,"failure_count":2,"recovery_count":2,"enabled":true}`, 409, "awaiting review")
	expect("POST", "/api/scripts/"+pending2+"/approve", f.reviewed(pending2), 200, `"pending":false`)
	expect("PUT", "/api/checks/"+waitingCheck, `{"type":"script","name":"waiting","interval_sec":300,"timeout_sec":30,"failure_count":2,"recovery_count":2,"enabled":true}`, 200, `"enabled":true`)

	// ---- A script that tasks and checks run cannot be deleted ----
	expect("DELETE", "/api/scripts/"+approved, "", 409, "run by")
	expect("DELETE", "/api/scripts/"+proposed, "", 409, "run by")
	if _, err := f.store.GetScript(ctx, approved); err != nil {
		t.Fatalf("the script in use was deleted: %v", err)
	}
	expect("DELETE", "/api/checks/"+check, "", 200, "")
	expect("DELETE", "/api/scripts/"+approved, "", 200, "")

	// ---- A task from before has script text of its own: it does not run ----
	legacy, err := f.store.CreateTask(ctx, &models.Task{Attachments: models.OnAgent(&agent.ID), Name: "legacy", Shell: "bash", Script: "echo legacy",
		ScheduleKind: models.ScheduleInterval, IntervalSec: 3600, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	expect("POST", "/api/tasks/"+legacy.ID+"/run", "", 409, "script_id is required")
}
