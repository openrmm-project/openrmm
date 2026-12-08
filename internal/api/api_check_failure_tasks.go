package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/p1ngu/rmm/internal/models"
	"github.com/p1ngu/rmm/internal/store"
)

// A task that runs on check failure (issue #350) has no targets of its own:
// it runs wherever one of its checks fails. Who may see and change it follows
// from those checks, as it would from a task's own targets: a restricted user
// sees it when one of its checks reaches a device in their scope, and changes
// it only when all of them do, directly.

// taskAccessAttachments returns the attachments that decide access to a task.
func (s *Server) taskAccessAttachments(r *http.Request, t *models.Task) ([]models.Attachment, error) {
	if t.ScheduleKind != models.ScheduleCheckFailure {
		return t.Attachments, nil
	}
	return s.store.TaskTriggerAttachments(r.Context(), t.ID)
}

// requireTriggerChecks checks every check a task would run for: the caller
// may see checks, it exists, it runs on the device (a server rule does not,
// and a task linked to the job failure rule would start itself), and the
// caller may change it.
func (s *Server) requireTriggerChecks(w http.ResponseWriter, r *http.Request, ids []string) bool {
	if !hasPermission(r, models.PermChecksView) {
		writeErr(w, http.StatusForbidden, "missing permission: "+models.PermChecksView)
		return false
	}
	for _, id := range ids {
		c, err := s.store.GetCheck(r.Context(), id)
		if errors.Is(err, store.ErrNotFound) {
			writeErr(w, http.StatusBadRequest, "check "+id+" does not exist")
			return false
		}
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return false
		}
		if models.IsServerRule(c.Type) {
			writeErr(w, http.StatusBadRequest, "a task cannot run for the server rule \""+c.Name+"\"; it runs only for checks that run on the device")
			return false
		}
		visible, manageable, err := s.attachmentAccess(r, c.Attachments)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, err.Error())
			return false
		}
		if !visible {
			writeErr(w, http.StatusBadRequest, "check "+id+" does not exist")
			return false
		}
		if !manageable {
			writeErr(w, http.StatusForbidden, "the check \""+c.Name+"\" applies outside your access scope or through a policy; only an unrestricted administrator may run a task for it")
			return false
		}
	}
	return true
}

// keepTriggerFields carries the trigger settings an update leaves out over
// from the task as it is, when it stays a task that runs on check failure.
func keepTriggerFields(body []byte, t, existing *models.Task) {
	if t.ScheduleKind != models.ScheduleCheckFailure || existing.ScheduleKind != models.ScheduleCheckFailure {
		return
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(body, &raw) != nil {
		return
	}
	if _, ok := raw["trigger_check_ids"]; !ok {
		t.TriggerCheckIDs = existing.TriggerCheckIDs
	}
	if _, ok := raw["trigger_on_warning"]; !ok {
		t.TriggerOnWarning = existing.TriggerOnWarning
	}
	if _, ok := raw["trigger_cooldown_sec"]; !ok {
		t.TriggerCooldownSec = existing.TriggerCooldownSec
	}
	if _, ok := raw["trigger_max_runs"]; !ok {
		t.TriggerMaxRuns = existing.TriggerMaxRuns
	}
}
