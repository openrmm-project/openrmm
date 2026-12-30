package api

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/store"
)

// Acting on a job answers with the job. Its output is for whoever may see the
// jobs, and its code for them or whoever may open the library.
func TestJobAnswerFollowsWhatTheCallerMayRead(t *testing.T) {
	job := &models.Job{ID: "j1", Script: "echo code", Stdout: "out", Stderr: "err", Status: models.JobPending}
	for _, c := range []struct {
		name           string
		perms          []string
		code, printout bool
	}{
		{"jobs.manage alone", []string{models.PermJobsManage}, false, false},
		{"with scripts.view", []string{models.PermJobsManage, models.PermScriptsView}, true, false},
		{"with jobs.view", []string{models.PermJobsManage, models.PermJobsView}, true, true},
	} {
		set := map[string]bool{}
		for _, p := range c.perms {
			set[p] = true
		}
		r := httptest.NewRequest("POST", "/api/jobs/j1/approve", nil)
		got := jobFor(r.WithContext(context.WithValue(r.Context(), permsKey, set)), job)
		if (got.Script != "") != c.code || (got.Stdout != "") != c.printout || (got.Stderr != "") != c.printout {
			t.Errorf("%s: %+v", c.name, got)
		}
		if got.ID != job.ID || got.Status != job.Status {
			t.Errorf("%s: the answer lost what the job is: %+v", c.name, got)
		}
	}
	if job.Script == "" || job.Stdout == "" {
		t.Fatal("the job itself was changed")
	}
	if jobFor(httptest.NewRequest("POST", "/", nil), nil) != nil {
		t.Fatal("no job is still no job")
	}
}

// A script can change after a task or check was pointed at it. What it asks for
// then keeps the task or check from running, never from being switched off.
func TestAnUnfitScriptDoesNotKeepWhatRunsItSwitchedOn(t *testing.T) {
	sc := &models.Script{ID: "s1"}
	for _, err := range []error{models.ErrScriptAsksForParameters, models.ErrCheckScriptVariables} {
		if !stillSwitchesOff(err, sc, false, "s1") {
			t.Errorf("%v: it cannot be switched off", err)
		}
		if stillSwitchesOff(err, sc, true, "s1") {
			t.Errorf("%v: it can be left switched on", err)
		}
		if stillSwitchesOff(err, sc, false, "another") || stillSwitchesOff(err, sc, false, "") {
			t.Errorf("%v: it can be newly chosen", err)
		}
	}
	for _, err := range []error{nil, store.ErrNoSuchScript, store.ErrScriptPending, errors.New("database")} {
		if stillSwitchesOff(err, sc, false, "s1") {
			t.Errorf("%v is not about what the script asks for", err)
		}
	}
}
