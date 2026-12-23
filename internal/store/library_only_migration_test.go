package store

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Runs in the PostgreSQL CI job. Migration 057 moves the code tasks and script
// checks carried into the library (#349): what runs, in which shell and mode,
// and whether a person had approved it all travel with it, the converted script
// starts hidden from users restricted to a scope, nothing is released for the
// AI, and every conversion is in the audit trail.
func TestLibraryOnlyMigrationConvertsInlineCodePostgres(t *testing.T) {
	url := os.Getenv("RMM_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("RMM_TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	st := newMigrationTestStore(t, url)
	if err := st.migrate(ctx, migrations[:56]); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// A library script a task already runs, and a task with no code at all.
	libID := uuid.NewString()
	exec(`INSERT INTO scripts (id,name,shell,body,execution_mode) VALUES ($1,'already in the library','bash','echo lib','elevated')`, libID)
	byPerson, proposal, approvedAI, inLibrary, empty := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	leftover, noShell := uuid.NewString(), uuid.NewString()
	task := func(id, name, shell, script, proposedBy, approvedBy string, scriptID any, enabled bool) {
		t.Helper()
		exec(`INSERT INTO tasks (id,name,shell,script,script_id,schedule_kind,interval_sec,enabled,proposed_by,approved_by)
			VALUES ($1,$2,$3,$4,$5,'interval',3600,$6,$7,$8)`, id, name, shell, script, scriptID, enabled, proposedBy, approvedBy)
	}
	task(byPerson, "Clean temp", "sh", "echo cleaned", "", "", nil, true)
	task(proposal, "AI cleanup", "bash", "rm -rf /tmp/x", "ai:alice", "", nil, false)
	task(approvedAI, "AI backup", "bash", "restic backup /", "ai:alice", "bob", nil, true)
	task(inLibrary, "Library task", "bash", "", "", "", libID, true)
	task(empty, "Nothing to run", "bash", "   ", "", "", nil, false)
	// An API client could send both a library script and text, and the library
	// script is what ran; and it could leave the shell out.
	task(leftover, "Both", "sh", "echo leftover", "", "", libID, true)
	task(noShell, "No shell", "", "echo plain", "", "", nil, true)

	byPersonCheck, proposalCheck, diskCheck, oddCheck := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	check := func(id, typ, name, config, proposedBy, approvedBy string, enabled bool) {
		t.Helper()
		exec(`INSERT INTO checks (id,type,name,config,interval_sec,enabled,proposed_by,approved_by) VALUES ($1,$2,$3,$4::jsonb,300,$5,$6,$7)`,
			id, typ, name, config, enabled, proposedBy, approvedBy)
	}
	check(byPersonCheck, "script", "Spooler running", `{"shell":"powershell","script":"Get-Service Spooler","network":"none","constrained_language":true}`, "", "", true)
	check(proposalCheck, "script", "AI probe", `{"shell":"bash","script":"systemctl is-active cups"}`, "mcp:claude", "", false)
	check(diskCheck, "diskspace", "Disk", `{"path":"/"}`, "", "", true)

	// Nothing read a script_id in a check's config before, so any value in it
	// is only something a client left there.
	check(oddCheck, "script", "Odd", `{"script_id":"not-an-id","shell":"","script":"uptime"}`, "", "", true)

	// A client of the API could spell the keys with other letters.
	spelledCheck := uuid.NewString()
	check(spelledCheck, "script", "Spelled", `{"Shell":"sh","Script":"echo \"script\": spelled","network":"none"}`, "", "", true)

	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// ---- Tasks ----
	converted := func(id string) (script, mode, name string) {
		t.Helper()
		tk, err := st.GetTask(ctx, id)
		if err != nil || tk.ScriptID == nil {
			t.Fatalf("task %s was not given a library script: %+v %v", id, tk, err)
		}
		if tk.Script != "" || tk.Shell != "" {
			t.Fatalf("task %s keeps code of its own: shell=%q script=%q", id, tk.Shell, tk.Script)
		}
		return *tk.ScriptID, tk.ExecutionMode, tk.Name
	}
	sid, mode, _ := converted(byPerson)
	sc, err := st.GetScript(ctx, sid)
	if err != nil {
		t.Fatal(err)
	}
	if sc.Body != "echo cleaned" || sc.Shell != "sh" || sc.Name != "Clean temp" || sc.Category != "Converted from tasks" {
		t.Fatalf("converted script = %+v", sc)
	}
	if sc.ExecutionMode != "elevated" || mode != "elevated" {
		t.Fatalf("the mode changed: script %s task %s", sc.ExecutionMode, mode)
	}
	if !sc.HiddenFromScoped || sc.Pending || sc.AIReleased || sc.Signed || len(sc.Variables) != 0 {
		t.Fatalf("a converted script starts hidden, reviewed as the task was, and released for nothing: %+v", sc)
	}

	sid, _, _ = converted(proposal)
	if sc, err = st.GetScript(ctx, sid); err != nil || !sc.Pending || sc.ProposedBy != "ai:alice" || !sc.HiddenFromScoped {
		t.Fatalf("an unreviewed proposal must stay a proposal: %+v %v", sc, err)
	}
	if tk, _ := st.GetTask(ctx, proposal); tk.Enabled {
		t.Fatal("the proposal's task was switched on")
	}
	sid, _, _ = converted(approvedAI)
	if sc, err = st.GetScript(ctx, sid); err != nil || sc.Pending || sc.ProposedBy != "ai:alice" || sc.ApprovedBy != "bob" || sc.AIReleased {
		t.Fatalf("an approved proposal keeps its provenance and is not released for the AI: %+v %v", sc, err)
	}

	if tk, _ := st.GetTask(ctx, inLibrary); tk.ScriptID == nil || *tk.ScriptID != libID {
		t.Fatalf("a task that already runs a library script was changed: %+v", tk)
	}
	if lib, _ := st.GetScript(ctx, libID); lib.HiddenFromScoped {
		t.Fatal("an existing library script was hidden")
	}
	if tk, _ := st.GetTask(ctx, leftover); tk.ScriptID == nil || *tk.ScriptID != libID || tk.Script != "" || tk.Shell != "" {
		t.Fatalf("a task keeps its library script and loses the leftover text: %+v", tk)
	}
	sid, _, _ = converted(noShell)
	if sc, err = st.GetScript(ctx, sid); err != nil || sc.Shell != "bash" || sc.Body != "echo plain" {
		t.Fatalf("a task without a shell = %+v %v", sc, err)
	}
	if tk, _ := st.GetTask(ctx, empty); tk.ScriptID != nil {
		t.Fatalf("a task with no code was given a script: %+v", tk)
	}

	// ---- Script checks ----
	cfgOf := func(id string) map[string]any {
		t.Helper()
		c, err := st.GetCheck(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		var cfg map[string]any
		if err := json.Unmarshal(c.Config, &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	cfg := cfgOf(byPersonCheck)
	if _, has := cfg["script"]; has || cfg["shell"] != nil || cfg["network"] != "none" || cfg["constrained_language"] != true {
		t.Fatalf("a converted check keeps the script id and its sandbox options only: %v", cfg)
	}
	sid, _ = cfg["script_id"].(string)
	if sc, err = st.GetScript(ctx, sid); err != nil || sc.Shell != "powershell" || sc.Body != "Get-Service Spooler" || sc.Category != "Converted from checks" || !sc.HiddenFromScoped || sc.Pending {
		t.Fatalf("converted check script = %+v %v", sc, err)
	}
	cfg = cfgOf(oddCheck)
	sid, _ = cfg["script_id"].(string)
	if sc, err = st.GetScript(ctx, sid); err != nil || sc.Shell != "bash" || sc.Body != "uptime" || cfg["script"] != nil {
		t.Fatalf("a check with something else in script_id = %v %+v %v", cfg, sc, err)
	}
	cfg = cfgOf(spelledCheck)
	sid, _ = cfg["script_id"].(string)
	if sc, err = st.GetScript(ctx, sid); err != nil || sc.Shell != "sh" || sc.Body != `echo "script": spelled` || len(cfg) != 2 || cfg["network"] != "none" {
		t.Fatalf("a check whose keys were spelled with other letters = %v %+v %v", cfg, sc, err)
	}
	cfg = cfgOf(proposalCheck)
	sid, _ = cfg["script_id"].(string)
	if sc, err = st.GetScript(ctx, sid); err != nil || !sc.Pending || sc.ProposedBy != "mcp:claude" {
		t.Fatalf("an unreviewed check proposal must leave a proposal script: %+v %v", sc, err)
	}
	if _, has := cfg["network"]; has {
		t.Fatalf("a sandbox option the check never set appeared: %v", cfg)
	}
	if cfg := cfgOf(diskCheck); cfg["path"] != "/" || cfg["script_id"] != nil {
		t.Fatalf("a check that is not a script check was changed: %v", cfg)
	}

	// ---- The audit trail names every conversion, and nothing is converted twice ----
	var n int
	if err := st.pool.QueryRow(ctx, `SELECT count(*) FROM audit_log WHERE action='script.convert' AND actor='system:migration-057'`).Scan(&n); err != nil || n != 8 {
		t.Fatalf("conversions audited = %d (%v), want 8", n, err)
	}
	var detail string
	if err := st.pool.QueryRow(ctx, `SELECT detail::text FROM audit_log WHERE action='script.convert' AND detail->>'task_id'=$1`, proposal).Scan(&detail); err != nil || !strings.Contains(detail, `"pending": true`) {
		t.Fatalf("the audit record of the proposal = %s (%v)", detail, err)
	}
	if err := st.pool.QueryRow(ctx, `SELECT count(*) FROM scripts WHERE category IN ('Converted from tasks','Converted from checks')`).Scan(&n); err != nil || n != 8 {
		t.Fatalf("converted scripts = %d (%v), want 8", n, err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatalf("reapply migrations: %v", err)
	}
	if err := st.pool.QueryRow(ctx, `SELECT count(*) FROM scripts WHERE category IN ('Converted from tasks','Converted from checks')`).Scan(&n); err != nil || n != 8 {
		t.Fatalf("converted scripts after reapplying = %d (%v), want 8", n, err)
	}

	// ---- Hiding is a flag of its own, and a category count honours it ----
	if err := st.SetScriptVisibility(ctx, sid, false); err != nil {
		t.Fatal(err)
	}
	if sc, _ = st.GetScript(ctx, sid); sc.HiddenFromScoped {
		t.Fatal("the script is still hidden")
	}
	if err := st.SetScriptVisibility(ctx, uuid.NewString(), true); err != ErrNotFound {
		t.Fatalf("hiding a script that does not exist = %v, want ErrNotFound", err)
	}
	count := func(scoped bool) int {
		t.Helper()
		cats, err := st.ListScriptCategories(ctx, scoped)
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range cats {
			if c.Name == "Converted from tasks" {
				return c.Count
			}
		}
		return 0
	}
	if all, scoped := count(false), count(true); all != 4 || scoped != 0 {
		t.Fatalf("category counts: all=%d scoped=%d, want 4 and 0", all, scoped)
	}
}
