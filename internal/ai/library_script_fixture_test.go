package ai

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/store"
)

// approvedLibraryScript saves an approved library script and returns its id.
// Tasks and script checks run a library script and nothing else (#349), so the
// tests that propose one name a script made first.
func approvedLibraryScript(t *testing.T, ctx context.Context, st *store.Store) string {
	t.Helper()
	sc, err := st.CreateScript(ctx, &models.Script{
		Name: "fixture-" + uuid.NewString()[:8], Shell: models.ShellBash, Body: "true", Category: "Tests", ExecutionMode: models.ExecSandboxed,
	})
	if err != nil {
		t.Fatal(err)
	}
	return sc.ID
}
