package api

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/auth"
	"github.com/p1ngu/rmm/internal/config"
	"github.com/p1ngu/rmm/internal/hub"
	"github.com/p1ngu/rmm/internal/jobs"
	"github.com/p1ngu/rmm/internal/models"
)

// Runs in the PostgreSQL CI job. jobs.create lets somebody ask for a library
// script to be run, and not read it: the answer names the job and leaves the
// code out, unless they may open the library or the jobs.
func TestRunningALibraryScriptDoesNotShowItsCodeE2EIntegration(t *testing.T) {
	f := newScriptFixture(t)
	ctx := context.Background()
	h := hub.New()
	cfg := &config.Config{APIRateLimit: 10000, SettingsEncryptionKey: "synthetic-run-response-key"}
	f.handler = (&Server{cfg: cfg, store: f.store, hub: h, jobs: jobs.New(f.store, h).WithSettings(cfg)}).Router()
	agent, err := f.store.CreateAgent(ctx, "RUN-"+uuid.NewString()[:6], "linux", "amd64", "0.15.0", "tok-"+uuid.NewString(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	const code = "echo synthetic-library-code"
	sc, err := f.store.CreateScript(ctx, &models.Script{Name: "Run " + uuid.NewString()[:6], Shell: "bash", Body: code, Category: "Tests", ExecutionMode: models.ExecSandboxed})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		perms []string
		shown bool
	}{
		{"jobs.create alone", []string{models.PermJobsCreate}, false},
		{"with scripts.view", []string{models.PermJobsCreate, models.PermScriptsView}, true},
		{"with jobs.view", []string{models.PermJobsCreate, models.PermJobsView}, true},
	} {
		role := "r_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
		if _, err := f.store.CreateRole(ctx, &models.Role{Key: role, Name: "Custom " + role, Permissions: c.perms}); err != nil {
			t.Fatal(err)
		}
		user, err := f.store.CreateUser(ctx, "runner-"+uuid.NewString(), "hash", role)
		if err != nil {
			t.Fatal(err)
		}
		f.token = auth.NewToken()
		if err := f.store.CreateSession(ctx, user.ID, auth.Hash(f.token), time.Now().Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		rec := f.do("POST", "/api/devices/"+agent.ID+"/run-script", `{"script_id":"`+sc.ID+`"}`)
		var job models.Job
		if rec.Code != 201 || json.Unmarshal(rec.Body.Bytes(), &job) != nil || job.ID == "" {
			t.Fatalf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
		if shown := strings.Contains(rec.Body.String(), "synthetic-library-code"); shown != c.shown {
			t.Errorf("%s: the code is in the answer = %v, want %v", c.name, shown, c.shown)
		}
		// What is left out of the answer is still what runs.
		if stored, err := f.store.GetJob(ctx, job.ID); err != nil || stored.Script != code {
			t.Errorf("%s: the job holds %+v (%v)", c.name, stored, err)
		}
	}
}
