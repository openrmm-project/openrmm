package api

import (
	"context"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/models"
)

// libraryScript saves an approved library script and returns its id. Tasks and
// script checks run a library script and nothing else (#349), so a test that
// needs one makes the script first and names it with script_id.
func (f *scriptFixture) libraryScript() string {
	f.t.Helper()
	sc, err := f.store.CreateScript(context.Background(), &models.Script{
		Name: "fixture-" + uuid.NewString()[:8], Shell: "bash", Body: "true", Category: "Tests", ExecutionMode: models.ExecSandboxed,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return sc.ID
}

// reviewed is the body that approves a library script as it is now: the hash of
// what the person who approves it has just read.
func (f *scriptFixture) reviewed(id string) string {
	f.t.Helper()
	sc, err := f.store.GetScript(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return `{"content_hash":"` + sc.ContentHashNow() + `"}`
}

// pendingLibraryScript saves a library script an AI proposed that nobody has
// approved yet, and returns its id.
func (f *scriptFixture) pendingLibraryScript() string {
	f.t.Helper()
	sc, err := f.store.CreateScript(context.Background(), &models.Script{
		Name: "proposal-" + uuid.NewString()[:8], Shell: "bash", Body: "true", Category: "Tests", ExecutionMode: models.ExecSandboxed,
		ProposedBy: "ai:test",
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return sc.ID
}
