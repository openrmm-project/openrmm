package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/ai"
	"github.com/p1ngu/rmm/internal/models"
)

// libraryScriptWith saves a library script in a mode, with its own code.
func (f *scriptFixture) libraryScriptWith(mode, body string) *models.Script {
	f.t.Helper()
	sc, err := f.store.CreateScript(context.Background(), &models.Script{
		Name: "lib-" + uuid.NewString()[:8], Shell: "bash", Body: body, Category: "Tests", ExecutionMode: mode,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return sc
}

// device enrols one device under a client of its own and returns both ids.
func (f *scriptFixture) device(t *testing.T) (clientID, agentID string) {
	t.Helper()
	ctx := context.Background()
	c, err := f.store.CreateClient(ctx, "Client-"+uuid.NewString()[:8])
	if err != nil {
		t.Fatal(err)
	}
	site, err := f.store.CreateSite(ctx, c.ID, "HQ")
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.store.CreateAgent(ctx, "PC-"+uuid.NewString()[:8], "linux", "amd64", "0.15.0", "tok-"+uuid.NewString(), &site.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.ID, a.ID
}

// Runs in the PostgreSQL CI job. Activating a policy puts library scripts on a
// schedule, so its review shows their code and seals it. The code needs
// scripts.view there as it does in the library, and without it the policy
// cannot be activated either.
func TestPolicyReviewCodeNeedsScriptsViewE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	marker := "echo code-" + uuid.NewString()
	sc := f.libraryScriptWith(models.ExecSandboxed, marker)
	policy, err := f.store.CreatePolicy(ctx, "Review-"+uuid.NewString()[:6], "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.CreateTask(ctx, &models.Task{Attachments: models.OnPolicy(&policy.ID), Name: "nightly", ScriptID: &sc.ID,
		ScheduleKind: models.ScheduleInterval, IntervalSec: 3600, TimeoutSec: 600, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DeactivatePolicy(ctx, policy.ID); err != nil {
		t.Fatal(err)
	}
	base := "/api/policies/" + policy.ID
	review := func() (models.PolicyReview, string) {
		t.Helper()
		rec := f.do("GET", base+"/review", "")
		var out models.PolicyReview
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &out) != nil {
			t.Fatalf("review = %d %s", rec.Code, rec.Body)
		}
		return out, rec.Body.String()
	}
	full, body := review()
	if len(full.Scripts) != 1 || full.Fingerprint == "" || !strings.Contains(body, marker) {
		t.Fatalf("an administrator's review must show and seal the code: %s", body)
	}
	activate := `{"fingerprint":"` + full.Fingerprint + `"}`

	manage := []string{models.PermPoliciesView, models.PermPoliciesManage, models.PermTasksView, models.PermChecksView}
	restore := f.asUser(t, "", manage, nil)
	blind, body := review()
	if len(blind.Scripts) != 0 || blind.Fingerprint != "" || strings.Contains(body, marker) || len(blind.Tasks) != 1 {
		t.Fatalf("a review without scripts.view shows the code or seals it: %s", body)
	}
	if rec := f.do("POST", base+"/activate", activate); rec.Code != 403 || !strings.Contains(rec.Body.String(), models.PermScriptsView) {
		t.Fatalf("activation without scripts.view = %d %s", rec.Code, rec.Body)
	}
	restore()
	if p, _ := f.store.GetPolicy(ctx, policy.ID); p.Enabled {
		t.Fatal("the policy was activated by someone who cannot read its scripts")
	}

	restore = f.asUser(t, "", append(manage, models.PermScriptsView), nil)
	defer restore()
	if seen, body := review(); seen.Fingerprint != full.Fingerprint || !strings.Contains(body, marker) {
		t.Fatalf("review with scripts.view = %s", body)
	}
	if rec := f.do("POST", base+"/activate", activate); rec.Code != 200 {
		t.Fatalf("activation with scripts.view = %d %s", rec.Code, rec.Body)
	}
}

// Runs in the PostgreSQL CI job. An edit proposal may lower what a task or
// check runs with, never raise it. Choosing a script with more rights raises it
// just the same, so it is refused when proposed and again when applied; and the
// review names the script instead of showing an id.
func TestEditProposalCannotRaiseRightsByChoosingAScriptE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	low, low2 := f.libraryScriptWith(models.ExecSandboxed, "echo low"), f.libraryScriptWith(models.ExecSandboxed, "echo low2")
	full := f.libraryScriptWith(models.ExecElevated, "echo full")
	_, device := f.device(t)
	mkTask := func(script string) *models.Task {
		t.Helper()
		// The task itself allows elevated: its script is what keeps it sandboxed.
		tk, err := f.store.CreateTask(ctx, &models.Task{Attachments: models.OnAgent(&device), Name: "t-" + uuid.NewString()[:6], ScriptID: &script,
			ScheduleKind: models.ScheduleInterval, IntervalSec: 3600, TimeoutSec: 600, Enabled: true, ExecutionMode: models.ExecElevated})
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}
	mkCheck := func(script string) *models.Check {
		t.Helper()
		c, err := f.store.CreateCheck(ctx, &models.Check{Attachments: models.OnAgent(&device), Type: models.CheckScript, Name: "c-" + uuid.NewString()[:6],
			Config: models.ScriptCheckConfig{ScriptID: script}.Raw(), IntervalSec: 300, TimeoutSec: 30, FailureCount: 2, RecoveryCount: 2, Enabled: true, ExecutionMode: models.ExecElevated})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	call := func(tool string, args map[string]any) string {
		t.Helper()
		b, _ := json.Marshal(args)
		return ai.Execute(ctx, ai.ToolContext{Store: f.store, Actor: "e2e"}, tool, b).Output
	}
	proposalID := func(out string) string {
		t.Helper()
		var v struct {
			ID string `json:"proposal_id"`
		}
		if err := json.Unmarshal([]byte(out), &v); err != nil || v.ID == "" {
			t.Fatalf("no proposal: %s", out)
		}
		return v.ID
	}

	task, check := mkTask(low.ID), mkCheck(low.ID)
	const refusal = "never raise it"
	if out := call("propose_task_edit", map[string]any{"id": task.ID, "reason": "x", "fields": map[string]any{"script_id": full.ID}}); !strings.Contains(out, refusal) {
		t.Fatalf("a task edit that raises rights was proposed: %s", out)
	}
	if out := call("propose_check_edit", map[string]any{"id": check.ID, "reason": "x", "fields": map[string]any{"config": map[string]any{"script_id": full.ID}}}); !strings.Contains(out, refusal) {
		t.Fatalf("a check edit that raises rights was proposed: %s", out)
	}
	if out := call("propose_task_edit", map[string]any{"id": task.ID, "reason": "x", "fields": map[string]any{"script_id": uuid.NewString()}}); !strings.Contains(out, "no such library script") {
		t.Fatalf("an edit to a script that does not exist was proposed: %s", out)
	}

	// Proposed while both scripts are sandboxed; the script it chooses is then
	// made elevated by a person. Applying it is refused.
	late := proposalID(call("propose_task_edit", map[string]any{"id": task.ID, "reason": "use the other", "fields": map[string]any{"script_id": low2.ID}}))
	rec := f.do("GET", "/api/edit-proposals/"+late, "")
	var review struct {
		Scripts map[string]struct {
			Name string `json:"name"`
			Mode string `json:"execution_mode"`
			Body string `json:"body"`
		} `json:"scripts"`
	}
	if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &review) != nil || review.Scripts[low.ID].Name != low.Name ||
		review.Scripts[low2.ID].Name != low2.Name || review.Scripts[low2.ID].Mode != models.ExecSandboxed || review.Scripts[low2.ID].Body != "echo low2" {
		t.Fatalf("the review does not describe the scripts: %d %s", rec.Code, rec.Body)
	}
	restore := f.asUser(t, "", []string{models.PermTasksView}, nil)
	if rec := f.do("GET", "/api/edit-proposals/"+late, ""); rec.Code != 200 || strings.Contains(rec.Body.String(), "echo low2") || !strings.Contains(rec.Body.String(), low2.Name) {
		t.Fatalf("without scripts.view the review names the script and shows no code: %d %s", rec.Code, rec.Body)
	}
	restore()
	if rec := f.do("PUT", "/api/scripts/"+low2.ID, `{"name":"`+low2.Name+`","shell":"bash","body":"echo low2","category":"Tests","execution_mode":"elevated"}`); rec.Code != 200 {
		t.Fatalf("make the script elevated = %d %s", rec.Code, rec.Body)
	}
	if rec := f.do("POST", "/api/edit-proposals/"+late+"/apply", ""); rec.Code != 409 || !strings.Contains(rec.Body.String(), refusal) {
		t.Fatalf("apply after the script became elevated = %d %s", rec.Code, rec.Body)
	}
	if now, _ := f.store.GetTask(ctx, task.ID); now.ScriptID == nil || *now.ScriptID != low.ID {
		t.Fatalf("the task was pointed at the elevated script: %+v", now)
	}

	// The controls: from elevated to sandboxed, and between sandboxed scripts.
	down := mkTask(full.ID)
	if rec := f.do("POST", "/api/edit-proposals/"+proposalID(call("propose_task_edit", map[string]any{"id": down.ID, "reason": "less", "fields": map[string]any{"script_id": low.ID}}))+"/apply", ""); rec.Code != 200 {
		t.Fatalf("lowering through the script = %d %s", rec.Code, rec.Body)
	}
	if now, _ := f.store.GetTask(ctx, down.ID); now.ScriptID == nil || *now.ScriptID != low.ID {
		t.Fatalf("the lowering edit did not apply: %+v", now)
	}
	third := f.libraryScriptWith(models.ExecSandboxed, "echo third")
	if rec := f.do("POST", "/api/edit-proposals/"+proposalID(call("propose_check_edit", map[string]any{"id": check.ID, "reason": "same rights", "fields": map[string]any{"config": map[string]any{"script_id": third.ID}}}))+"/apply", ""); rec.Code != 200 {
		t.Fatalf("a swap between sandboxed scripts = %d %s", rec.Code, rec.Body)
	}
}

// Runs in the PostgreSQL CI job. To a user restricted to a scope a hidden
// script reads as missing, whatever its state: a proposal awaiting review and
// one with variables answer like an id that was never used.
func TestHiddenScriptStateIsNotToldToScopedUsersE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	_, device := f.device(t)
	hide := func(id string) string {
		t.Helper()
		if err := f.store.SetScriptVisibility(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		return id
	}
	pending := hide(f.pendingLibraryScript())
	withVar, err := f.store.CreateScript(ctx, &models.Script{Name: "var-" + uuid.NewString()[:6], Shell: "bash", Body: "true", Category: "Tests",
		ExecutionMode: models.ExecSandboxed, Variables: []string{"API_KEY"}})
	if err != nil {
		t.Fatal(err)
	}
	hide(withVar.ID)
	restore := f.asUser(t, models.RoleAdmin, nil, []models.UserScope{{ScopeType: models.ScopeAgent, ScopeID: device}})
	defer restore()
	for name, id := range map[string]string{"never used": uuid.NewString(), "awaiting review": pending, "with a variable": withVar.ID} {
		task := `{"agent_id":"` + device + `","name":"x","schedule_kind":"interval","interval_sec":3600,"enabled":true,"script_id":"` + id + `"}`
		if rec := f.do("POST", "/api/tasks", task); rec.Code != 400 || !strings.Contains(rec.Body.String(), "no such library script") {
			t.Errorf("task, %s: %d %s", name, rec.Code, rec.Body)
		}
		check := `{"agent_id":"` + device + `","type":"script","name":"x","interval_sec":300,"enabled":true,"config":{"script_id":"` + id + `"}}`
		if rec := f.do("POST", "/api/checks", check); rec.Code != 400 || !strings.Contains(rec.Body.String(), "no such library script") {
			t.Errorf("check, %s: %d %s", name, rec.Code, rec.Body)
		}
	}
	// The control: one they may see says what is wrong with it.
	if rec := f.do("POST", "/api/tasks", `{"agent_id":"`+device+`","name":"x","schedule_kind":"interval","interval_sec":3600,"enabled":true,"script_id":"`+f.pendingLibraryScript()+`"}`); rec.Code != 409 {
		t.Errorf("a visible script awaiting review = %d %s", rec.Code, rec.Body)
	}
}

// Runs in the PostgreSQL CI job. An edit that names no execution mode keeps the
// stored one, so it is validated and audited as what it is.
func TestEditWithoutAModeIsJudgedByTheStoredOneE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	_, device := f.device(t)
	full := f.libraryScriptWith(models.ExecElevated, "echo full")
	task, err := f.store.CreateTask(ctx, &models.Task{Attachments: models.OnAgent(&device), Name: "ai", ScriptID: &full.ID, ScheduleKind: models.ScheduleInterval,
		IntervalSec: 3600, TimeoutSec: 600, ExecutionMode: models.ExecElevated, ProposedBy: "ai:e2e"})
	if err != nil {
		t.Fatal(err)
	}
	if rec := f.do("PUT", "/api/tasks/"+task.ID, `{"name":"ai","schedule_kind":"interval","interval_sec":3600,"enabled":true}`); rec.Code != 200 {
		t.Fatalf("approve = %d %s", rec.Code, rec.Body)
	}
	var detail map[string]any
	if e := f.audit("task.approve"); e == nil || e.Target != task.ID || json.Unmarshal(e.Detail, &detail) != nil || detail["execution_mode"] != models.ExecElevated {
		t.Fatalf("task.approve must record the mode the runs have: %+v", e)
	}

	check, err := f.store.CreateCheck(ctx, &models.Check{Attachments: models.OnAgent(&device), Type: models.CheckScript, Name: "probe", Config: models.ScriptCheckConfig{ScriptID: full.ID}.Raw(),
		IntervalSec: 300, TimeoutSec: 30, FailureCount: 2, RecoveryCount: 2, Enabled: true, ExecutionMode: models.ExecElevated})
	if err != nil {
		t.Fatal(err)
	}
	body := func(mode string) string {
		return `{"type":"script","name":"probe","interval_sec":300,"timeout_sec":30,` + mode + `"config":{"script_id":"` + full.ID + `","network":"none"}}`
	}
	if rec := f.do("PUT", "/api/checks/"+check.ID, body("")); rec.Code != 400 {
		t.Fatalf("an elevated check took a sandbox option: %d %s", rec.Code, rec.Body)
	}
	// The control: the same edit is fine once the check is sandboxed.
	if rec := f.do("PUT", "/api/checks/"+check.ID, body(`"execution_mode":"sandboxed",`)); rec.Code != 200 {
		t.Fatalf("a sandboxed check with a sandbox option = %d %s", rec.Code, rec.Body)
	}
}
