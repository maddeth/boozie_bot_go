package handlers

import (
	"log/slog"
	"net/http"

	"github.com/maddeth/boozie-bot/internal/auth"
	"github.com/maddeth/boozie-bot/internal/services"
)

// EntranceSoundHandler handles /api/entrance-sound/* endpoints.
type EntranceSoundHandler struct {
	svc   *services.EntranceSoundService
	users *services.UserService
	auth  *auth.Middleware
}

// NewEntranceSoundHandler creates a new entrance sound handler.
func NewEntranceSoundHandler(svc *services.EntranceSoundService, users *services.UserService, authMW *auth.Middleware) *EntranceSoundHandler {
	return &EntranceSoundHandler{svc: svc, users: users, auth: authMW}
}

// Register registers entrance sound routes on the given mux.
func (h *EntranceSoundHandler) Register(mux *http.ServeMux) {
	mux.Handle("GET /api/entrance-sound/status", h.auth.AuthenticateToken(http.HandlerFunc(h.status)))
	mux.Handle("POST /api/entrance-sound/clip", h.auth.AuthenticateToken(http.HandlerFunc(h.setClip)))
	mux.Handle("DELETE /api/entrance-sound/clip", h.auth.AuthenticateToken(http.HandlerFunc(h.deleteClip)))
}

// status returns the user's unlock status and current clip.
func (h *EntranceSoundHandler) status(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "Authentication required")
		return
	}

	user, err := h.users.GetBySupabaseID(r.Context(), claims.Subject)
	if err != nil || user == nil || user.TwitchUserID == nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"unlocked":       false,
			"clip":           nil,
			"maxDurationSec": h.svc.MaxDurationMs() / 1000,
		})
		return
	}

	unlocked, err := h.svc.IsUnlocked(r.Context(), *user.TwitchUserID)
	if err != nil {
		logAndError(w, "Failed to check unlock status", err)
		return
	}

	var clip map[string]any
	if unlocked {
		c, err := h.svc.GetClip(r.Context(), *user.TwitchUserID)
		if err != nil {
			slog.Error("failed to get entrance sound clip", "error", err)
		} else if c != nil {
			clip = map[string]any{
				"clipUrl":    c.ClipURL,
				"durationMs": c.DurationMs,
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"unlocked":       unlocked,
		"clip":           clip,
		"maxDurationSec": h.svc.MaxDurationMs() / 1000,
	})
}

// setClip accepts a JSON body with a clip URL and optional duration.
func (h *EntranceSoundHandler) setClip(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "Authentication required")
		return
	}

	user, err := h.users.GetBySupabaseID(r.Context(), claims.Subject)
	if err != nil || user == nil {
		writeError(w, http.StatusNotFound, "User not found")
		return
	}
	if user.TwitchUserID == nil {
		writeError(w, http.StatusBadRequest, "No Twitch account linked")
		return
	}

	unlocked, err := h.svc.IsUnlocked(r.Context(), *user.TwitchUserID)
	if err != nil {
		logAndError(w, "Failed to check unlock status", err)
		return
	}
	if !unlocked {
		writeError(w, http.StatusForbidden, "Entrance sounds not unlocked. Use !buyentrance in chat first.")
		return
	}

	var body struct {
		ClipURL    string `json:"clipUrl"`
		DurationMs int    `json:"durationMs"`
	}
	if err := readJSON(r, &body); err != nil {
		writeError(w, http.StatusBadRequest, "Invalid request body")
		return
	}

	if body.ClipURL == "" {
		writeError(w, http.StatusBadRequest, "clipUrl is required")
		return
	}

	clip, err := h.svc.SetClip(r.Context(), *user.TwitchUserID, user.Username, body.ClipURL, body.DurationMs)
	if err != nil {
		logAndError(w, "Failed to set clip", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"clipUrl":    clip.ClipURL,
		"durationMs": clip.DurationMs,
		"message":    "Clip set successfully",
	})
}

// deleteClip clears the user's entrance sound clip.
func (h *EntranceSoundHandler) deleteClip(w http.ResponseWriter, r *http.Request) {
	claims := auth.GetClaims(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "Authentication required")
		return
	}

	user, err := h.users.GetBySupabaseID(r.Context(), claims.Subject)
	if err != nil || user == nil || user.TwitchUserID == nil {
		writeError(w, http.StatusNotFound, "User not found")
		return
	}

	if err := h.svc.ClearClip(r.Context(), *user.TwitchUserID); err != nil {
		logAndError(w, "Failed to clear clip", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "Clip cleared"})
}
