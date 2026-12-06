-- Entrance Sounds feature — slot-based purchase model
-- Run manually against the boozie-bot database.

-- Tracks purchased entrance sound slots (one row per purchase).
-- First purchase also unlocks the feature for the user.
CREATE TABLE IF NOT EXISTS entrance_sound_slots (
    id              SERIAL PRIMARY KEY,
    twitch_user_id   TEXT NOT NULL,
    username         TEXT NOT NULL,
    purchased_at     TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- No unique constraint — users can buy multiple slots.
-- Index for counting slots per user.
CREATE INDEX IF NOT EXISTS idx_entrance_sound_slots_user ON entrance_sound_slots (twitch_user_id);

CREATE TABLE IF NOT EXISTS entrance_sound_clips (
    id              SERIAL PRIMARY KEY,
    twitch_user_id   TEXT NOT NULL,
    username         TEXT NOT NULL,
    clip_url         TEXT NOT NULL,
    duration_ms      INTEGER NOT NULL DEFAULT 7000,
    slot_id           INTEGER REFERENCES entrance_sound_slots(id) ON DELETE CASCADE,
    uploaded_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Prevent the same clip URL being used by different users.
CREATE UNIQUE INDEX IF NOT EXISTS idx_entrance_sound_clips_url ON entrance_sound_clips (clip_url);

-- Migration from previous schema (if upgrading):
-- ALTER TABLE entrance_sound_clips DROP CONSTRAINT IF EXISTS entrance_sound_clips_twitch_user_id_key;
-- DROP TABLE IF EXISTS entrance_sound_unlocks;
