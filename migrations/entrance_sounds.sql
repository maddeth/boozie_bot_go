-- Entrance Sounds feature — database schema (multiple clips per user)
-- Run manually against the boozie-bot database.

CREATE TABLE IF NOT EXISTS entrance_sound_unlocks (
    id              SERIAL PRIMARY KEY,
    twitch_user_id  TEXT NOT NULL UNIQUE,
    username        TEXT NOT NULL,
    purchased_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS entrance_sound_clips (
    id              SERIAL PRIMARY KEY,
    twitch_user_id  TEXT NOT NULL,
    username        TEXT NOT NULL,
    clip_url        TEXT NOT NULL,
    duration_ms     INTEGER NOT NULL DEFAULT 7000,
    uploaded_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Allow multiple clips per user (no unique on twitch_user_id).
-- Prevent the same clip URL being used by different users.
CREATE UNIQUE INDEX IF NOT EXISTS idx_entrance_sound_clips_url ON entrance_sound_clips (clip_url);

-- If upgrading from the single-clip schema, drop the old unique constraint:
-- ALTER TABLE entrance_sound_clips DROP CONSTRAINT IF EXISTS entrance_sound_clips_twitch_user_id_key;
