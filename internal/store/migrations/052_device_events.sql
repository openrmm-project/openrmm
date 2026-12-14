-- Device history (docs/29-device-history.md).
--
-- A device's History tab reads what it has done from the records that already
-- keep their past (jobs, alert events, the audit log) and from this table,
-- which keeps what is otherwise overwritten in place: each OS patch install
-- result (agent_patches holds only the latest), failed patch scans, restarts,
-- agent version changes, and the device going online or offline.
--
-- Rows are append-only from the application's point of view and are removed
-- by the retention sweep (store.PurgeDeviceEvents) or with the device.
CREATE TABLE IF NOT EXISTS device_events (
    id          UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    agent_id    UUID NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    kind        TEXT NOT NULL CONSTRAINT device_events_kind_valid CHECK (kind IN
                    ('patch_installed', 'patch_failed', 'patch_scan_failed',
                     'restarted', 'agent_updated', 'online', 'offline')),
    title       TEXT NOT NULL DEFAULT '',   -- the patch's title, when there is one
    detail      JSONB NOT NULL DEFAULT '{}',
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS idx_device_events_agent ON device_events (agent_id, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_device_events_created ON device_events (created_at);

-- The History tab reads the audit entries about one device by target.
CREATE INDEX IF NOT EXISTS idx_audit_target ON audit_log (target, created_at DESC);
-- … and the alerts raised on it, open or resolved.
CREATE INDEX IF NOT EXISTS idx_alerts_agent_created ON alerts (agent_id, created_at DESC);

-- Connection, agent version and restart changes are recorded from the agents
-- row itself, so every code path that changes them is covered: the socket
-- attach and detach, the offline sweep, heartbeats, re-registration and the
-- inventory's boot time.
CREATE OR REPLACE FUNCTION record_device_event() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.revoked_at IS NOT NULL THEN
        RETURN NULL;
    END IF;
    IF NEW.status IS DISTINCT FROM OLD.status AND NEW.status IN ('online', 'offline') THEN
        INSERT INTO device_events (agent_id, kind) VALUES (NEW.id, NEW.status);
    END IF;
    IF OLD.version <> '' AND NEW.version <> '' AND NEW.version IS DISTINCT FROM OLD.version THEN
        INSERT INTO device_events (agent_id, kind, detail)
        VALUES (NEW.id, 'agent_updated', jsonb_build_object('from', OLD.version, 'to', NEW.version));
    END IF;
    -- last_boot_at moves only past the inventory's jitter allowance, so a
    -- later boot time is a restart. It is dated when the device booted.
    IF OLD.last_boot_at IS NOT NULL AND NEW.last_boot_at > OLD.last_boot_at THEN
        INSERT INTO device_events (agent_id, kind, created_at) VALUES (NEW.id, 'restarted', NEW.last_boot_at);
    END IF;
    RETURN NULL;
END
$$;

DROP TRIGGER IF EXISTS agents_device_events ON agents;
CREATE TRIGGER agents_device_events
    AFTER UPDATE OF status, version, last_boot_at ON agents
    FOR EACH ROW EXECUTE FUNCTION record_device_event();
