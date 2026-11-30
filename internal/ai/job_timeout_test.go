package ai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/p1ngu/rmm/internal/models"
)

func TestAIToolSchemasExposeJobTimeout(t *testing.T) {
	byName := map[string]Tool{}
	for _, tool := range Tools() {
		byName[tool.Function.Name] = tool
	}
	for _, name := range []string{"propose_script", "propose_bulk_deploy", "propose_task", "propose_policy"} {
		tool, ok := byName[name]
		if !ok {
			t.Fatalf("tool %q not found", name)
		}
		raw := string(tool.Function.Parameters)
		if !strings.Contains(raw, `"timeout_sec"`) {
			t.Errorf("tool %q schema does not declare timeout_sec", name)
		}
	}
	editTool, ok := byName["propose_task_edit"]
	if !ok {
		t.Fatal("propose_task_edit not found")
	}
	if !strings.Contains(string(editTool.Function.Parameters), "timeout_sec") {
		t.Error("propose_task_edit description does not list timeout_sec")
	}
}

func TestProposedTaskArgsTimeoutValidation(t *testing.T) {
	tc := ToolContext{Actor: "alice"}
	base := proposedTaskArgs{
		Name: "Nightly backup", Shell: models.ShellBash, Script: "restic backup /",
		ScheduleKind: models.ScheduleDaily, RunAtMinute: 120, Timezone: "UTC",
	}

	// Omitted defaults to 600s.
	tk, err := base.task(tc)
	if err != nil || tk.TimeoutSec != models.DefaultJobTimeoutSec {
		t.Fatalf("omitted timeout = (%v, %v), want %d", tk, err, models.DefaultJobTimeoutSec)
	}

	// Custom valid timeout preserved.
	custom := 7200
	withCustom := base
	withCustom.TimeoutSec = &custom
	tk, err = withCustom.task(tc)
	if err != nil || tk.TimeoutSec != 7200 {
		t.Fatalf("custom timeout = (%v, %v), want 7200", tk, err)
	}

	// Explicit 0 or out-of-range rejected.
	for _, bad := range []int{-1, 0, 4, 86401} {
		v := bad
		arg := base
		arg.TimeoutSec = &v
		if _, err := arg.task(tc); err == nil {
			t.Errorf("proposedTaskArgs.task(timeout_sec=%d) expected error", bad)
		}
	}
}

func TestValidateEditedTaskTimeout(t *testing.T) {
	baseObj := map[string]any{
		"name": "Nightly backup", "shell": "bash", "script": "backup.sh",
		"schedule_kind": "interval", "interval_sec": 3600, "timezone": "UTC", "timeout_sec": 600, "enabled": true,
	}

	if err := validateEditedObject(models.EditTask, baseObj, map[string]json.RawMessage{
		"timeout_sec": json.RawMessage(`7200`),
	}); err != nil {
		t.Fatalf("valid timeout_sec edit rejected: %v", err)
	}

	for _, raw := range []string{`0`, `null`, `-1`, `4`, `86401`} {
		if err := validateEditedObject(models.EditTask, baseObj, map[string]json.RawMessage{
			"timeout_sec": json.RawMessage(raw),
		}); err == nil {
			t.Errorf("invalid timeout_sec=%s edit unexpectedly accepted", raw)
		}
	}
}

func TestJobForModelIncludesTimeoutSec(t *testing.T) {
	out := jobForModel(&models.Job{ID: "j1", AgentID: "a1", Type: models.JobRunScript, Shell: "bash", Script: "echo", TimeoutSec: 3600})
	if out["timeout_sec"] != 3600 {
		t.Fatalf("jobForModel timeout_sec = %v, want 3600", out["timeout_sec"])
	}
}
