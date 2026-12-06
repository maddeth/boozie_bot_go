-- Entrance Sounds feature — database schema (URL-based, no blob storage)
-- Run manually against the boozie-bot database.

CREATE TABLE IF NOT EXISTS entrance_sound_unlocks (
    id              SERIAL PRIMARY KEY,
    twitch_user_id  TEXT NOT NULL UNIQUE,
    username        TEXT NOT NULL,
    purchased_at    TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS entrance_sound_clips (
    id              SERIAL PRIMARY KEY,
    twitch_user_id  TEXT NOT NULL UNIQUE,
    username        TEXT NOT NULL,
    clip_url        TEXT NOT NULL,
    duration_ms     INTEGER NOT NULL DEFAULT 7000,
    uploaded_at     TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
