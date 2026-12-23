package models

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/p1ngu/rmm/internal/protocol"
)

const libraryScriptTestID = "00000000-0000-4000-8000-0000000000aa"

// A task runs a library script and nothing else: script text, with or without
// an id, and a missing or malformed id are all refused; a library id passes and
// clears whatever shell the client sent.
func TestValidateTaskScriptAcceptsOnlyALibraryScript(t *testing.T) {
	id := libraryScriptTestID
	bad := ""
	notAnID := "restart-cups"
	for name, tc := range map[string]struct {
		task *Task
		want error
	}{
		"script text of its own":    {&Task{Shell: "bash", Script: "echo hi"}, ErrInlineScript},
		"script text and an id":     {&Task{Script: "echo hi", ScriptID: &id}, ErrInlineScript},
		"no script at all":          {&Task{}, ErrScriptRequired},
		"an empty id":               {&Task{ScriptID: &bad}, ErrScriptRequired},
		"a whitespace-only script":  {&Task{Script: "  \n", ScriptID: nil}, ErrScriptRequired},
		"an id that is not an id":   {&Task{ScriptID: &notAnID}, nil},
		"an id and a stray shell":   {&Task{ScriptID: &id, Shell: "powershell"}, nil},
		"a library script, nothing": {&Task{ScriptID: &id}, nil},
	} {
		err := ValidateTaskScript(tc.task)
		switch name {
		case "an id that is not an id":
			if err == nil || !strings.Contains(err.Error(), "script_id") {
				t.Errorf("%s: %v, want a refusal naming script_id", name, err)
			}
		default:
			if !errors.Is(err, tc.want) && !(tc.want == nil && err == nil) {
				t.Errorf("%s: %v, want %v", name, err, tc.want)
			}
		}
		if err == nil && (tc.task.Shell != "" || tc.task.Script != "") {
			t.Errorf("%s: the task kept a shell or script of its own: %+v", name, tc.task)
		}
	}
	// What a client reads back and sends again, as the console does, carries an
	// empty shell and script and still passes.
	again := &Task{ScriptID: &id, Shell: "", Script: ""}
	if err := ValidateTaskScript(again); err != nil {
		t.Errorf("a task read back and sent again was refused: %v", err)
	}
}

func TestScriptCheckStoresCanonicalUUID(t *testing.T) {
	cfg, err := ParseScriptCheckConfig(json.RawMessage(`{"script_id":"` + strings.ToUpper(libraryScriptTestID) + `"}`))
	if err != nil || cfg.ScriptID != libraryScriptTestID {
		t.Fatalf("script_id = %q, err = %v", cfg.ScriptID, err)
	}
}

func TestParseScriptCheckConfig(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want error
		dead bool // an error that is neither of the two sentinel errors
	}{
		"script text of its own":  {`{"shell":"bash","script":"echo hi"}`, ErrInlineScript, false},
		"script text and an id":   {`{"script_id":"` + libraryScriptTestID + `","script":"echo hi"}`, ErrInlineScript, false},
		"no config":               {``, ErrScriptRequired, false},
		"no id":                   {`{"network":"none"}`, ErrScriptRequired, false},
		"a blank id":              {`{"script_id":"  "}`, ErrScriptRequired, false},
		"an id that is not an id": {`{"script_id":"restart-cups"}`, nil, true},
		"not an object":           {`[1]`, nil, true},
		"a library script":        {`{"script_id":"` + libraryScriptTestID + `"}`, nil, false},
		// The console reads exact names, so the server takes no other: the person
		// who reviews the check has to see the script it runs.
		"the id in other letters":       {`{"SCRIPT_ID":"` + libraryScriptTestID + `"}`, nil, true},
		"two ids, one in other letters": {`{"script_id":"` + libraryScriptTestID + `","Script_Id":"11111111-1111-4111-8111-111111111111"}`, nil, true},
		"an id with a long s":           {`{"script_id":"` + libraryScriptTestID + `","\u017fcript_id":"11111111-1111-4111-8111-111111111111"}`, nil, true},
		"an option in other letters":    {`{"script_id":"` + libraryScriptTestID + `","Network":"none"}`, nil, true},
		"text of its own in capitals":   {`{"script_id":"` + libraryScriptTestID + `","SCRIPT":"echo hi"}`, nil, true},
		"a library script and a shell":  {`{"script_id":"` + libraryScriptTestID + `","shell":"bash"}`, nil, false},
	} {
		cfg, err := ParseScriptCheckConfig(json.RawMessage(tc.raw))
		switch {
		case tc.dead:
			if err == nil {
				t.Errorf("%s: accepted", name)
			}
		case tc.want != nil:
			if !errors.Is(err, tc.want) {
				t.Errorf("%s: %v, want %v", name, err, tc.want)
			}
		default:
			if err != nil || cfg.ScriptID != libraryScriptTestID {
				t.Errorf("%s: %+v %v", name, cfg, err)
			}
		}
	}
}

// The config a check stores keeps the script and the sandbox options and
// nothing else; the one the agent receives has the script resolved.
func TestScriptCheckConfigStoredAndSentToTheAgent(t *testing.T) {
	cfg, err := ParseScriptCheckConfig(json.RawMessage(`{"script_id":"` + libraryScriptTestID + `","network":"none","constrained_language":true,"shell":"cmd","extra":1}`))
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(cfg.Raw(), &stored); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 3 || stored["script_id"] != libraryScriptTestID || stored["network"] != "none" || stored["constrained_language"] != true {
		t.Fatalf("stored = %v", stored)
	}

	sc := &Script{ID: libraryScriptTestID, Shell: "powershell", Body: "Get-Date"}
	var sent struct {
		ScriptID            string `json:"script_id"`
		Shell               string `json:"shell"`
		Script              string `json:"script"`
		Network             string `json:"network"`
		ConstrainedLanguage bool   `json:"constrained_language"`
	}
	if err := json.Unmarshal(AgentScriptCheckConfig(sc, cfg, ExecSandboxed), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.ScriptID != sc.ID || sent.Shell != "powershell" || sent.Script != "Get-Date" || sent.Network != "none" || !sent.ConstrainedLanguage {
		t.Fatalf("sent to the agent = %+v", sent)
	}
}

// The signature of a script goes with a run only when it covers that run: the
// same shell, code and mode, and nothing edited since.
func TestScriptSignatureTravelsOnlyWithTheRunItCovers(t *testing.T) {
	signed := func() *Script {
		sc := &Script{ID: libraryScriptTestID, Shell: "bash", Body: "echo ok", ExecutionMode: ExecElevated,
			Params: []ScriptParam{{Name: "site", Kind: "enum", Values: []string{"hq"}}}, Variables: []string{"SITE_KEY"},
			Signature: "synthetic-signature"}
		sc.SignedHash = sc.ContentHashNow()
		return sc
	}
	sc := signed()
	sig, params, variables := sc.SignatureFor("bash", "echo ok", ExecElevated)
	if sig != sc.Signature || len(params) != 1 || params[0].Name != "site" || len(variables) != 1 || variables[0] != "SITE_KEY" {
		t.Fatalf("control: the signature of this run = (%q, %v, %v)", sig, params, variables)
	}
	edited := signed()
	edited.Body = "echo changed"
	for name, c := range map[string]struct {
		sc                *Script
		shell, body, mode string
	}{
		"another mode":        {signed(), "bash", "echo ok", ExecSandboxed},
		"another shell":       {signed(), "sh", "echo ok", ExecElevated},
		"another code":        {signed(), "bash", "echo other", ExecElevated},
		"edited after it":     {edited, "bash", "echo changed", ExecElevated},
		"a script not signed": {&Script{Shell: "bash", Body: "echo ok", ExecutionMode: ExecElevated}, "bash", "echo ok", ExecElevated},
		"no script":           {nil, "bash", "echo ok", ExecElevated},
	} {
		if sig, params, variables := c.sc.SignatureFor(c.shell, c.body, c.mode); sig != "" || params != nil || variables != nil {
			t.Errorf("%s: carries (%q, %v, %v)", name, sig, params, variables)
		}
	}

	// A script check sends it in what the agent runs, and leaves it out when the
	// check lowers the mode.
	var run protocol.ScriptCheckRun
	if err := json.Unmarshal(AgentScriptCheckConfig(signed(), ScriptCheckConfig{ScriptID: libraryScriptTestID}, ExecElevated), &run); err != nil {
		t.Fatal(err)
	}
	if run.ScriptSignature != "synthetic-signature" || len(run.ScriptParamDefs) != 1 || len(run.ScriptVarNames) != 1 {
		t.Errorf("a signed script check is sent as %+v", run)
	}
	if raw := string(AgentScriptCheckConfig(signed(), ScriptCheckConfig{ScriptID: libraryScriptTestID}, ExecSandboxed)); strings.Contains(raw, "signature") {
		t.Errorf("a check that lowers the mode carries the signature: %s", raw)
	}
}

// A script check is valid only with a library script; the other rules that
// belong to the sandbox still apply.
func TestValidateCheckScriptNeedsALibraryScript(t *testing.T) {
	check := func(mode, config string) *Check {
		return &Check{Name: "probe", Type: CheckScript, ExecutionMode: mode, IntervalSec: 60, TimeoutSec: 30, FailureCount: 2, RecoveryCount: 2, Config: json.RawMessage(config)}
	}
	if err := ValidateCheck(check(ExecSandboxed, `{"shell":"bash","script":"echo hi"}`)); !errors.Is(err, ErrInlineScript) {
		t.Errorf("a script check with a script of its own: %v", err)
	}
	if err := ValidateCheck(check(ExecSandboxed, `{}`)); !errors.Is(err, ErrScriptRequired) {
		t.Errorf("a script check with no script: %v", err)
	}
	ok := check(ExecSandboxed, `{"script_id":"`+libraryScriptTestID+`","network":"none","shell":"bash"}`)
	if err := ValidateCheck(ok); err != nil {
		t.Fatalf("a library script check: %v", err)
	}
	if strings.Contains(string(ok.Config), "shell") {
		t.Errorf("the stored config kept a shell: %s", ok.Config)
	}
	if err := ValidateCheck(check(ExecElevated, `{"script_id":"`+libraryScriptTestID+`","network":"none"}`)); err == nil {
		t.Error("an elevated check accepted the sandbox network option")
	}
}

func TestScriptAwaitingReview(t *testing.T) {
	for name, tc := range map[string]struct {
		sc   *Script
		want bool
	}{
		"nil":                   {nil, false},
		"written by a person":   {&Script{}, false},
		"proposed":              {&Script{ProposedBy: "ai:x"}, true},
		"proposed and approved": {&Script{ProposedBy: "ai:x", ApprovedBy: "alice"}, false},
	} {
		if got := ScriptAwaitingReview(tc.sc); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

// A script hidden from users restricted to a scope (migration 056) is, for them,
// a script that does not exist: not in a listing, not opened, not nameable by a
// new task or check. The one thing they keep is the script a task or check of
// theirs already runs.
func TestHiddenScriptsAreHiddenOnlyFromScopedUsers(t *testing.T) {
	open := Script{ID: "open", Name: "open"}
	secret := Script{ID: "secret", Name: "secret", HiddenFromScoped: true}
	library := []Script{open, secret}

	for _, c := range []struct {
		who     string
		scoped  bool
		visible []string
	}{
		{"an unrestricted user", false, []string{"open", "secret"}},
		{"a user restricted to a scope", true, []string{"open"}},
	} {
		var got []string
		for _, sc := range VisibleScripts(library, c.scoped) {
			got = append(got, sc.ID)
		}
		if strings.Join(got, ",") != strings.Join(c.visible, ",") {
			t.Fatalf("%s sees %v, want %v", c.who, got, c.visible)
		}
		if ScriptVisibleTo(&secret, c.scoped) != !c.scoped {
			t.Fatalf("%s: the hidden script's visibility is wrong", c.who)
		}
		if !ScriptVisibleTo(&open, c.scoped) {
			t.Fatalf("%s: a script nobody hid is hidden", c.who)
		}
	}
	if !ScriptVisibleTo(nil, true) || !ScriptMayBeNamed(nil, true, "") {
		t.Fatal("no script is nothing to hide")
	}

	// Naming: the scoped user keeps what their task already runs, and no other.
	for _, c := range []struct {
		name    string
		sc      *Script
		scoped  bool
		current string
		want    bool
	}{
		{"unrestricted, new task", &secret, false, "", true},
		{"scoped, a visible script", &open, true, "", true},
		{"scoped, new task, hidden script", &secret, true, "", false},
		{"scoped, edit keeping the hidden script", &secret, true, "secret", true},
		{"scoped, edit switching to another hidden script", &Script{ID: "other", HiddenFromScoped: true}, true, "secret", false},
	} {
		if got := ScriptMayBeNamed(c.sc, c.scoped, c.current); got != c.want {
			t.Fatalf("%s: ScriptMayBeNamed = %v, want %v", c.name, got, c.want)
		}
	}
	// The listing of a scoped user is a copy: the library itself is not cut.
	if got := VisibleScripts(library, true); len(library) != 2 || len(got) != 1 {
		t.Fatalf("VisibleScripts changed the library: %d, %d", len(library), len(got))
	}
}
