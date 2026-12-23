-- Tasks and script checks run library scripts only (issue #349).
--
-- Until now a task or a script check could carry the shell and the code of its
-- own. From 0.15.0 each names a script of the library instead, so what runs on
-- a schedule is the same reviewed, versioned, signable object everywhere.
--
-- This migration moves what already exists there. Every task and every script
-- check that holds script text becomes a library script, and the task or check
-- points at it. Nothing about what runs changes: the new script has the shell,
-- the code and the execution mode the task or check had (migration 055 left
-- them `elevated`, and they stay so), and the review state travels with it. A
-- task or check an AI proposed and nobody approved becomes a script that is
-- still a proposal; one a person wrote, or approved, becomes a script that
-- needs no review. No script is released for the AI to run on its own.
--
-- The library is global and tasks and checks are not: a user restricted to some
-- clients reads every script they have scripts.view for, but only the tasks and
-- checks in their scope. The code of the converted items was readable by
-- exactly those users, and may hold values an administrator never meant the
-- whole library to show. So every converted script starts hidden from users
-- restricted to a scope (`hidden_from_scoped`) until an unrestricted
-- administrator decides to show it. They are not listed or opened for such a
-- user, who also cannot pick one for a new task or check; the tasks and checks
-- that already run one keep running.
--
-- The converted script gets an id derived from the item it came from, so the
-- statement can be read back and the audit trail names both.
ALTER TABLE scripts
    ADD COLUMN IF NOT EXISTS hidden_from_scoped BOOLEAN NOT NULL DEFAULT FALSE;

-- Tasks. A task that already runs a library script, or has no code, is left
-- alone.
INSERT INTO scripts (id, name, description, category, shell, body, default_args, params, variables,
                     proposed_by, approved_by, execution_mode, hidden_from_scoped, created_at, updated_at)
SELECT md5('openrmm:converted-task:' || t.id::text)::uuid,
       COALESCE(NULLIF(btrim(t.name), ''), 'Task ' || left(t.id::text, 8)),
       'Converted from the task "' || t.name || '" when tasks began to run library scripts only (0.15.0).',
       'Converted from tasks',
       COALESCE(NULLIF(btrim(t.shell), ''), 'bash'), t.script, '', '[]'::jsonb, '[]'::jsonb,
       t.proposed_by, t.approved_by, t.execution_mode, TRUE, t.created_at, now()
  FROM tasks t
 WHERE t.script_id IS NULL AND btrim(t.script) <> ''
ON CONFLICT (id) DO NOTHING;

INSERT INTO audit_log (id, actor, action, target, detail)
SELECT gen_random_uuid(), 'system:migration-057', 'script.convert',
       md5('openrmm:converted-task:' || t.id::text)::uuid::text,
       jsonb_build_object('from', 'task', 'task_id', t.id, 'name', t.name,
                          'execution_mode', t.execution_mode, 'pending', (t.proposed_by <> '' AND t.approved_by = ''))
  FROM tasks t
 WHERE t.script_id IS NULL AND btrim(t.script) <> '';

UPDATE tasks
   SET script_id = md5('openrmm:converted-task:' || id::text)::uuid, shell = '', script = ''
 WHERE script_id IS NULL AND btrim(script) <> '';

-- A task could hold a library script and leftover text of its own, when a client
-- of the API sent both. The library script is what ran, so the text goes.
UPDATE tasks SET shell = '', script = ''
 WHERE script_id IS NOT NULL AND (script <> '' OR shell <> '');

-- A client of the API could write the config of a script check with other
-- letters ("Script"), and the server and the agent read it all the same. The
-- names are exact from here on, so those are put right first.
UPDATE checks
   SET config = (SELECT jsonb_object_agg(CASE WHEN lower(e.key) IN ('script', 'shell') THEN lower(e.key) ELSE e.key END, e.value)
                   FROM jsonb_each(config) AS e)
 WHERE type = 'script' AND jsonb_typeof(config) = 'object' AND config->'script' IS NULL
   AND config::text ~* '"script" *:';

-- Script checks. The sandbox options stay on the check, which is where they
-- are chosen. Until now a check ran the text it carried and nothing read a
-- script_id in its config, so whatever a client left there is replaced.
INSERT INTO scripts (id, name, description, category, shell, body, default_args, params, variables,
                     proposed_by, approved_by, execution_mode, hidden_from_scoped, created_at, updated_at)
SELECT md5('openrmm:converted-check:' || c.id::text)::uuid,
       COALESCE(NULLIF(btrim(c.name), ''), 'Check ' || left(c.id::text, 8)),
       'Converted from the check "' || c.name || '" when script checks began to run library scripts only (0.15.0).',
       'Converted from checks',
       COALESCE(NULLIF(btrim(c.config->>'shell'), ''), 'bash'), c.config->>'script', '', '[]'::jsonb, '[]'::jsonb,
       c.proposed_by, c.approved_by, c.execution_mode, TRUE, c.created_at, now()
  FROM checks c
 WHERE c.type = 'script' AND btrim(COALESCE(c.config->>'script', '')) <> ''
ON CONFLICT (id) DO NOTHING;

INSERT INTO audit_log (id, actor, action, target, detail)
SELECT gen_random_uuid(), 'system:migration-057', 'script.convert',
       md5('openrmm:converted-check:' || c.id::text)::uuid::text,
       jsonb_build_object('from', 'check', 'check_id', c.id, 'name', c.name,
                          'execution_mode', c.execution_mode, 'pending', (c.proposed_by <> '' AND c.approved_by = ''))
  FROM checks c
 WHERE c.type = 'script' AND btrim(COALESCE(c.config->>'script', '')) <> '';

UPDATE checks
   SET config = jsonb_strip_nulls(jsonb_build_object(
           'script_id', md5('openrmm:converted-check:' || id::text)::uuid::text,
           'network', CASE WHEN config->>'network' = 'none' THEN 'none' END,
           'constrained_language', CASE WHEN config->>'constrained_language' = 'true' THEN TRUE END))
 WHERE type = 'script' AND btrim(COALESCE(config->>'script', '')) <> '';
