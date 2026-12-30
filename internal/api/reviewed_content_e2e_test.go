package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/ai"
	"github.com/p1ngu/rmm/internal/config"
	"github.com/p1ngu/rmm/internal/hub"
	"github.com/p1ngu/rmm/internal/jobs"
	"github.com/p1ngu/rmm/internal/models"
)

// Runs in the PostgreSQL CI job. Approving a library script says which content
// was read. One edited in between is not approved, and the record of an approval
// names the content and the mode that were accepted.
func TestApprovingAScriptIsBoundToWhatWasReadE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	id := f.pendingLibraryScript()
	path := "/api/scripts/" + id + "/approve"
	pending := func(when string) {
		t.Helper()
		if sc, err := f.store.GetScript(ctx, id); err != nil || !sc.Pending || sc.ApprovedBy != "" {
			t.Fatalf("%s: %+v %v", when, sc, err)
		}
	}
	for _, body := range []string{"", `{}`, `{"content_hash":""}`} {
		if rec := f.do("POST", path, body); rec.Code != 400 {
			t.Fatalf("approval without the hash (%q) = %d %s", body, rec.Code, rec.Body)
		}
	}
	read := f.reviewed(id)
	sc, err := f.store.GetScript(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	// The mode is part of what is read, as the code is.
	sc.ExecutionMode = models.ExecElevated
	if _, err := f.store.UpdateScript(ctx, sc, true); err != nil {
		t.Fatal(err)
	}
	if rec := f.do("POST", path, read); rec.Code != 409 {
		t.Fatalf("approval of a script edited since = %d %s", rec.Code, rec.Body)
	}
	pending("after the refused approvals")

	now := f.reviewed(id)
	if rec := f.do("POST", path, now); rec.Code != 200 {
		t.Fatalf("approval of what was read = %d %s", rec.Code, rec.Body)
	}
	entry := f.audit("script.approve")
	if entry == nil {
		t.Fatal("the approval was not audited")
	}
	var detail, sent map[string]any
	if json.Unmarshal(entry.Detail, &detail) != nil || json.Unmarshal([]byte(now), &sent) != nil ||
		detail["hash"] != sent["content_hash"] || detail["execution_mode"] != models.ExecElevated {
		t.Fatalf("audit detail = %s", entry.Detail)
	}
}

// Runs in the PostgreSQL CI job. jobs.manage acts on jobs and does not read
// them: the answers carry neither the code nor the output.
func TestActingOnAJobDoesNotShowItsCodeE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	h := hub.New()
	cfg := &config.Config{APIRateLimit: 10000, SettingsEncryptionKey: "synthetic-job-answer-key"}
	f.handler = (&Server{cfg: cfg, store: f.store, hub: h, jobs: jobs.New(f.store, h).WithSettings(cfg)}).Router()
	_, device := f.device(t)
	marker := "code-" + uuid.NewString()
	job := func(status string) string {
		t.Helper()
		j, err := f.store.CreateJob(ctx, &models.Job{AgentID: device, Type: models.JobRunScript, Shell: "bash", Script: "echo " + marker,
			Description: "synthetic", TimeoutSec: 600, ExecutionMode: models.ExecSandboxed, Status: status, RequiresApproval: true, CreatedBy: "ai:synthetic"})
		if err != nil {
			t.Fatal(err)
		}
		return j.ID
	}
	act := func(name, action, status string, shown bool) {
		t.Helper()
		id := job(status)
		rec := f.do("POST", "/api/jobs/"+id+"/"+action, `{}`)
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), id) {
			t.Fatalf("%s: %s = %d %s", name, action, rec.Code, rec.Body)
		}
		if got := strings.Contains(rec.Body.String(), marker); got != shown {
			t.Errorf("%s: %s shows the code = %v, want %v", name, action, got, shown)
		}
		if stored, err := f.store.GetJob(ctx, id); err != nil || !strings.Contains(stored.Script, marker) {
			t.Errorf("%s: %s changed the job: %+v %v", name, action, stored, err)
		}
	}
	for _, c := range []struct {
		name  string
		perms []string
		shown bool
	}{
		{"jobs.manage alone", []string{models.PermJobsManage}, false},
		{"with jobs.view", []string{models.PermJobsManage, models.PermJobsView}, true},
	} {
		restore := f.asUser(t, "", c.perms, nil)
		act(c.name, "approve", models.JobAwaitingApproval, c.shown)
		act(c.name, "reject", models.JobAwaitingApproval, c.shown)
		act(c.name, "cancel", models.JobAwaitingApproval, c.shown)
		act(c.name, "complete", models.JobSent, c.shown)
		restore()
	}
}

// Runs in the PostgreSQL CI job. A script that asks for parameters cannot be put
// behind a task or a script check, where nobody fills them in; one that began to
// ask later does not keep what runs it from being switched off. Approving a
// proposed script check records the script and the mode that were accepted.
func TestTasksAndChecksRefuseScriptsWithParametersE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	_, device := f.device(t)
	params := []models.ScriptParam{{Name: "SERVICE", Kind: "enum", Values: []string{"cups"}}}
	asks, err := f.store.CreateScript(ctx, &models.Script{Name: "asks-" + uuid.NewString()[:6], Shell: "bash", Body: "echo $SERVICE", Category: "Tests",
		Params: params, ExecutionMode: models.ExecSandboxed})
	if err != nil {
		t.Fatal(err)
	}
	plain := f.libraryScriptWith(models.ExecElevated, "echo plain")
	expect := func(method, path, body string, code int, contains string) string {
		t.Helper()
		rec := f.do(method, path, body)
		if rec.Code != code || !strings.Contains(rec.Body.String(), contains) {
			t.Fatalf("%s %s = %d %s, want %d containing %q", method, path, rec.Code, rec.Body, code, contains)
		}
		return rec.Body.String()
	}
	idOf := func(body string) string {
		t.Helper()
		var out struct {
			ID string `json:"id"`
		}
		if json.Unmarshal([]byte(body), &out) != nil || out.ID == "" {
			t.Fatalf("no id in %s", body)
		}
		return out.ID
	}
	task := func(script string, enabled string) string {
		return `{"agent_id":"` + device + `","name":"nightly","schedule_kind":"interval","interval_sec":3600,"script_id":"` + script + `","enabled":` + enabled + `}`
	}
	check := func(script string, enabled string) string {
		return `{"agent_id":"` + device + `","type":"script","name":"probe","interval_sec":300,"timeout_sec":30,"failure_count":2,"recovery_count":2,"execution_mode":"elevated","config":{"script_id":"` + script + `"},"enabled":` + enabled + `}`
	}
	for _, enabled := range []string{"true", "false"} {
		expect("POST", "/api/tasks", task(asks.ID, enabled), 400, "parameters")
		expect("POST", "/api/checks", check(asks.ID, enabled), 400, "parameters")
	}
	taskID := idOf(expect("POST", "/api/tasks", task(plain.ID, "true"), 201, plain.ID))
	checkID := idOf(expect("POST", "/api/checks", check(plain.ID, "true"), 201, plain.ID))
	expect("PUT", "/api/tasks/"+taskID, task(asks.ID, "true"), 400, "parameters")

	// The script begins to ask for one: what runs it can be switched off, and
	// not on again.
	plain.Params = params
	if _, err := f.store.UpdateScript(ctx, plain, true); err != nil {
		t.Fatal(err)
	}
	expect("PUT", "/api/tasks/"+taskID, task(plain.ID, "true"), 400, "parameters")
	expect("PUT", "/api/tasks/"+taskID, task(plain.ID, "false"), 200, `"enabled":false`)
	expect("PUT", "/api/checks/"+checkID, check(plain.ID, "true"), 400, "parameters")
	expect("PUT", "/api/checks/"+checkID, check(plain.ID, "false"), 200, `"enabled":false`)

	// A key in other letters is refused instead of read as the script.
	expect("POST", "/api/checks", strings.Replace(check(f.libraryScript(), "true"), `"script_id"`, `"Script_ID"`, 1), 400, "script_id")

	// Switching on a script check an AI proposed records what was accepted.
	low := f.libraryScriptWith(models.ExecSandboxed, "echo low")
	proposed, err := f.store.CreateCheck(ctx, &models.Check{Attachments: models.OnAgent(&device), Type: models.CheckScript, Name: "proposed",
		Config: models.ScriptCheckConfig{ScriptID: low.ID}.Raw(), IntervalSec: 300, TimeoutSec: 30, FailureCount: 2, RecoveryCount: 2,
		ExecutionMode: models.ExecElevated, ProposedBy: "ai:synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	expect("PUT", "/api/checks/"+proposed.ID, check(low.ID, "true"), 200, `"enabled":true`)
	entry := f.audit("check.approve")
	var detail map[string]any
	if entry == nil || json.Unmarshal(entry.Detail, &detail) != nil {
		t.Fatalf("the approval of the check was not audited: %+v", entry)
	}
	if detail["type"] != models.CheckScript || detail["script_id"] != low.ID || detail["execution_mode"] != models.ExecSandboxed {
		t.Fatalf("audit detail = %s", entry.Detail)
	}
}

// Runs in the PostgreSQL CI job. The review of an edit says how what it changes
// will run, also when the edit does not touch that and when the script behind it
// is hidden from whoever reviews.
func TestEditReviewSaysHowItWillRunE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	full, low := f.libraryScriptWith(models.ExecElevated, "echo full"), f.libraryScriptWith(models.ExecSandboxed, "echo low")
	_, device := f.device(t)
	tc := ai.ToolContext{Store: f.store, Actor: "alice"}
	review := func(tool, target string) string {
		t.Helper()
		args, _ := json.Marshal(map[string]any{"id": target, "reason": "synthetic", "fields": map[string]any{"name": "renamed-" + uuid.NewString()[:6]}})
		var out map[string]any
		if err := json.Unmarshal([]byte(ai.Execute(ctx, tc, tool, args).Output), &out); err != nil {
			t.Fatal(err)
		}
		proposal, _ := out["proposal_id"].(string)
		if proposal == "" {
			t.Fatalf("%s: %v", tool, out)
		}
		rec := f.do("GET", "/api/edit-proposals/"+proposal, "")
		var got struct {
			Mode string `json:"execution_mode"`
		}
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Fatalf("%s: %d %s", tool, rec.Code, rec.Body)
		}
		return got.Mode
	}
	task := func(script string) string {
		t.Helper()
		tk, err := f.store.CreateTask(ctx, &models.Task{Attachments: models.OnAgent(&device), Name: "t-" + uuid.NewString()[:6], ScriptID: &script,
			ScheduleKind: models.ScheduleInterval, IntervalSec: 3600, TimeoutSec: 600, Enabled: true, ExecutionMode: models.ExecElevated})
		if err != nil {
			t.Fatal(err)
		}
		return tk.ID
	}
	warn, bad := 20.0, 10.0
	disk, err := f.store.CreateCheck(ctx, &models.Check{Attachments: models.OnAgent(&device), Type: models.CheckDiskSpace, Name: "disk", Config: json.RawMessage(`{"path":"/"}`),
		WarnThreshold: &warn, ErrThreshold: &bad, IntervalSec: 300, TimeoutSec: 30, FailureCount: 2, RecoveryCount: 2, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	fullTask := task(full.ID)
	for _, c := range []struct{ name, tool, target, want string }{
		{"an elevated task", "propose_task_edit", fullTask, models.ExecElevated},
		{"a task lowered by its script", "propose_task_edit", task(low.ID), models.ExecSandboxed},
		{"an elevated script", "propose_script_edit", full.ID, models.ExecElevated},
		{"a sandboxed script", "propose_script_edit", low.ID, models.ExecSandboxed},
		{"a check that runs no script", "propose_check_edit", disk.ID, ""},
	} {
		if got := review(c.tool, c.target); got != c.want {
			t.Errorf("%s: the review says %q, want %q", c.name, got, c.want)
		}
	}
	if err := f.store.SetScriptVisibility(ctx, full.ID, true); err != nil {
		t.Fatal(err)
	}
	restore := f.asUser(t, models.RoleAdmin, nil, []models.UserScope{{ScopeType: models.ScopeAgent, ScopeID: device}})
	defer restore()
	if got := review("propose_task_edit", fullTask); got != models.ExecElevated {
		t.Errorf("a scoped reviewer is told %q, want %q", got, models.ExecElevated)
	}
}
