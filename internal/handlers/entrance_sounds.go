package handlers

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/maddeth/boozie-bot/internal/auth"
	"github.com/maddeth/boozie-bot/internal/services"
)

// EntranceSoundHandler handles /api/entrance-sound/* endpoints.
type EntranceSoundHandler struct {
	svc   *services.EntranceSoundService
	users *services.UserService
	eggs  *services.EggService
	auth  *auth.Middleware
}

// NewEntranceSoundHandler creates a new entrance sound handler.
func NewEntranceSoundHandler(svc *services.EntranceSoundService, users *services.UserService, eggs *services.EggService, authMW *auth.Middleware) *EntranceSoundHandler {
	return &EntranceSoundHandler{svc: svc, users: users, eggs: eggs, auth: authMW}
}

// Register registers entrance sound routes on the given mux.
func (h *EntranceSoundHandler) Register(mux *http.ServeMux) {
	mux.Handle("GET /api/entrance-sound/status", h.auth.AuthenticateToken(http.HandlerFunc(h.status)))
	mux.Handle("GET /api/entrance-sound/search", h.auth.AuthenticateToken(http.HandlerFunc(h.searchMyinstants)))
	mux.Handle("POST /api/entrance-sound/clip", h.auth.AuthenticateToken(http.HandlerFunc(h.setClip)))
	mux.Handle("DELETE /api/entrance-sound/clip", h.auth.AuthenticateToken(http.HandlerFunc(h.deleteClip)))

	// Moderator-only: list all users' clips and remove clips by user ID
	mux.Handle("GET /api/entrance-sound/all", h.auth.AuthenticateToken(h.auth.RequireModeratorRole(http.HandlerFunc(h.listAllClips))))
	mux.Handle("DELETE /api/entrance-sound/mod/clip", h.auth.AuthenticateToken(h.auth.RequireModeratorRole(http.HandlerFunc(h.modRemoveClip))))
mux.Handle("POST /api/entrance-sound/buy-slot", h.auth.AuthenticateToken(http.HandlerFunc(h.buySlot)))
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

	var clips []map[string]any
	if unlocked {
		cs, err := h.svc.GetClips(r.Context(), *user.TwitchUserID)
		if err != nil {
			slog.Error("failed to get entrance sound clips", "error", err)
		} else {
			for _, c := range cs {
				clips = append(clips, map[string]any{
					"id":         c.ID,
					"clipUrl":    c.ClipURL,
					"durationMs": c.DurationMs,
				})
			}
		}
	}

	// Count slots
	slots, _ := h.svc.SlotCount(r.Context(), *user.TwitchUserID)

	writeJSON(w, http.StatusOK, map[string]any{
		"unlocked":       unlocked,
		"slots":          slots,
		"clips":          clips,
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

	// Check for duplicate clip URL
	taken, err := h.svc.IsClipUrlTaken(r.Context(), *user.TwitchUserID, body.ClipURL)
	if err != nil {
		logAndError(w, "Failed to check for duplicate clip", err)
		return
	}
	if taken {
		writeError(w, http.StatusConflict, "This sound is already taken by another user. Pick a different one!")
		return
	}

	clip, err := h.svc.AddClip(r.Context(), *user.TwitchUserID, user.Username, body.ClipURL, body.DurationMs)
	if err != nil {
		if errors.Is(err, services.ErrNoAvailableSlot) {
			writeError(w, http.StatusPaymentRequired, "No available slots! Use !buyentrance in chat to buy more.")
			return
		}
		logAndError(w, "Failed to add clip", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"id":         clip.ID,
		"clipUrl":    clip.ClipURL,
		"durationMs": clip.DurationMs,
		"message":    "Sound added!",
	})
}

// deleteClip removes a specific clip by ID.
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

	// Clip ID from query param: DELETE /api/entrance-sound/clip?id=123
	clipIDStr := r.URL.Query().Get("id")
	if clipIDStr == "" {
		writeError(w, http.StatusBadRequest, "Clip 'id' query parameter is required")
		return
	}

	clipID := 0
	fmt.Sscanf(clipIDStr, "%d", &clipID)
	if clipID == 0 {
		writeError(w, http.StatusBadRequest, "Invalid clip id")
		return
	}

	if err := h.svc.RemoveClip(r.Context(), *user.TwitchUserID, clipID); err != nil {
		logAndError(w, "Failed to remove clip", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]string{"message": "Sound removed"})
}


// listAllClips returns all users' clips for moderator management.
func (h *EntranceSoundHandler) listAllClips(w http.ResponseWriter, r *http.Request) {
	clips, err := h.svc.GetAllClips(r.Context())
	if err != nil {
		logAndError(w, "Failed to list all clips", err)
		return
	}

	type clipEntry struct {
		ID           int    `json:"id"`
		TwitchUserID string `json:"twitchUserId"`
		Username     string `json:"username"`
		ClipURL      string `json:"clipUrl"`
		DurationMs   int    `json:"durationMs"`
	}

	entries := make([]clipEntry, len(clips))
	for i, c := range clips {
		entries[i] = clipEntry{
			ID:           c.ID,
			TwitchUserID: c.TwitchUserID,
			Username:     c.Username,
			ClipURL:      c.ClipURL,
			DurationMs:   c.DurationMs,
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"clips": entries,
		"count": len(entries),
	})
}

// modRemoveClip allows a moderator to remove all clips for a target user.
// Does NOT remove the user's purchased slots.
func (h *EntranceSoundHandler) modRemoveClip(w http.ResponseWriter, r *http.Request) {
	targetUserID := r.URL.Query().Get("twitchUserId")
	if targetUserID == "" {
		writeError(w, http.StatusBadRequest, "twitchUserId query parameter is required")
		return
	}

	removed, err := h.svc.RemoveAllClipsByUserID(r.Context(), targetUserID)
	if err != nil {
		logAndError(w, "Failed to remove clips", err)
		return
	}
	if removed == 0 {
		writeJSON(w, http.StatusOK, map[string]any{"message": "No clips found for this user", "removed": 0})
		return
	}

	slog.Info("mod removed entrance sound clips", "targetUserId", targetUserID, "removed", removed)
	writeJSON(w, http.StatusOK, map[string]any{
		"message": "Clips removed. Slots preserved.",
		"removed":  removed,
	})
}

// buySlot deducts eggs and adds an entrance sound slot for the authenticated user.
func (h *EntranceSoundHandler) buySlot(w http.ResponseWriter, r *http.Request) {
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

	cost := h.svc.SlotCost()

	// Check eggs balance
	eggData, err := h.eggs.GetUserEggs(r.Context(), *user.TwitchUserID)
	if err != nil {
		logAndError(w, "Failed to check eggs balance", err)
		return
	}
	have := 0
	if eggData != nil {
		have = eggData.EggsAmount
	}
	if have < cost {
		writeJSON(w, http.StatusPaymentRequired, map[string]any{
			"error":   "Not enough eggs!",
			"have":    have,
			"cost":    cost,
			"slots":   0,
		})
		return
	}

	// Deduct eggs
	_, err = h.eggs.UpdateUserEggs(r.Context(), *user.TwitchUserID, user.Username, -cost)
	if err != nil {
		logAndError(w, "Failed to deduct eggs", err)
		return
	}

	// Add slot
	slotCount, err := h.svc.PurchaseSlot(r.Context(), *user.TwitchUserID, user.Username)
	if err != nil {
		// Refund
		h.eggs.UpdateUserEggs(r.Context(), *user.TwitchUserID, user.Username, cost)
		logAndError(w, "Failed to add slot", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"message": "Slot purchased!",
		"slots":   slotCount,
		"cost":    cost,
		"eggs":    have - cost,
	})
}

// myinstantsMP3RE matches /media/sounds/*.mp3 paths in myinstants HTML.
var myinstantsMP3RE = regexp.MustCompile(`/media/sounds/[^\s"'<>]+\.mp3`)

// searchMyinstants proxies a search query to myinstants.com and returns
// parsed results as JSON. This avoids CORS issues with client-side fetching.
func (h *EntranceSoundHandler) searchMyinstants(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query().Get("q")
	if query == "" {
		writeError(w, http.StatusBadRequest, "Search query 'q' is required")
		return
	}

	// Fetch myinstants search page
	target := "https://www.myinstants.com/en/search/?name=" + query
	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, target, nil)
	if err != nil {
		logAndError(w, "Failed to create request", err)
		return
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		logAndError(w, "Failed to fetch myinstants search", err)
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		writeError(w, http.StatusBadGateway, "myinstants returned "+resp.Status)
		return
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		logAndError(w, "Failed to read myinstants response", err)
		return
	}

	// Parse mp3 URLs from the HTML. The search page contains entries like:
	//   '/en/instant/bruh/', '/media/sounds/movie_1.mp3
	// We extract the /media/sounds/*.mp3 paths and the instant names.
	html := string(body)

	// Find all mp3 matches
	mp3Matches := myinstantsMP3RE.FindAllString(html, -1)

	// Also try to extract instant names from the link text
	// The pattern is: <a href="/en/instant/{slug}/" ... >{name}</a>
	nameRE := regexp.MustCompile(`<a href="/en/instant/[^"]+"[^>]*>([^<]+)</a>`)
	nameMatches := nameRE.FindAllStringSubmatch(html, -1)

	type result struct {
		Name    string `json:"name"`
		ClipURL string `json:"clipUrl"`
		Taken   bool   `json:"taken"`
	}

	var results []result
	seen := make(map[string]bool)
	for i, mp3 := range mp3Matches {
		fullURL := "https://www.myinstants.com" + mp3
		if seen[fullURL] {
			continue
		}
		seen[fullURL] = true

		name := ""
		if i < len(nameMatches) {
			name = strings.TrimSpace(nameMatches[i][1])
		}
		if name == "" {
			// Fallback: derive name from filename
			name = mp3
		}

		results = append(results, result{
			Name:    name,
			ClipURL: fullURL,
		})
	}

	// Check which results are already claimed by other users
	claims := auth.GetClaims(r.Context())
	if claims != nil {
		user, _ := h.users.GetBySupabaseID(r.Context(), claims.Subject)
		if user != nil && user.TwitchUserID != nil {
			for i := range results {
				taken, err := h.svc.IsClipUrlTaken(r.Context(), *user.TwitchUserID, results[i].ClipURL)
				if err == nil && taken {
					results[i].Taken = true
				}
			}
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"results": results,
		"count":   len(results),
	})
}
