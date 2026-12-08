-- Tasks that run when a check fails (issue #350).
--
-- A task whose schedule_kind is 'on_check_failure' has no schedule and no
-- targets of its own. It is linked to one or more checks (task_check_triggers)
-- and runs on the device whose check failed, once per alert, when the alert is
-- active and not suppressed and the check's latest result was not a timeout.
-- trigger_on_warning also lets a warning start it. trigger_cooldown_sec is the
-- least time between two runs for the same check on the same device, and
-- trigger_max_runs caps those runs in 24 hours.
ALTER TABLE tasks
    ADD COLUMN IF NOT EXISTS trigger_on_warning BOOLEAN NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS trigger_cooldown_sec INTEGER NOT NULL DEFAULT 900,
    ADD COLUMN IF NOT EXISTS trigger_max_runs INTEGER NOT NULL DEFAULT 3;
ALTER TABLE tasks DROP CONSTRAINT IF EXISTS tasks_trigger_limits_valid;
ALTER TABLE tasks ADD CONSTRAINT tasks_trigger_limits_valid CHECK (
    trigger_cooldown_sec BETWEEN 60 AND 86400 AND trigger_max_runs BETWEEN 1 AND 100);

CREATE TABLE IF NOT EXISTS task_check_triggers (
    task_id  UUID NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    check_id UUID NOT NULL REFERENCES checks(id) ON DELETE CASCADE,
    PRIMARY KEY (task_id, check_id)
);
CREATE INDEX IF NOT EXISTS idx_task_check_triggers_check ON task_check_triggers (check_id);

-- One decision per task and alert. The unique key is what makes a retried
-- check state start the task once: the retry finds the row and stops. The
-- check's name, type, status and output are kept as they were when the task
-- started, for the job's RMM_CHECK_* variables and the alert timeline.
CREATE TABLE IF NOT EXISTS task_check_runs (
    id           UUID PRIMARY KEY,
    task_id      UUID NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
    check_id     UUID NOT NULL REFERENCES checks(id) ON DELETE CASCADE,
    agent_id     UUID NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    alert_id     UUID NOT NULL REFERENCES alerts(id) ON DELETE CASCADE,
    job_id       UUID REFERENCES jobs(id) ON DELETE SET NULL,
    outcome      TEXT NOT NULL,
    detail       TEXT NOT NULL DEFAULT '',
    check_name   TEXT NOT NULL,
    check_type   TEXT NOT NULL,
    check_status TEXT NOT NULL,
    check_output TEXT NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT task_check_runs_outcome_valid CHECK (outcome IN ('started', 'limit', 'failed')),
    CONSTRAINT task_check_runs_once_per_alert UNIQUE (task_id, alert_id)
);
CREATE INDEX IF NOT EXISTS idx_task_check_runs_recent
    ON task_check_runs (task_id, check_id, agent_id, created_at DESC) WHERE outcome = 'started';
CREATE INDEX IF NOT EXISTS idx_task_check_runs_job ON task_check_runs (job_id) WHERE job_id IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_task_check_runs_alert ON task_check_runs (alert_id);

-- The alert timeline records each decision.
ALTER TABLE alert_events DROP CONSTRAINT IF EXISTS alert_events_type_valid;
ALTER TABLE alert_events ADD CONSTRAINT alert_events_type_valid CHECK (
    event_type IN ('opened', 'occurrence', 'escalated', 'acknowledged',
                   'resolved', 'reopened', 'suppressed', 'unsuppressed', 'task_run'));
