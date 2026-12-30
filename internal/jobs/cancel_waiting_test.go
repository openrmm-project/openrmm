package jobs

import (
	"context"
	"strings"
	"testing"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/protocol"
)

// A job held until its agent is updated was never sent, so the agent cannot
// stop it: cancelling has to finish it on the server, or it would run once the
// agent reports a newer version.
func TestCancelOfAHeldJobIsFinal(t *testing.T) {
	ctx := context.Background()
	svc, fs, sender := newSvc()
	fs.versions["a1"] = "0.14.2"
	j, err := svc.Propose(ctx, "a1", "bash", "uptime", "diag", "admin", false, models.ExecSandboxed)
	if err != nil || j.Status != models.JobPending || sender.calls != 0 {
		t.Fatalf("precondition: the job must be held: %+v %v sends=%d", j, err, sender.calls)
	}
	got, err := svc.Cancel(ctx, j.ID, "admin")
	if err != nil || got.Status != models.JobFailed || got.Stderr != canceledBeforeSend || got.ExitCode == nil || *got.ExitCode != -1 {
		t.Fatalf("cancelled job = %+v %v", got, err)
	}
	if sender.calls != 0 {
		t.Errorf("the agent was contacted about a job it never received (%d sends)", sender.calls)
	}
	if d := fs.auditDetail["job.cancel"]; !strings.Contains(d, `"delivered":false`) || !strings.Contains(d, `"sent":false`) {
		t.Errorf("job.cancel audit = %s", d)
	}
	// The agent is updated and asks for its work.
	fs.versions["a1"] = models.MinAgentVersionExecutionMode
	svc.DispatchPending(ctx, "a1")
	if after, _ := svc.store.GetJob(ctx, j.ID); after.Status != models.JobFailed || sender.calls != 0 {
		t.Fatalf("a cancelled job was sent after the update: %+v sends=%d", after, sender.calls)
	}
	if _, err := svc.Cancel(ctx, j.ID, "admin"); err == nil {
		t.Error("a cancelled job was cancelled twice")
	}
}

// The control: a held job nobody cancelled is sent after the update, and
// cancelling one that was sent still asks the agent to stop it.
func TestHeldJobRunsAfterTheUpdateAndIsCancelledOnTheDevice(t *testing.T) {
	ctx := context.Background()
	svc, fs, sender := newSvc()
	fs.versions["a1"] = "0.14.2"
	j, err := svc.Propose(ctx, "a1", "bash", "uptime", "diag", "admin", false, models.ExecSandboxed)
	if err != nil {
		t.Fatal(err)
	}
	fs.versions["a1"] = models.MinAgentVersionExecutionMode
	svc.DispatchPending(ctx, "a1")
	if got, _ := svc.store.GetJob(ctx, j.ID); got.Status != models.JobSent || sender.calls != 1 {
		t.Fatalf("the held job was not sent: %+v sends=%d", got, sender.calls)
	}
	got, err := svc.Cancel(ctx, j.ID, "admin")
	if err != nil || got.Status != models.JobSent || sender.calls != 2 {
		t.Fatalf("cancel of a sent job = %+v %v sends=%d", got, err, sender.calls)
	}
	if d := fs.auditDetail["job.cancel"]; !strings.Contains(d, `"delivered":true`) {
		t.Errorf("job.cancel audit = %s", d)
	}
}

// hookSender runs hook while the first frame is on its way and keeps the types
// of the frames that left.
type hookSender struct {
	hook  func()
	types []string
}

func (s *hookSender) Send(_ string, msg []byte) bool {
	if s.hook != nil {
		h := s.hook
		s.hook = nil
		h()
	}
	for _, typ := range []string{protocol.MsgJobCancel, protocol.MsgJob} {
		if strings.Contains(string(msg), `"type":"`+typ+`"`) {
			s.types = append(s.types, typ)
			break
		}
	}
	return true
}

// Cancelled between the moment dispatch read the job and the moment the frame
// left: the record stays cancelled and the device is told to stop.
func TestCancelDuringDispatchStaysCancelled(t *testing.T) {
	ctx := context.Background()
	fs, sender := newFakeStore(), &hookSender{}
	svc := New(fs, sender)
	j, err := fs.CreateJob(ctx, &models.Job{AgentID: "a1", Type: models.JobRunScript, Status: models.JobPending, Shell: "bash", Script: "true", ExecutionMode: models.ExecSandboxed})
	if err != nil {
		t.Fatal(err)
	}
	sender.hook = func() {
		if got, err := svc.Cancel(ctx, j.ID, "admin"); err != nil || got.Status != models.JobFailed {
			t.Errorf("cancel = %+v %v", got, err)
		}
	}
	svc.dispatch(ctx, j)
	if got, _ := fs.GetJob(ctx, j.ID); got.Status != models.JobFailed || got.Stderr != canceledBeforeSend {
		t.Fatalf("the cancelled job came back: %+v", got)
	}
	if strings.Join(sender.types, ",") != protocol.MsgJob+","+protocol.MsgJobCancel {
		t.Fatalf("frames = %v, want the job and then its cancel", sender.types)
	}

	// The control: nobody cancels, so the job is sent and nothing stops it.
	sender.types = nil
	k, _ := fs.CreateJob(ctx, &models.Job{AgentID: "a1", Type: models.JobRunScript, Status: models.JobPending, Shell: "bash", Script: "true", ExecutionMode: models.ExecSandboxed})
	svc.dispatch(ctx, k)
	if got, _ := fs.GetJob(ctx, k.ID); got.Status != models.JobSent || strings.Join(sender.types, ",") != protocol.MsgJob {
		t.Fatalf("control: %+v frames=%v", got, sender.types)
	}
}
