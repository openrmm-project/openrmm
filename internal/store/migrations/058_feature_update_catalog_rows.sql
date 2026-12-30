-- Microsoft gives a Windows feature update the same KB as the monthly security
-- update it ships with (KB5143579 is both the December 2026 security update and
-- "Windows 11, version 26H2"). With one catalog row for each KB, a decision on
-- one was a decision on the other, and the row's classification changed with
-- every report. A feature update now has a row of its own: the catalog is unique
-- on the operating system, the identifier and whether it is a feature update.
ALTER TABLE patches DROP CONSTRAINT patches_os_identifier_key;
CREATE UNIQUE INDEX patches_os_identifier_upgrade_key
    ON patches (os, identifier, (classification = 'upgrade'));

-- Rows that hold a feature update today: by their class, by their title, or by
-- the title a device event kept if a later report replaced it. The row stays the
-- feature update, with its devices, and with a person's approvals
-- if it read as the feature update until now.
CREATE TEMP TABLE feature_update_rows ON COMMIT DROP AS
SELECT p.id, p.title ~* '^(feature update to windows |windows 1[01], version [0-9]{2}h[12])' AS titled,
       p.classification = 'upgrade' AS classed, e.title AS event_title
  FROM patches p LEFT JOIN (
        SELECT DISTINCT ON (detail->>'identifier') detail->>'identifier' AS identifier, title FROM device_events
         WHERE kind IN ('patch_installed', 'patch_failed')
           AND title ~* '^(feature update to windows |windows 1[01], version [0-9]{2}h[12])'
         ORDER BY detail->>'identifier', created_at DESC) e ON e.identifier = p.identifier
 WHERE p.os = 'windows';
DELETE FROM feature_update_rows f USING patches p
 WHERE p.id = f.id AND NOT f.classed AND NOT f.titled AND f.event_title IS NULL;

-- The ordinary update with the same KB gets a new row, with the decisions
-- already recorded for the KB, which covered both, and the day it was first seen,
-- which a patch policy counts its delay from. It has no title, and the console
-- does not list it, until a device reports it.
CREATE TEMP TABLE feature_update_twins ON COMMIT DROP AS
SELECT f.id AS old_id, gen_random_uuid() AS new_id FROM feature_update_rows f;

UPDATE patches p SET classification = 'upgrade',
       title = CASE WHEN f.titled OR f.event_title IS NULL THEN p.title ELSE f.event_title END
  FROM feature_update_rows f WHERE p.id = f.id;

INSERT INTO patches (id, os, identifier, title, classification, kb, first_seen, last_seen)
SELECT t.new_id, p.os, p.identifier, '', 'other', p.kb, p.first_seen, p.last_seen
  FROM feature_update_twins t JOIN patches p ON p.id = t.old_id;
INSERT INTO patch_approvals (id, patch_id, scope_type, scope_id, decision, source, actor, created_at)
SELECT gen_random_uuid(), t.new_id, pa.scope_type, pa.scope_id, pa.decision, pa.source, pa.actor, pa.created_at
  FROM feature_update_twins t JOIN patch_approvals pa ON pa.patch_id = t.old_id;

-- Only a person approves a feature update. A policy's approval for one device
-- would hide the wider approval a person gave, and the feature update would wait
-- on that device for good. A person's approval does not count either when the
-- row read as the monthly update: it moves to that update, and the feature
-- update waits for a decision of its own. Declines stay on both.
DELETE FROM patch_approvals pa USING feature_update_rows f
 WHERE pa.patch_id = f.id AND pa.decision = 'approve'
   AND (pa.source = 'policy' OR NOT (f.titled OR f.classed));
