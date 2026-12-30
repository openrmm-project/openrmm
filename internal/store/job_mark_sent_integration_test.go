package store_test

import (
	"context"
	"os"
	"testing"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/store/storetest"
)

// MarkJobSent moves only a job that is still waiting for its result.
func TestMarkJobSentIntegration(t *testing.T) {
	url := os.Getenv("RMM_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("RMM_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	st := storetest.NewSchema(t, "mark_sent", url)
	a, err := st.CreateAgent(ctx, "pc", "windows", "amd64", "0.14.2", "hash-1", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ from, want string }{
		{models.JobPending, models.JobSent},
		{models.JobSent, models.JobSent},
		{models.JobCompleted, models.JobCompleted},
		{models.JobFailed, models.JobFailed},
		{models.JobRejected, models.JobRejected},
		{models.JobAwaitingApproval, models.JobAwaitingApproval},
	} {
		j, err := st.CreateJob(ctx, &models.Job{AgentID: a.ID, Type: "run_script", Shell: "cmd", Script: "ver", Status: c.from, TimeoutSec: 60, CreatedBy: "t"})
		if err != nil {
			t.Fatal(err)
		}
		if err := st.MarkJobSent(ctx, j.ID); err != nil {
			t.Fatal(err)
		}
		if got, err := st.GetJob(ctx, j.ID); err != nil || got.Status != c.want {
			t.Errorf("MarkJobSent from %s: %v, %v; want %s", c.from, got.Status, err, c.want)
		}
	}
}
