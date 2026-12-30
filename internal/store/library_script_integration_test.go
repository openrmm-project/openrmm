package store

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/p1ngu/rmm/internal/models"
)

// Tasks and script checks run a library script and nothing else (#349), so a
// script they run cannot be deleted from under them, and a script nobody
// reviewed cannot be switched on behind a task or check. Runs in the
// PostgreSQL CI job.
func newLibraryScript(t *testing.T, f switchFixture, name string, extra func(*models.Script)) *models.Script {
	t.Helper()
	sc := &models.Script{Name: name, Shell: models.ShellBash, Body: "echo " + name, Category: "Tests", ExecutionMode: models.ExecSandboxed}
	if extra != nil {
		extra(sc)
	}
	out, err := f.st.CreateScript(f.ctx, sc)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestLibraryScriptCannotBeDeletedWhileInUseIntegration(t *testing.T) {
	f := newSwitchFixture(t, "library_script_use")
	sc := newLibraryScript(t, f, "in use", nil)

	// Nothing runs it: it deletes.
	unused := newLibraryScript(t, f, "unused", nil)
	if err := f.st.DeleteScriptIfUnused(f.ctx, unused.ID); err != nil {
		t.Fatalf("an unused script was not deleted: %v", err)
	}
	if _, err := f.st.GetScript(f.ctx, unused.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the unused script is still there: %v", err)
	}

	task, err := f.st.CreateTask(f.ctx, &models.Task{Attachments: models.OnAgent(&f.device), Name: "runs it", ScriptID: &sc.ID,
		ScheduleKind: models.ScheduleInterval, IntervalSec: 3600, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	check, err := f.st.CreateCheck(f.ctx, &models.Check{Attachments: models.OnAgent(&f.device), Type: models.CheckScript, Name: "also runs it",
		Config: json.RawMessage(`{"script_id":"` + sc.ID + `"}`), IntervalSec: 60, TimeoutSec: 30, FailureCount: 1, RecoveryCount: 1, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	// Another script check that names a different script does not count.
	other := newLibraryScript(t, f, "other", nil)
	if _, err := f.st.CreateCheck(f.ctx, &models.Check{Attachments: models.OnAgent(&f.device), Type: models.CheckScript, Name: "runs another",
		Config: json.RawMessage(`{"script_id":"` + other.ID + `"}`), IntervalSec: 60, TimeoutSec: 30, FailureCount: 1, RecoveryCount: 1, Enabled: true}); err != nil {
		t.Fatal(err)
	}

	tasks, checks, err := f.st.ScriptUsage(f.ctx, sc.ID)
	if err != nil || tasks != 1 || checks != 1 {
		t.Fatalf("usage = %d tasks, %d checks, %v", tasks, checks, err)
	}
	err = f.st.DeleteScriptIfUnused(f.ctx, sc.ID)
	var inUse *ErrScriptInUse
	if !errors.As(err, &inUse) || inUse.Tasks != 1 || inUse.Checks != 1 || !errors.Is(err, ErrConflict) {
		t.Fatalf("deleting a script in use: %v", err)
	}
	if got, err := f.st.GetScript(f.ctx, sc.ID); err != nil || got.ID != sc.ID {
		t.Fatalf("the script in use was deleted: %v", err)
	}
	if got, err := f.st.GetTask(f.ctx, task.ID); err != nil || got.ScriptID == nil || *got.ScriptID != sc.ID {
		t.Fatalf("the task lost its script: %+v %v", got, err)
	}

	// Once nothing runs it, it goes.
	if err := f.st.DeleteTask(f.ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.st.DeleteScriptIfUnused(f.ctx, sc.ID); !errors.As(err, &inUse) || inUse.Tasks != 0 || inUse.Checks != 1 {
		t.Fatalf("with only the check left: %v", err)
	}
	if err := f.st.DeleteCheck(f.ctx, check.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.st.DeleteScriptIfUnused(f.ctx, sc.ID); err != nil {
		t.Fatalf("a script nothing runs was not deleted: %v", err)
	}
}

func TestLibraryScriptForRefusalsIntegration(t *testing.T) {
	f := newSwitchFixture(t, "library_script_for")
	approved := newLibraryScript(t, f, "approved", nil)
	proposed := newLibraryScript(t, f, "proposed", func(sc *models.Script) { sc.ProposedBy = "ai:test" })
	withVar := newLibraryScript(t, f, "variable", func(sc *models.Script) { sc.Variables = []string{"SOME_KEY"} })

	if _, err := f.st.LibraryScriptFor(f.ctx, "00000000-0000-4000-8000-00000000dead", false); !errors.Is(err, ErrNoSuchScript) {
		t.Errorf("a script that does not exist: %v", err)
	}
	if sc, err := f.st.LibraryScriptFor(f.ctx, approved.ID, true); err != nil || sc.ID != approved.ID {
		t.Errorf("an approved script switched on: %v", err)
	}
	// A proposal can be named by something that is switched off, never by
	// something that is switched on.
	if _, err := f.st.LibraryScriptFor(f.ctx, proposed.ID, false); err != nil {
		t.Errorf("a proposal named by something switched off: %v", err)
	}
	if _, err := f.st.LibraryScriptFor(f.ctx, proposed.ID, true); !errors.Is(err, ErrScriptPending) {
		t.Errorf("a proposal named by something switched on: %v", err)
	}
	// A check carries no script variables to the device.
	if _, err := f.st.LibraryScriptForCheck(f.ctx, withVar.ID, false); !errors.Is(err, models.ErrCheckScriptVariables) {
		t.Errorf("a script check on a script with variables: %v", err)
	}
	if _, err := f.st.LibraryScriptFor(f.ctx, withVar.ID, true); err != nil {
		t.Errorf("a task may run a script with variables: %v", err)
	}
	if _, err := f.st.LibraryScriptForCheck(f.ctx, approved.ID, true); err != nil {
		t.Errorf("a script check on a plain script: %v", err)
	}
	// Nobody is there to fill in a parameter when a task or a check runs.
	withParam := newLibraryScript(t, f, "parameter", func(sc *models.Script) {
		sc.Params = []models.ScriptParam{{Name: "SERVICE", Kind: "enum", Values: []string{"cups"}}}
	})
	if sc, err := f.st.LibraryScriptFor(f.ctx, withParam.ID, false); !errors.Is(err, models.ErrScriptAsksForParameters) || sc == nil {
		t.Errorf("a task on a script with parameters: %v", err)
	}
	if _, err := f.st.LibraryScriptForCheck(f.ctx, withParam.ID, true); !errors.Is(err, models.ErrScriptAsksForParameters) {
		t.Errorf("a script check on a script with parameters: %v", err)
	}
}

// A policy cannot be switched on while a script its tasks or checks run is
// still a proposal: the review shows the script, the fingerprint covers it, and
// approving or changing it changes what the review sealed.
func TestPolicyActivationWaitsForItsScriptsIntegration(t *testing.T) {
	f := newSwitchFixture(t, "policy_scripts")
	proposed := newLibraryScript(t, f, "policy script", func(sc *models.Script) { sc.ProposedBy = "mcp:api" })

	review, err := f.st.CreatePolicyProposal(f.ctx, &PolicyProposal{
		Name: "Workstations", ProposedBy: "mcp:api",
		Assignments: []models.PolicyAssignment{{ScopeType: models.ScopeClient, ScopeID: f.clientID}},
		Tasks:       []models.Task{{Name: "Clean", ScriptID: &proposed.ID, ScheduleKind: models.ScheduleInterval, IntervalSec: 3600}},
		Checks: []models.Check{{Name: "Probe", Type: models.CheckScript, Config: json.RawMessage(`{"script_id":"` + proposed.ID + `"}`),
			IntervalSec: 300, TimeoutSec: 30, FailureCount: 2, RecoveryCount: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if review.PendingScripts != 1 || len(review.Scripts) != 1 || review.Scripts[0].ID != proposed.ID || review.Scripts[0].Body != proposed.Body {
		t.Fatalf("the review does not show the script it would run: %+v", review.Scripts)
	}
	id := review.Policy.ID
	rights := ActivationRights{true, true, true}
	if _, err := f.st.ActivatePolicy(f.ctx, id, "admin", review.Fingerprint, rights); !errors.Is(err, ErrScriptPending) {
		t.Fatalf("a policy was switched on while its script awaited review: %v", err)
	}

	// Approving the script is a person reading its code, and it changes what
	// the review sealed: the one opened before is stale.
	if err := f.st.ApproveScript(f.ctx, proposed, "alice", true); err != nil {
		t.Fatal(err)
	}
	approved, err := f.st.PolicyReview(f.ctx, id)
	if err != nil || approved.PendingScripts != 0 || approved.Fingerprint == review.Fingerprint {
		t.Fatalf("after approving the script: pending=%d same fingerprint=%v %v", approved.PendingScripts, approved.Fingerprint == review.Fingerprint, err)
	}
	if _, err := f.st.ActivatePolicy(f.ctx, id, "admin", review.Fingerprint, rights); !errors.Is(err, ErrReviewStale) {
		t.Fatalf("a review opened before the script was approved: %v", err)
	}

	// Changing the script after the review opened makes that review stale too.
	if _, err := f.st.UpdateScript(f.ctx, &models.Script{ID: proposed.ID, Name: proposed.Name, Shell: proposed.Shell, Body: "echo changed", Category: proposed.Category}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.ActivatePolicy(f.ctx, id, "admin", approved.Fingerprint, rights); !errors.Is(err, ErrReviewStale) {
		t.Fatalf("a review that missed a change to the script: %v", err)
	}
	fresh, err := f.st.PolicyReview(f.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	out, err := f.st.ActivatePolicy(f.ctx, id, "admin", fresh.Fingerprint, rights)
	if err != nil || !out.Policy.Enabled || out.ApprovedTasks != 1 || out.ApprovedChecks != 1 {
		t.Fatalf("activation with the script reviewed: %+v %v", out, err)
	}
}
