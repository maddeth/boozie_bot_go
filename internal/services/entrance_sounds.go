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

// EntranceSoundService manages entrance sound slots and clips.
type EntranceSoundService struct {
	db       *pgxpool.Pool
	maxDurMs int
	cost     int
}

// NewEntranceSoundService creates a new entrance sound service.
func NewEntranceSoundService(db *pgxpool.Pool, maxDurationSec, slotCost int) *EntranceSoundService {
	if maxDurationSec <= 0 {
		maxDurationSec = 7
	}
	if slotCost <= 0 {
		slotCost = 2000
	}
	return &EntranceSoundService{
		db:       db,
		maxDurMs: maxDurationSec * 1000,
		cost:     slotCost,
	}
}

// SlotCost returns the egg cost per slot.
func (s *EntranceSoundService) SlotCost() int { return s.cost }

// MaxDurationMs returns the maximum allowed clip duration in milliseconds.
func (s *EntranceSoundService) MaxDurationMs() int { return s.maxDurMs }

// SlotCount returns the number of slots the user has purchased.
func (s *EntranceSoundService) SlotCount(ctx context.Context, twitchUserID string) (int, error) {
	var count int
	err := s.db.QueryRow(ctx,
		`SELECT COUNT(*) FROM entrance_sound_slots WHERE twitch_user_id = $1`,
		twitchUserID,
	).Scan(&count)
	return count, err
}

// IsUnlocked reports whether the user has at least one slot (i.e. has unlocked the feature).
func (s *EntranceSoundService) IsUnlocked(ctx context.Context, twitchUserID string) (bool, error) {
	count, err := s.SlotCount(ctx, twitchUserID)
	return count > 0, err
}

// PurchaseSlot adds a new slot for the user. Caller handles egg deduction.
// Returns the new slot count.
func (s *EntranceSoundService) PurchaseSlot(ctx context.Context, twitchUserID, username string) (int, error) {
	_, err := s.db.Exec(ctx,
		`INSERT INTO entrance_sound_slots (twitch_user_id, username) VALUES ($1, $2)`,
		twitchUserID, username,
	)
	if err != nil {
		return 0, err
	}
	return s.SlotCount(ctx, twitchUserID)
}

// AvailableSlots returns the number of unused slots (slots - clips).
func (s *EntranceSoundService) AvailableSlots(ctx context.Context, twitchUserID string) (int, error) {
	slots, err := s.SlotCount(ctx, twitchUserID)
	if err != nil {
		return 0, err
	}
	clips, err := s.GetClips(ctx, twitchUserID)
	if err != nil {
		return 0, err
	}
	available := slots - len(clips)
	if available < 0 {
		available = 0
	}
	return available, nil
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

// GetAllClips returns all clips across all users (for moderator management).
func (s *EntranceSoundService) GetAllClips(ctx context.Context) ([]EntranceClip, error) {
	rows, err := s.db.Query(ctx,
		`SELECT id, twitch_user_id, username, clip_url, duration_ms
		 FROM entrance_sound_clips ORDER BY username, id`,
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

// AddClip adds a new clip for the user. Checks that a slot is available.
var ErrNoAvailableSlot = errors.New("no available slots — buy more with !buyentrance")

func (s *EntranceSoundService) AddClip(ctx context.Context, twitchUserID, username, clipURL string, durationMs int) (*EntranceClip, error) {
	if !strings.HasPrefix(clipURL, "https://") {
		return nil, fmt.Errorf("clip URL must be HTTPS")
	}
	if durationMs <= 0 || durationMs > s.maxDurMs {
		durationMs = s.maxDurMs
	}

	// Check available slots
	available, err := s.AvailableSlots(ctx, twitchUserID)
	if err != nil {
		return nil, fmt.Errorf("checking slots: %w", err)
	}
	if available <= 0 {
		return nil, ErrNoAvailableSlot
	}

	var c EntranceClip
	err = s.db.QueryRow(ctx,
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

// RemoveAllClipsByUserID removes ALL clips for a user (e.g. mod cleanup).
// Does NOT remove purchased slots.
func (s *EntranceSoundService) RemoveAllClipsByUserID(ctx context.Context, twitchUserID string) (int, error) {
	tag, err := s.db.Exec(ctx,
		`DELETE FROM entrance_sound_clips WHERE twitch_user_id = $1`,
		twitchUserID,
	)
	if err != nil {
		return 0, err
	}
	return int(tag.RowsAffected()), nil
}
