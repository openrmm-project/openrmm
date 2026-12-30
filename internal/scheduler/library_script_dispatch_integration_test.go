package scheduler

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/p1ngu/rmm/internal/config"
	"github.com/p1ngu/rmm/internal/hub"
	"github.com/p1ngu/rmm/internal/jobs"
	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/protocol"
	"github.com/p1ngu/rmm/internal/store/storetest"
)

// Tasks and script checks run a library script and nothing else (#349). Runs in
// the PostgreSQL CI job: what the scheduler sends for a script check is the
// library script resolved at that moment, at the lower of the two modes; and a
// check or task whose script is missing, awaiting review, or not a library
// script at all is never sent.
func TestScriptChecksAndTasksRunOnlyLibraryScriptsIntegration(t *testing.T) {
	url := os.Getenv("RMM_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("RMM_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	st := storetest.NewSchema(t, "library_script_dispatch", url)
	live := hub.New()
	js := jobs.New(st, live).WithSettings(&config.Config{SettingsEncryptionKey: "synthetic-library-script-dispatch-key"})
	s := New(st, live, js, nil)

	agent, err := st.CreateAgent(ctx, "library-host", "linux", "amd64", models.MinAgentVersionExecutionMode, "hash-lib", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	frames := live.Add(agent.ID, func() {})

	script := func(name, body, mode string, extra func(*models.Script)) *models.Script {
		t.Helper()
		sc := &models.Script{Name: name, Shell: models.ShellBash, Body: body, Category: "Tests", ExecutionMode: mode}
		if extra != nil {
			extra(sc)
		}
		out, err := st.CreateScript(ctx, sc)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	sandboxed := script("sandboxed probe", "echo sandboxed", models.ExecSandboxed, nil)
	elevated := script("elevated probe", "echo elevated", models.ExecElevated, nil)
	pending := script("proposed probe", "echo proposed", models.ExecSandboxed, func(sc *models.Script) { sc.ProposedBy = "ai:test" })
	withVariable := script("probe with a variable", "echo $SOME_KEY", models.ExecSandboxed, func(sc *models.Script) { sc.Variables = []string{"SOME_KEY"} })

	check := func(name, mode, config string) *models.Check {
		t.Helper()
		c, err := st.CreateCheck(ctx, &models.Check{Attachments: models.OnAgent(&agent.ID), Type: models.CheckScript, Name: name,
			ExecutionMode: mode, Config: json.RawMessage(config), Enabled: true, IntervalSec: 60, TimeoutSec: 15, FailureCount: 2, RecoveryCount: 2})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	// The check's own mode is elevated and its script is sandboxed: the lower
	// applies, so the device runs it sandboxed.
	lowered := check("elevated check, sandboxed script", models.ExecElevated, `{"script_id":"`+sandboxed.ID+`","network":"none"}`)
	// Both elevated: elevated.
	both := check("elevated check, elevated script", models.ExecElevated, `{"script_id":"`+elevated.ID+`"}`)
	// A signed script: its signature goes with a check that runs it in the mode
	// that was signed, and not with one that lowers it.
	signedScript := script("signed probe", "echo signed", models.ExecElevated, nil)
	if err := st.SetScriptSignature(ctx, signedScript.ID, "tester", "synthetic-signature", signedScript.ContentHashNow(), signedScript.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	signed := check("check on a signed script", models.ExecElevated, `{"script_id":"`+signedScript.ID+`"}`)
	signedLowered := check("sandboxed check on a signed elevated script", models.ExecSandboxed, `{"script_id":"`+signedScript.ID+`"}`)
	// Never sent.
	awaiting := check("script awaiting review", models.ExecSandboxed, `{"script_id":"`+pending.ID+`"}`)
	missing := check("script that does not exist", models.ExecSandboxed, `{"script_id":"00000000-0000-4000-8000-00000000dead"}`)
	inline := check("script of its own", models.ExecSandboxed, `{"shell":"bash","script":"echo inline"}`)
	variables := check("script that reads a variable", models.ExecSandboxed, `{"script_id":"`+withVariable.ID+`"}`)

	s.dispatchChecks(ctx, agent.ID, nil, nil, time.Now())
	sent := map[string]protocol.RunCheckMsg{}
	for _, raw := range drainFrames(frames) {
		var env protocol.Envelope
		if json.Unmarshal(raw, &env) != nil || env.Type != protocol.MsgRunCheck {
			continue
		}
		var msg protocol.RunCheckMsg
		if err := json.Unmarshal(env.Data, &msg); err != nil {
			t.Fatal(err)
		}
		sent[msg.CheckID] = msg
	}

	if len(sent) != 4 {
		t.Fatalf("sent %d checks, want only the four that run an approved library script: %+v", len(sent), sent)
	}
	var cfg protocol.ScriptCheckRun
	resolve := func(id string) {
		t.Helper()
		cfg = protocol.ScriptCheckRun{}
		if err := json.Unmarshal(sent[id].Config, &cfg); err != nil {
			t.Fatal(err)
		}
	}
	if m := sent[lowered.ID]; m.ExecutionMode != models.ExecSandboxed {
		t.Errorf("elevated check on a sandboxed script ran %q, want the lower, sandboxed", m.ExecutionMode)
	}
	resolve(lowered.ID)
	if cfg.ScriptID != sandboxed.ID || cfg.Shell != "bash" || cfg.Script != "echo sandboxed" || cfg.Network != "none" {
		t.Errorf("the agent's config = %+v, want the script resolved with the check's own options", cfg)
	}
	if m := sent[both.ID]; m.ExecutionMode != models.ExecElevated {
		t.Errorf("elevated check on an elevated script ran %q, want elevated", m.ExecutionMode)
	}
	resolve(both.ID)
	if cfg.Script != "echo elevated" || cfg.ScriptSignature != "" {
		t.Errorf("the elevated check's config = %+v, want its script and no signature", cfg)
	}
	if resolve(signed.ID); cfg.Script != "echo signed" || cfg.ScriptSignature != "synthetic-signature" {
		t.Errorf("the check on a signed script was sent as %+v", cfg)
	}
	if resolve(signedLowered.ID); cfg.Script != "echo signed" || cfg.ScriptSignature != "" || sent[signedLowered.ID].ExecutionMode != models.ExecSandboxed {
		t.Errorf("the check that lowers the mode was sent as %+v in %q", cfg, sent[signedLowered.ID].ExecutionMode)
	}

	// The ones never sent say why, as unknown, and name no script text.
	for name, c := range map[string]*models.Check{"awaiting review": awaiting, "missing": missing, "inline": inline, "variables": variables} {
		if _, ok := sent[c.ID]; ok {
			t.Errorf("%s: the check was sent to the device", name)
		}
		state, err := st.GetCheckState(ctx, c.ID, agent.ID)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if state.Status != models.CheckUnknown || !strings.Contains(state.LastOutput, "library script") {
			t.Errorf("%s: state = (%q, %q), want unknown naming the library script", name, state.Status, state.LastOutput)
		}
	}

	// Tasks: one that runs a library script, one that carries none.
	task := func(name string, scriptID *string) *models.Task {
		t.Helper()
		out, err := st.CreateTask(ctx, &models.Task{Attachments: models.OnAgent(&agent.ID), Name: name, ScriptID: scriptID,
			ScheduleKind: models.ScheduleInterval, IntervalSec: 60, TimeoutSec: 60, Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	runs := task("runs a library script", &sandboxed.ID)
	_ = task("has no library script", nil)
	s.dispatchTasks(ctx, agent.ID, nil, nil, time.Now())
	var jobMsgs []protocol.JobMsg
	for _, raw := range drainFrames(frames) {
		var env protocol.Envelope
		if json.Unmarshal(raw, &env) != nil || env.Type != protocol.MsgJob {
			continue
		}
		var job protocol.JobMsg
		if err := json.Unmarshal(env.Data, &job); err != nil {
			t.Fatal(err)
		}
		jobMsgs = append(jobMsgs, job)
	}
	if len(jobMsgs) != 1 || jobMsgs[0].Script != "echo sandboxed" || jobMsgs[0].Shell != "bash" {
		t.Fatalf("task jobs = %+v, want only the task that runs a library script, with its body", jobMsgs)
	}
	if jobs, err := st.ListJobs(ctx, agent.ID, 10); err != nil || len(jobs) != 1 || jobs[0].TaskID == nil || *jobs[0].TaskID != runs.ID {
		t.Fatalf("jobs = %+v %v, want one, for the task that has a script", jobs, err)
	}
}

// drainFrames returns what is waiting on an agent's channel.
func drainFrames(ch <-chan []byte) [][]byte {
	var out [][]byte
	for {
		select {
		case raw := <-ch:
			out = append(out, raw)
		default:
			return out
		}
	}
}
