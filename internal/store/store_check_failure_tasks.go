package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/p1ngu/rmm/internal/models"
)

// CheckFailureTasks returns the enabled tasks that run when checkID fails. An
// AI proposal counts only once a person accepted it.
func (s *Store) CheckFailureTasks(ctx context.Context, checkID string) ([]models.Task, error) {
	return s.queryTasks(ctx, `SELECT `+taskCols+` FROM tasks t
		WHERE t.enabled AND (t.proposed_by='' OR t.approved_by<>'') AND t.schedule_kind=$2
		  AND EXISTS (SELECT 1 FROM task_check_triggers tr WHERE tr.task_id=t.id AND tr.check_id=$1)
		ORDER BY t.created_at, t.id`, checkID, models.ScheduleCheckFailure)
}

// CheckLastRunTimedOut reports whether the latest finished run of a check on
// a device ended in a timeout that counted as a failure: the server found no
// result by the deadline, or the agent stopped the run at the check's timeout.
// A task that runs on check failure does not start for one.
func (s *Store) CheckLastRunTimedOut(ctx context.Context, checkID, agentID string) (bool, error) {
	var timedOut bool
	err := s.pool.QueryRow(ctx, `SELECT COALESCE((
		SELECT timeout_effect=$3 FROM check_executions
		WHERE check_id=$1 AND agent_id=$2 AND status IN ($4, $5)
		ORDER BY dispatched_at DESC LIMIT 1), false)`,
		checkID, agentID, models.TimeoutEffectCounted,
		models.CheckExecutionCompleted, models.CheckExecutionTimedOut).Scan(&timedOut)
	return timedOut, err
}

// CheckRunClaim asks to run a task for a check that failed on a device.
type CheckRunClaim struct {
	TaskID, TaskName, CheckID, AgentID string
	Alert                              *models.Alert
	CheckName, CheckType, CheckStatus  string
	CheckOutput                        string
	CooldownSec, MaxRuns               int
}

const checkRunCols = `id, task_id, check_id, agent_id, alert_id, job_id, outcome, detail,
	check_name, check_type, check_status, check_output, created_at`

func scanCheckRun(row pgx.Row) (*models.TaskCheckRun, error) {
	var r models.TaskCheckRun
	err := row.Scan(&r.ID, &r.TaskID, &r.CheckID, &r.AgentID, &r.AlertID, &r.JobID, &r.Outcome, &r.Detail,
		&r.CheckName, &r.CheckType, &r.CheckStatus, &r.CheckOutput, &r.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// ClaimCheckRun makes the one decision for a task and an alert. It returns
// the new decision, started or limit, and true; the earlier decision and
// false when the alert already has one, so a retried check state starts
// nothing; or nil and false when the last run for the same check on the same
// device started less than the cooldown ago, which leaves the decision to a
// later result. A limit decision is written to the alert's timeline here; a
// started one is written when its job exists (FinishCheckRun).
func (s *Store) ClaimCheckRun(ctx context.Context, c CheckRunClaim) (*models.TaskCheckRun, bool, error) {
	if c.Alert == nil {
		return nil, false, fmt.Errorf("check run claim without an alert")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// One decision at a time for a task, a check and a device, so the
	// cooldown and the 24-hour count see every run started before.
	lock := "task-check-run:" + c.TaskID + ":" + c.CheckID + ":" + c.AgentID
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lock); err != nil {
		return nil, false, err
	}
	earlier, err := scanCheckRun(tx.QueryRow(ctx, `SELECT `+checkRunCols+` FROM task_check_runs
		WHERE task_id=$1 AND alert_id=$2`, c.TaskID, c.Alert.ID))
	if err == nil {
		return earlier, false, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, false, err
	}
	var cooling bool
	var recent int
	if err := tx.QueryRow(ctx, `SELECT
		COALESCE(bool_or(created_at > now() - make_interval(secs => $4)), false),
		count(*) FILTER (WHERE created_at > now() - interval '24 hours')
		FROM task_check_runs
		WHERE task_id=$1 AND check_id=$2 AND agent_id=$3 AND outcome=$5
		  AND created_at > now() - interval '24 hours' - make_interval(secs => $4)`,
		c.TaskID, c.CheckID, c.AgentID, c.CooldownSec, models.CheckRunStarted).Scan(&cooling, &recent); err != nil {
		return nil, false, err
	}
	if cooling {
		return nil, false, nil
	}
	outcome, detail := models.CheckRunStarted, ""
	if recent >= c.MaxRuns {
		outcome = models.CheckRunLimit
		detail = fmt.Sprintf("It already ran %d times in 24 hours for this check on this device.", recent)
	}
	run, err := scanCheckRun(tx.QueryRow(ctx, `INSERT INTO task_check_runs (
		id, task_id, check_id, agent_id, alert_id, outcome, detail,
		check_name, check_type, check_status, check_output
	) VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) RETURNING `+checkRunCols,
		newID(), c.TaskID, c.CheckID, c.AgentID, c.Alert.ID, outcome, detail,
		c.CheckName, c.CheckType, c.CheckStatus, c.CheckOutput))
	if err != nil {
		return nil, false, err
	}
	if outcome == models.CheckRunLimit {
		if err := addAlertEvent(ctx, tx, c.Alert.ID, models.AlertEventTaskRun, "system", c.Alert.Severity,
			fmt.Sprintf("Task %q did not start: %s", c.TaskName, detail), nil,
			checkRunEventMetadata(run, c.TaskName), time.Now()); err != nil {
			return nil, false, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, false, err
	}
	return run, true, nil
}

func checkRunEventMetadata(run *models.TaskCheckRun, taskName string) map[string]any {
	return map[string]any{"run_id": run.ID, "task_id": run.TaskID, "task_name": taskName,
		"job_id": run.JobID, "outcome": run.Outcome}
}

// LinkCheckRunJob records the job a started run created. The job's dispatch
// reads the check's variables through it (CheckRunForJob), so the link is
// written before the job is sent.
func (s *Store) LinkCheckRunJob(ctx context.Context, runID, jobID string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE task_check_runs SET job_id=$2 WHERE id=$1 AND outcome=$3`,
		runID, jobID, models.CheckRunStarted)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// FinishCheckRun writes a started run to the alert's timeline, with its job,
// or turns it into failed when its job could not be created.
func (s *Store) FinishCheckRun(ctx context.Context, run *models.TaskCheckRun, taskName, severity, failure string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	message := fmt.Sprintf("Task %q started.", taskName)
	if failure != "" {
		failure = truncateRunes(failure, 500)
		updated, err := scanCheckRun(tx.QueryRow(ctx, `UPDATE task_check_runs SET outcome=$2, detail=$3
			WHERE id=$1 RETURNING `+checkRunCols, run.ID, models.CheckRunFailed, failure))
		if err != nil {
			return err
		}
		run = updated
		message = fmt.Sprintf("Task %q could not start: %s", taskName, failure)
	} else {
		current, err := scanCheckRun(tx.QueryRow(ctx, `SELECT `+checkRunCols+` FROM task_check_runs WHERE id=$1`, run.ID))
		if err != nil {
			return err
		}
		run = current
	}
	if err := addAlertEvent(ctx, tx, run.AlertID, models.AlertEventTaskRun, "system", severity,
		message, nil, checkRunEventMetadata(run, taskName), time.Now()); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// CheckRunForJob returns the run that created a job, or ErrNotFound for a
// job no check failure started.
func (s *Store) CheckRunForJob(ctx context.Context, jobID string) (*models.TaskCheckRun, error) {
	return scanCheckRun(s.pool.QueryRow(ctx, `SELECT `+checkRunCols+` FROM task_check_runs WHERE job_id=$1`, jobID))
}

// TaskTriggerAttachments returns the attachments of the checks a task runs
// for: where it can run, and so who may see and change it.
func (s *Store) TaskTriggerAttachments(ctx context.Context, taskID string) ([]models.Attachment, error) {
	ids, err := s.taskTriggerCheckIDs(ctx, taskID)
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	byID, err := checkAttachmentKind.load(ctx, s.pool, ids, false)
	if err != nil {
		return nil, err
	}
	var out []models.Attachment
	for _, id := range ids {
		out = append(out, byID[id]...)
	}
	return out, nil
}

func (s *Store) taskTriggerCheckIDs(ctx context.Context, taskID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT check_id::text FROM task_check_triggers WHERE task_id=$1 ORDER BY check_id`, taskID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// AgentIDsForTaskTriggers resolves every device a task that runs on check
// failure could run on: wherever one of its checks applies.
func (s *Store) AgentIDsForTaskTriggers(ctx context.Context, taskID string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT a.id::text FROM agents a
		WHERE a.revoked_at IS NULL AND EXISTS (
			SELECT 1 FROM task_check_triggers tr JOIN checks c ON c.id=tr.check_id
			WHERE tr.task_id=$1 AND `+checkReachesSQL("c", "a")+`)
		ORDER BY a.hostname, a.id`, taskID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}
