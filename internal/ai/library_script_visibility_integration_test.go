package ai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/p1ngu/rmm/internal/models"
)

// Runs in the PostgreSQL CI job. A script hidden from users restricted to a
// scope (migration 056, #349) is hidden from the assistant acting for one too:
// it is not listed, not read, not offered as a pre-approved action and cannot
// be named by a new task or check. For an unrestricted user nothing changes.
func TestAssistantDoesNotSeeScriptsHiddenFromScopedUsersIntegration(t *testing.T) {
	f := newProposalFixture(t)
	hidden := approvedLibraryScript(t, f.ctx, f.st)
	if err := f.st.SetScriptVisibility(f.ctx, hidden, true); err != nil {
		t.Fatal(err)
	}
	// Both are released for the AI, so the pre-approved list has them to show.
	for _, id := range []string{hidden, f.script} {
		sc, err := f.st.GetScript(f.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.st.SetScriptAIRelease(f.ctx, id, "admin", sc.ContentHashNow(), sc.UpdatedAt); err != nil {
			t.Fatal(err)
		}
	}
	scoped := f.tc()
	scoped.Permissions[models.PermScriptsView] = true
	everyone := scoped
	everyone.ScopeUserID = ""

	has := func(tc ToolContext, tool, args, needle string) bool {
		t.Helper()
		return strings.Contains(Execute(f.ctx, tc, tool, json.RawMessage(args)).Output, needle)
	}

	// ---- Listing ----
	if !has(everyone, "list_scripts", `{}`, hidden) || !has(everyone, "list_scripts", `{}`, f.script) {
		t.Fatal("an unrestricted user must see every script")
	}
	if has(scoped, "list_scripts", `{}`, hidden) || !has(scoped, "list_scripts", `{}`, f.script) {
		t.Fatal("a scoped user must see the visible script and not the hidden one")
	}
	if !has(everyone, "list_preapproved_actions", `{}`, hidden) {
		t.Fatal("an unrestricted user must be offered every released script")
	}
	if has(scoped, "list_preapproved_actions", `{}`, hidden) || !has(scoped, "list_preapproved_actions", `{}`, f.script) {
		t.Fatal("a scoped user must not be offered a hidden script as an action")
	}

	// ---- Reading and running ----
	if !has(everyone, "get_editable_object", `{"kind":"script","id":"`+hidden+`"}`, `"body"`) {
		t.Fatal("an unrestricted user must be able to read the script")
	}
	if !has(scoped, "get_editable_object", `{"kind":"script","id":"`+hidden+`"}`, "not found") {
		t.Fatal("a scoped user read a hidden script")
	}
	run := `{"agent_id":"` + f.mineAgent + `","script_id":"` + hidden + `"}`
	scoped.Permissions[models.PermJobsCreate] = true
	if !has(scoped, "run_preapproved_action", run, "script not found") {
		t.Fatalf("a scoped user ran a hidden script: %s", Execute(f.ctx, scoped, "run_preapproved_action", json.RawMessage(run)).Output)
	}

	// ---- Naming it in a new task or check ----
	res := Execute(f.ctx, scoped, "propose_task", f.taskArgs(f.mineAgent, map[string]any{"script_id": hidden}))
	if !strings.Contains(res.Output, "no such library script") {
		t.Fatalf("a hidden script was named by a scoped user's task: %s", res.Output)
	}
	if tasks, _ := f.st.ListTasks(f.ctx, f.mineAgent, ""); len(tasks) != 0 {
		t.Fatalf("the refused proposal wrote %d task(s)", len(tasks))
	}
	check, _ := json.Marshal(map[string]any{"agent_id": f.mineAgent, "type": "script", "name": "probe", "interval_sec": 300,
		"config": map[string]any{"script_id": hidden}})
	if res := Execute(f.ctx, scoped, "propose_check", check); !strings.Contains(res.Output, "no such library script") {
		t.Fatalf("a hidden script was named by a scoped user's check: %s", res.Output)
	}
	if res := Execute(f.ctx, everyone, "propose_task", f.taskArgs(f.mineAgent, map[string]any{"script_id": hidden})); strings.Contains(res.Output, `"error"`) {
		t.Fatalf("an unrestricted user could not name the script: %s", res.Output)
	}
}
