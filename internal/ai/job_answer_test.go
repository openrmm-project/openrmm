package ai

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/p1ngu/rmm/internal/models"
)

// Cancelling a job answers with the job as the model may see it: the output is
// bounded and cleaned as get_job_status does, and somebody who may cancel jobs
// but not read them gets neither the output nor the code.
func TestCanceledJobFollowsWhatTheUserMayRead(t *testing.T) {
	job := &models.Job{ID: "j1", Script: "echo code", Stdout: "password=synthetic-hunter2 done", Status: models.JobFailed}
	for _, c := range []struct {
		name         string
		perms        []string
		code, output bool
	}{
		{"jobs.manage alone", []string{models.PermJobsManage}, false, false},
		{"with scripts.view", []string{models.PermJobsManage, models.PermScriptsView}, true, false},
		{"with jobs.view", []string{models.PermJobsManage, models.PermJobsView}, true, true},
	} {
		tc := ToolContext{Permissions: map[string]bool{}}
		for _, p := range c.perms {
			tc.Permissions[p] = true
		}
		out := canceledJobForModel(tc, job)
		if _, has := out["script"]; has != c.code {
			t.Errorf("%s: the code is in the answer = %v", c.name, has)
		}
		if _, has := out["device_output"]; has != c.output {
			t.Errorf("%s: the output is in the answer = %v", c.name, has)
		}
		if out["id"] != "j1" || out["status"] != models.JobFailed {
			t.Errorf("%s: %v", c.name, out)
		}
		raw, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "synthetic-hunter2") {
			t.Errorf("%s: a synthetic secret reached the model", c.name)
		}
	}
}

// The person who reviews an edit reads the config as it will be stored.
func TestEditedScriptCheckConfigIsProposedAsStored(t *testing.T) {
	const id = "3f0c1a52-6a6e-4f0e-9a1c-0d6d3a1b2c3d"
	fields := func() map[string]json.RawMessage {
		return map[string]json.RawMessage{"config": json.RawMessage(`{"shell":"bash","script_id":"` + id + `","note":"runs another script","network":"none"}`)}
	}
	got := fields()
	storedScriptConfig(models.EditCheck, map[string]any{"type": models.CheckScript}, got)
	if string(got["config"]) != `{"script_id":"`+id+`","network":"none"}` {
		t.Fatalf("proposed config = %s", got["config"])
	}
	// The config of another check type, and an edit without one, are left alone.
	got = fields()
	storedScriptConfig(models.EditCheck, map[string]any{"type": models.CheckDiskSpace}, got)
	if string(got["config"]) != string(fields()["config"]) {
		t.Fatalf("another type's config was changed: %s", got["config"])
	}
	none := map[string]json.RawMessage{"name": json.RawMessage(`"x"`)}
	storedScriptConfig(models.EditCheck, map[string]any{"type": models.CheckScript}, none)
	if _, has := none["config"]; has {
		t.Fatal("an edit without a config was given one")
	}
}
