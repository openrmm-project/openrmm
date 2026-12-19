-- Allow operators to pin AI chat conversations to the top of their sidebar.
-- pinned_at is NULL when unpinned; ordering by pinned_at DESC NULLS LAST keeps
-- the most recently pinned conversations first, followed by newest unpinned.
ALTER TABLE chat_sessions
    ADD COLUMN IF NOT EXISTS pinned_at TIMESTAMPTZ;
