package services

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// EntranceClip represents one of a user's entrance sound clips.
type EntranceClip struct {
	ID            int    `json:"id"`
	TwitchUserID  string `json:"twitchUserId"`
	Username      string `json:"username"`
	ClipURL       string `json:"clipUrl"`
	DurationMs    int    `json:"durationMs"`
}

// EntranceSoundService manages entrance sound unlocks and clip URLs.
type EntranceSoundService struct {
	db       *pgxpool.Pool
	maxDurMs int
}

// NewEntranceSoundService creates a new entrance sound service.
func NewEntranceSoundService(db *pgxpool.Pool, maxDurationSec int) *EntranceSoundService {
	if maxDurationSec <= 0 {
		maxDurationSec = 7
	}
	return &EntranceSoundService{
		db:       db,
		maxDurMs: maxDurationSec * 1000,
	}
}

// MaxDurationMs returns the maximum allowed clip duration in milliseconds.
func (s *EntranceSoundService) MaxDurationMs() int { return s.maxDurMs }

// IsUnlocked reports whether the user has purchased the entrance sound unlock.
func (s *EntranceSoundService) IsUnlocked(ctx context.Context, twitchUserID string) (bool, error) {
	var exists bool
	err := s.db.QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM entrance_sound_unlocks WHERE twitch_user_id = $1)`,
		twitchUserID,
	).Scan(&exists)
	return exists, err
}

// PurchaseUnlock inserts an unlock row. Caller is responsible for deducting eggs.
var ErrAlreadyUnlocked = errors.New("entrance sounds already unlocked")

func (s *EntranceSoundService) PurchaseUnlock(ctx context.Context, twitchUserID, username string) error {
	_, err := s.db.Exec(ctx,
		`INSERT INTO entrance_sound_unlocks (twitch_user_id, username) VALUES ($1, $2)
		 ON CONFLICT (twitch_user_id) DO NOTHING`,
		twitchUserID, username,
	)
	if err != nil {
		return err
	}
	unlocked, err := s.IsUnlocked(ctx, twitchUserID)
	if err != nil {
		return err
	}
	if !unlocked {
		return fmt.Errorf("failed to insert unlock row")
	}
	return nil
}

// GetClips returns all of the user's clips, or empty slice if none.
func (s *EntranceSoundService) GetClips(ctx context.Context, twitchUserID string) ([]EntranceClip, error) {
	rows, err := s.db.Query(ctx,
		`SELECT id, twitch_user_id, username, clip_url, duration_ms
		 FROM entrance_sound_clips WHERE twitch_user_id = $1 ORDER BY id`,
		twitchUserID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var clips []EntranceClip
	for rows.Next() {
		var c EntranceClip
		if err := rows.Scan(&c.ID, &c.TwitchUserID, &c.Username, &c.ClipURL, &c.DurationMs); err != nil {
			return nil, err
		}
		clips = append(clips, c)
	}
	return clips, rows.Err()
}

// GetRandomClip returns a random clip from the user's collection, or nil if none.
func (s *EntranceSoundService) GetRandomClip(ctx context.Context, twitchUserID string) (*EntranceClip, error) {
	clips, err := s.GetClips(ctx, twitchUserID)
	if err != nil {
		return nil, err
	}
	if len(clips) == 0 {
		return nil, nil
	}
	return &clips[rand.Intn(len(clips))], nil
}

// AddClip adds a new clip for the user. Validates URL scheme and duration.
func (s *EntranceSoundService) AddClip(ctx context.Context, twitchUserID, username, clipURL string, durationMs int) (*EntranceClip, error) {
	if !strings.HasPrefix(clipURL, "https://") {
		return nil, fmt.Errorf("clip URL must be HTTPS")
	}
	if durationMs <= 0 || durationMs > s.maxDurMs {
		durationMs = s.maxDurMs
	}

	var c EntranceClip
	err := s.db.QueryRow(ctx,
		`INSERT INTO entrance_sound_clips (twitch_user_id, username, clip_url, duration_ms)
		 VALUES ($1, $2, $3, $4)
		 RETURNING id, twitch_user_id, username, clip_url, duration_ms`,
		twitchUserID, username, clipURL, durationMs,
	).Scan(&c.ID, &c.TwitchUserID, &c.Username, &c.ClipURL, &c.DurationMs)
	if err != nil {
		return nil, fmt.Errorf("adding clip: %w", err)
	}
	slog.Info("entrance sound clip added", "user", username, "url", clipURL, "durationMs", durationMs)
	return &c, nil
}

// IsClipUrlTaken reports whether another user has already claimed this clip URL.
func (s *EntranceSoundService) IsClipUrlTaken(ctx context.Context, twitchUserID, clipURL string) (bool, error) {
	var existingUserID string
	err := s.db.QueryRow(ctx,
		`SELECT twitch_user_id FROM entrance_sound_clips
		 WHERE clip_url = $1 AND twitch_user_id != $2`,
		clipURL, twitchUserID,
	).Scan(&existingUserID)
	if err != nil {
		return false, nil
	}
	return true, nil
}

// RemoveClip deletes a specific clip by ID. Verifies ownership.
func (s *EntranceSoundService) RemoveClip(ctx context.Context, twitchUserID string, clipID int) error {
	_, err := s.db.Exec(ctx,
		`DELETE FROM entrance_sound_clips WHERE id = $1 AND twitch_user_id = $2`,
		clipID, twitchUserID,
	)
	return err
}
