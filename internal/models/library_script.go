package models

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/p1ngu/rmm/internal/protocol"
)

// Tasks and script checks run a library script and nothing else (RFC #349).
//
// They are pre-approved, recurring automation: nobody looks at them on each run
// the way a one-off job is looked at. So the code they run has to be an item
// somebody reviewed, with a name, in the inventory, that the signature and the
// execution mode of the RFC can attach to. A task or check says WHICH script
// with script_id; it never carries script text of its own. One-off jobs, whose
// every run is approved, keep taking a script in the request.

// ErrInlineScript is what a request that carries a script of its own to a task
// or a script check gets back. The message is shown to the caller as is.
var ErrInlineScript = errors.New("tasks and script checks run a script from the library and no longer take one of their own: create the script in the library first, then send its script_id")

// ErrScriptRequired is a task or script check that names no library script.
var ErrScriptRequired = errors.New("script_id is required: tasks and script checks run a script from the library")

// ValidateTaskScript checks what a task runs. The shell comes from the library
// script, so a task keeps none of its own; whatever a client sent in shell is
// dropped, and script text is refused.
func ValidateTaskScript(t *Task) error {
	if strings.TrimSpace(t.Script) != "" {
		return ErrInlineScript
	}
	if t.ScriptID == nil || strings.TrimSpace(*t.ScriptID) == "" {
		return ErrScriptRequired
	}
	if _, err := uuid.Parse(*t.ScriptID); err != nil {
		return fmt.Errorf("script_id must be the id of a library script")
	}
	t.Shell, t.Script = "", ""
	return nil
}

// ScriptCheckConfig is the config of a script check: which library script it
// runs, and the sandbox options of the run.
type ScriptCheckConfig struct {
	ScriptID            string `json:"script_id"`
	Network             string `json:"network,omitempty"`
	ConstrainedLanguage bool   `json:"constrained_language,omitempty"`
}

// Raw is the config as it is stored.
func (c ScriptCheckConfig) Raw() json.RawMessage {
	raw, _ := json.Marshal(c)
	return raw
}

// exactConfigKeys refuses a field of a script check config written with other
// letters, "SCRIPT_ID" for one. This server's decoder would read it as the field
// and the console, whose names are exact, would not: a person reviewing the
// check would be shown another script than the one it runs, or none.
func exactConfigKeys(raw json.RawMessage) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return fmt.Errorf("script check config must be a JSON object")
	}
	for name := range fields {
		for _, exact := range []string{"script_id", "network", "constrained_language", "script"} {
			if name != exact && strings.EqualFold(name, exact) {
				return fmt.Errorf("script check config: write %q as %q", name, exact)
			}
		}
	}
	return nil
}

// ParseScriptCheckConfig reads and validates the config of a script check. A
// config that carries script text is refused (ErrInlineScript); the shell the
// old shape carried is ignored, because the library script has one.
func ParseScriptCheckConfig(raw json.RawMessage) (ScriptCheckConfig, error) {
	var in struct {
		ScriptCheckConfig
		Script string `json:"script"`
	}
	if len(raw) == 0 {
		return ScriptCheckConfig{}, ErrScriptRequired
	}
	if err := exactConfigKeys(raw); err != nil {
		return ScriptCheckConfig{}, err
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return ScriptCheckConfig{}, fmt.Errorf("script check config must be a JSON object")
	}
	if strings.TrimSpace(in.Script) != "" {
		return ScriptCheckConfig{}, ErrInlineScript
	}
	cfg := in.ScriptCheckConfig
	if strings.TrimSpace(cfg.ScriptID) == "" {
		return ScriptCheckConfig{}, ErrScriptRequired
	}
	id, err := uuid.Parse(cfg.ScriptID)
	if err != nil {
		return ScriptCheckConfig{}, fmt.Errorf("script config.script_id must be the id of a library script")
	}
	// The JSON reference must match the text form of the library's UUID.
	cfg.ScriptID = id.String()
	return cfg, nil
}

// AgentScriptCheckConfig is the config the agent receives for a script check:
// the library script resolved into what the agent runs, with the check's own
// sandbox options. The agent has no library; the server is what resolves the
// reference, at the moment the check is sent. mode is the one the check runs in.
func AgentScriptCheckConfig(sc *Script, cfg ScriptCheckConfig, mode string) json.RawMessage {
	run := protocol.ScriptCheckRun{
		ScriptID: sc.ID, Shell: sc.Shell, Script: sc.Body,
		Network: cfg.Network, ConstrainedLanguage: cfg.ConstrainedLanguage,
	}
	run.ScriptSignature, run.ScriptParamDefs, run.ScriptVarNames = sc.SignatureFor(sc.Shell, sc.Body, mode)
	raw, _ := json.Marshal(run)
	return raw
}

// ScriptAwaitingReview reports a library script that AI Chat or MCP proposed
// and nobody has approved. Such a script cannot run, so nothing that would run
// it on a schedule may be switched on.
func ScriptAwaitingReview(sc *Script) bool {
	return sc != nil && sc.ProposedBy != "" && sc.ApprovedBy == ""
}

// ErrScriptAwaitingReview is what switching on a task or check does when its
// script has not been reviewed.
var ErrScriptAwaitingReview = errors.New("the library script this runs is a proposal awaiting review: approve the script before switching this on")

// ErrCheckScriptVariables is a script check pointed at a script that binds
// script variables. A check carries no variables to the device; a script that
// reads one would only fail there, so the check is refused up front.
var ErrCheckScriptVariables = errors.New("this script reads script variables, which tasks and jobs can bind but checks cannot: pick a script without variables")

// ErrScriptAsksForParameters is a task or script check pointed at a script with
// parameters. They are filled in by whoever runs it, and nobody is there when a
// task or check runs.
var ErrScriptAsksForParameters = errors.New("this script asks for parameters each time it runs, which tasks and checks cannot fill in: pick a script without parameters")

// ScriptVisibleTo reports whether a user may see a library script. A user
// restricted to a scope of clients (scoped) does not see a script hidden from
// them; everyone else sees every script. It is the one rule every listing,
// lookup and picker applies.
func ScriptVisibleTo(sc *Script, scoped bool) bool {
	return sc == nil || !scoped || !sc.HiddenFromScoped
}

// VisibleScripts is the part of the library a user may see.
func VisibleScripts(all []Script, scoped bool) []Script {
	if !scoped {
		return all
	}
	out := make([]Script, 0, len(all))
	for i := range all {
		if !all[i].HiddenFromScoped {
			out = append(out, all[i])
		}
	}
	return out
}

// ScriptMayBeNamed reports whether a user may point a task or check at a
// script. Seeing it is not enough to name a hidden one that a user restricted to
// a scope already runs: the task or check keeps working and can be edited, but
// they cannot hand the script to anything else. current is the id the task or
// check already names, empty when it is new.
func ScriptMayBeNamed(sc *Script, scoped bool, current string) bool {
	return sc == nil || ScriptVisibleTo(sc, scoped) || sc.ID == current
}

// ReferencedScriptIDs lists, without repeats, the library scripts a set of
// tasks and checks runs.
func ReferencedScriptIDs(tasks, checkFailureTasks []Task, checks []Check) []string {
	seen := map[string]bool{}
	var ids []string
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	for _, group := range [][]Task{tasks, checkFailureTasks} {
		for _, t := range group {
			if t.ScriptID != nil {
				add(*t.ScriptID)
			}
		}
	}
	for _, c := range checks {
		if c.Type != CheckScript {
			continue
		}
		if cfg, err := ParseScriptCheckConfig(c.Config); err == nil {
			add(cfg.ScriptID)
		}
	}
	return ids
}
