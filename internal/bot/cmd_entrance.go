package bot

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/maddeth/boozie-bot/internal/twitch"
)

// cmdBuyEntrance handles !buyentrance — deducts eggs and adds one entrance sound slot.
// Each purchase adds one slot. First purchase also unlocks the feature.
func (b *Bot) cmdBuyEntrance(ctx context.Context, msg *twitch.ChatMessage) {
	if msg.User.ID == "" {
		return
	}

	if b.entranceSoundSvc == nil {
		b.sayf("%s entrance sounds are not configured on this channel", msg.User.DisplayName)
		return
	}

	// Check eggs balance
	eggs, err := b.eggs.GetUserEggs(ctx, msg.User.ID)
	if err != nil {
		slog.Error("failed to get eggs for entrance sound purchase", "error", err, "user", msg.User.Name)
		b.sayf("%s - Could not check your %s", msg.User.DisplayName, b.cfg.PointsName)
		return
	}

	cost := b.entranceSoundCost
	have := 0
	if eggs != nil {
		have = eggs.EggsAmount
	}
	if have < cost {
		b.sayf("%s you need %d %s to buy an entrance sound slot! You have %d %s %s",
			msg.User.DisplayName, cost, b.cfg.PointsName, have, b.cfg.PointsName, b.cfg.PointsEmoji)
		return
	}

	// Check current slot count
	slots, err := b.entranceSoundSvc.SlotCount(ctx, msg.User.ID)
	if err != nil {
		slog.Error("failed to check entrance sound slots", "error", err, "user", msg.User.Name)
		b.sayf("%s - Something went wrong, try again later", msg.User.DisplayName)
		return
	}

	// Deduct eggs
	_, err = b.eggs.UpdateUserEggs(ctx, msg.User.ID, msg.User.Name, -cost)
	if err != nil {
		slog.Error("failed to deduct eggs for entrance sound", "error", err, "user", msg.User.Name)
		b.sayf("%s - Failed to process payment, try again later", msg.User.DisplayName)
		return
	}

	// Add slot
	newSlotCount, err := b.entranceSoundSvc.PurchaseSlot(ctx, msg.User.ID, msg.User.Name)
	if err != nil {
		// Refund on failure
		b.eggs.UpdateUserEggs(ctx, msg.User.ID, msg.User.Name, cost)
		slog.Error("failed to add entrance sound slot", "error", err, "user", msg.User.Name)
		b.sayf("%s - Something went wrong, your %s have been refunded", msg.User.DisplayName, b.cfg.PointsName)
		return
	}

	webAddress := b.cfg.WebAddress
	if webAddress == "" {
		webAddress = "the website"
	}

	if slots == 0 {
		// First purchase — unlock + first slot
		b.sayf("%s entrance sounds unlocked! 🎵 You have 1 slot. Visit %s/entrance-sound to pick your sound!",
			msg.User.DisplayName, webAddress)
	} else {
		b.sayf("%s bought entrance sound slot #%d! 🎵 You now have %d slots total. Visit %s/entrance-sound to add sounds!",
			msg.User.DisplayName, newSlotCount, newSlotCount, webAddress)
	}

	slog.Info("entrance sound slot purchased", "user", msg.User.Name, "slotCount", newSlotCount, "cost", cost)
}

// maybeTriggerEntranceSound checks if this is the user's first message of the
// stream and triggers their entrance sound if eligible.
func (b *Bot) maybeTriggerEntranceSound(ctx context.Context, msg *twitch.ChatMessage) {
	if msg.User.ID == "" || msg.User.ID == b.cfg.BoozieBotUserID {
		return
	}

	if b.entranceSoundSvc == nil || b.streamState == nil {
		return
	}

	// Stream must be live
	if !b.streamState.IsLive() {
		return
	}

	// Check if user already triggered this stream (atomic: LoadOrStore
	// prevents races where two messages from the same user both pass the check)
	_, triggered := b.entranceTriggered.LoadOrStore(msg.User.ID, true)
	if triggered {
		return
	}

	// If in grace period, mark as seen but don't play
	if b.streamState.IsInGracePeriod() {
		return
	}

	// Check if user has unlocked entrance sounds
	unlocked, err := b.entranceSoundSvc.IsUnlocked(ctx, msg.User.ID)
	if err != nil {
		slog.Debug("entrance sound unlock check failed", "error", err, "user", msg.User.Name)
		return
	}
	if !unlocked {
		return
	}

	// Get a random clip from their collection
	clip, err := b.entranceSoundSvc.GetRandomClip(ctx, msg.User.ID)
	if err != nil || clip == nil {
		return
	}

	// Broadcast entrance sound to overlay
	b.ws.Broadcast(map[string]any{
		"type":     "entrance-sound",
		"username": msg.User.DisplayName,
		"audioUrl": clip.ClipURL,
		"duration": clip.DurationMs,
	})

	slog.Info("entrance sound triggered", "user", msg.User.Name, "clip", clip.ClipURL, "clipId", clip.ID)
}

// ResetEntranceSounds clears the per-stream entrance sound trigger tracking.
// Called on the online->offline edge.
func (b *Bot) ResetEntranceSounds() {
	b.entranceTriggered.Range(func(key, _ any) bool {
		b.entranceTriggered.Delete(key)
		return true
	})
}

// StreamState tracks the stream's online status and grace period.
type StreamState struct {
	mu          sync.Mutex
	onlineSince time.Time
	isLive      bool
	gracePeriod time.Duration
}

// NewStreamState creates a StreamState with the given grace period.
func NewStreamState(gracePeriod time.Duration) *StreamState {
	return &StreamState{gracePeriod: gracePeriod}
}

// OnStreamOnline records that the stream went live.
func (s *StreamState) OnStreamOnline() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.isLive = true
	s.onlineSince = time.Now()
}

// OnStreamOffline records that the stream went offline.
func (s *StreamState) OnStreamOffline() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.isLive = false
	s.onlineSince = time.Time{}
}

// IsLive reports whether the stream is currently live.
func (s *StreamState) IsLive() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.isLive
}

// IsInGracePeriod reports whether the stream is still in the intro grace period.
func (s *StreamState) IsInGracePeriod() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.isLive && time.Since(s.onlineSince) < s.gracePeriod
}
