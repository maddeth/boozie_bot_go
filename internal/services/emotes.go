package services

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Emote represents a single emote from any provider.
type Emote struct {
	Name      string `json:"name"`
	ID        string `json:"id"`
	URL       string `json:"url"`       // primary URL (animated if available, else static)
	StaticURL string `json:"staticUrl"` // always-static fallback URL
	Provider  string `json:"provider"`
	Animated  bool   `json:"animated"`  // whether this emote has an animated version
}

// EmoteService fetches and caches emotes from Twitch, BTTV, and 7TV.
type EmoteService struct {
	channelID  string
	clientID   string
	httpClient *http.Client

	// tokenFunc returns a current access token for Twitch API calls.
	tokenFunc func() (string, error)

	mu            sync.RWMutex
	emotesMap     map[string]Emote // name -> emote (fast lookup)
	allEmotes     []Emote          // ordered list for getAllEmotes
	lastFetch     time.Time
	cacheDuration time.Duration
}

// NewEmoteService creates an emote service for the given channel.
// tokenFunc should return a valid Twitch access token (e.g. from TokenManager).
func NewEmoteService(channelID, clientID string, tokenFunc func() (string, error)) *EmoteService {
	return &EmoteService{
		channelID:     channelID,
		clientID:      clientID,
		tokenFunc:     tokenFunc,
		httpClient:    &http.Client{Timeout: 10 * time.Second},
		emotesMap:     make(map[string]Emote),
		cacheDuration: 1 * time.Hour,
	}
}

// LoadAllEmotes fetches emotes from all three providers (Twitch, BTTV, 7TV) in parallel.
// Results are cached for 1 hour.
func (s *EmoteService) LoadAllEmotes(ctx context.Context) error {
	s.mu.RLock()
	if time.Since(s.lastFetch) < s.cacheDuration {
		s.mu.RUnlock()
		slog.Info("using cached emotes")
		return nil
	}
	s.mu.RUnlock()

	slog.Info("fetching emotes from all providers...")

	type result struct {
		emotes []Emote
		err    error
		name   string
	}

	ch := make(chan result, 3)

	go func() {
		emotes, err := s.fetchTwitchEmotes(ctx)
		ch <- result{emotes, err, "twitch"}
	}()
	go func() {
		emotes, err := s.fetchBTTVEmotes(ctx)
		ch <- result{emotes, err, "bttv"}
	}()
	go func() {
		emotes, err := s.fetch7TVEmotes(ctx)
		ch <- result{emotes, err, "7tv"}
	}()

	// Collect results: globals first, then channel (so channel overrides global).
	var allEmotes []Emote
	for i := 0; i < 3; i++ {
		r := <-ch
		if r.err != nil {
			slog.Error("error fetching emotes", "provider", r.name, "error", r.err)
			continue
		}
		allEmotes = append(allEmotes, r.emotes...)
	}

	// Build lookup map (later entries override earlier, so channel > global).
	emotesMap := make(map[string]Emote, len(allEmotes))
	for _, e := range allEmotes {
		emotesMap[e.Name] = e
	}

	// Build deduplicated list from map.
	deduped := make([]Emote, 0, len(emotesMap))
	for _, e := range emotesMap {
		deduped = append(deduped, e)
	}

	s.mu.Lock()
	s.emotesMap = emotesMap
	s.allEmotes = deduped
	s.lastFetch = time.Now()
	s.mu.Unlock()

	slog.Info("emotes loaded", "total", len(emotesMap))
	return nil
}

// GetAllEmotes returns all cached emotes.
func (s *EmoteService) GetAllEmotes() []Emote {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.allEmotes
}

// GetEmoteByName looks up an emote by its name.
func (s *EmoteService) GetEmoteByName(name string) (Emote, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	e, ok := s.emotesMap[name]
	return e, ok
}

// ParseMessage splits a message into emote and text segments.
func (s *EmoteService) ParseMessage(message string) []MessageSegment {
	words := strings.Fields(message)
	segments := make([]MessageSegment, 0, len(words))

	s.mu.RLock()
	defer s.mu.RUnlock()

	for _, word := range words {
		if emote, ok := s.emotesMap[word]; ok {
			segments = append(segments, MessageSegment{Type: "emote", Content: emote})
		} else {
			segments = append(segments, MessageSegment{Type: "text", Content: word})
		}
	}
	return segments
}

// ParseMessageWithIRC splits a message into emote and text segments, using
// IRC emote tag positions for Twitch emotes and falling back to cache matching
// for BTTV/7TV emotes in the remaining text.
//
// ircEmotes comes from the Twitch IRC PRIVMSG emotes tag (e.g.
// "25:0-4,1902:6-13"). Each entry has an emote ID and one or more
// [start,end] character positions in the message. This covers all Twitch
// emotes the sender has access to (sub emotes from other channels, turbo,
// prime, etc.) — not just the broadcaster's own emotes.
func (s *EmoteService) ParseMessageWithIRC(message string, ircEmotes []IRCEmote, ircGIFs []IRCGIF) []MessageSegment {
	// If no IRC emotes and no GIFs, fall back to the cache-only parser.
	if len(ircEmotes) == 0 && len(ircGIFs) == 0 {
		return s.ParseMessage(message)
	}

	// Build a sorted list of ranges from IRC emote tags and GIF tags.
	// Both use character positions in the message text; we merge them
	// and process in order, so GIFs and emotes interleave correctly.
	type segmentRange struct {
		start, end int
		// Exactly one of emote/gif is set.
		emote Emote
		gif   *GIFContent
	}
	var ranges []segmentRange

	for _, ie := range ircEmotes {
		// Construct the Twitch emote URL. Use animated format if the emote is
		// in our cache and marked animated; otherwise use default which
		// auto-negotiates to GIF for animated emotes and PNG for static.
		url := fmt.Sprintf("https://static-cdn.jtvnw.net/emoticons/v2/%s/default/dark/2.0", ie.ID)
		staticURL := fmt.Sprintf("https://static-cdn.jtvnw.net/emoticons/v2/%s/static/dark/2.0", ie.ID)
		animated := false

		// Check if we have this emote in our cache with animated info.
		if cached, ok := s.GetEmoteByName(ie.Name); ok {
			if cached.Animated {
				url = cached.URL
				staticURL = cached.StaticURL
				animated = true
			}
		}

		emote := Emote{
			Name:      ie.Name,
			ID:        ie.ID,
			URL:       url,
			StaticURL: staticURL,
			Provider:  "twitch",
			Animated:  animated,
		}

		for _, pos := range ie.Positions {
			ranges = append(ranges, segmentRange{start: pos.Start, end: pos.End, emote: emote})
		}
	}

	// Add GIF ranges from the IRC "gifs" tag.
	for _, ig := range ircGIFs {
		gif := &GIFContent{
			Title: "", // set below using the actual message text
			URL:   ig.URL,
			ID:    ig.ID,
		}
		ranges = append(ranges, segmentRange{start: ig.Start, end: ig.End, gif: gif})
	}

	// Sort ranges by start position (simple insertion sort — N is tiny).
	for i := 0; i < len(ranges); i++ {
		for j := i + 1; j < len(ranges); j++ {
			if ranges[j].start < ranges[i].start {
				ranges[i], ranges[j] = ranges[j], ranges[i]
			}
		}
	}

	runes := []rune(message)

	// Build segments: walk through the message, emitting emote/GIF segments
	// for IRC-tagged ranges and doing cache-based word matching for text between.
	var segments []MessageSegment
	prevEnd := 0 // rune offset of the last consumed character (exclusive)

	for _, r := range ranges {
		// Text before this range.
		if r.start > prevEnd {
			textBefore := string(runes[prevEnd:r.start])
			segments = append(segments, s.parseTextWords(textBefore)...)
		}

		if r.gif != nil {
			// GIF segment: extract the title text from the message for alt text.
			if r.end < len(runes) {
				r.gif.Title = string(runes[r.start : r.end+1])
			}
			segments = append(segments, MessageSegment{Type: "gif", Content: *r.gif})
		} else {
			// Emote segment.
			segments = append(segments, MessageSegment{Type: "emote", Content: r.emote})
		}

		prevEnd = r.end + 1 // end is inclusive
	}

	// Remaining text after the last range.
	if prevEnd < len(runes) {
		textAfter := string(runes[prevEnd:])
		segments = append(segments, s.parseTextWords(textAfter)...)
	}

	return segments
}

// parseTextWords splits a text fragment into words and matches each against
// the emote cache (for BTTV/7TV emotes). Non-matching words become text segments.
func (s *EmoteService) parseTextWords(text string) []MessageSegment {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	var segments []MessageSegment
	for _, word := range words {
		if emote, ok := s.emotesMap[word]; ok {
			segments = append(segments, MessageSegment{Type: "emote", Content: emote})
		} else {
			segments = append(segments, MessageSegment{Type: "text", Content: word})
		}
	}
	return segments
}

// MessageSegment represents either a text word or an emote in a parsed message.
type MessageSegment struct {
	Type    string `json:"type"`
	Content any    `json:"content"`
}

// IRCEmote represents a Twitch IRC emote tag entry with its character positions.
// The bot converts from go-twitch-irc's Emote type to this to avoid an import cycle
// (services cannot import twitch because twitch imports services).
type IRCEmote struct {
	ID        string
	Name      string
	Positions []IRCEmotePosition
}

// IRCEmotePosition is a [start, end] character range (inclusive) in the original message.
type IRCEmotePosition struct {
	Start int
	End   int
}

// IRCGIF represents a single GIF from the Twitch IRC "gifs" tag, passed to
// ParseMessageWithIRC for inclusion in the segment stream.
type IRCGIF struct {
	Start int
	End   int
	ID    string
	URL   string
}

// GIFContent is the Content payload of a "gif" MessageSegment.
type GIFContent struct {
	Title string `json:"title"` // the bracketed GIF title text from the message
	URL   string `json:"url"`   // full GIPHY CDN URL (use as-is)
	ID    string `json:"id"`    // GIPHY media ID
}

// --- Twitch emotes ---

func (s *EmoteService) fetchTwitchEmotes(ctx context.Context) ([]Emote, error) {
	token, err := s.tokenFunc()
	if err != nil {
		return nil, fmt.Errorf("getting access token: %w", err)
	}

	var emotes []Emote

	// Global emotes
	globalBody, err := s.twitchGet(ctx, token, "https://api.twitch.tv/helix/chat/emotes/global")
	if err != nil {
		slog.Error("error fetching global Twitch emotes", "error", err)
	} else {
		var resp struct {
			Data []struct {
				ID     string   `json:"id"`
				Name   string   `json:"name"`
				Format []string `json:"format"`
			} `json:"data"`
		}
		if json.Unmarshal(globalBody, &resp) == nil {
			for _, e := range resp.Data {
				animated := containsString(e.Format, "animated")
				emotes = append(emotes, Emote{
					Name:      e.Name,
					ID:        e.ID,
					URL:       twitchEmoteURL(e.ID, animated),
					StaticURL: twitchEmoteURL(e.ID, false),
					Provider:  "twitch",
					Animated:  animated,
				})
			}
			slog.Info("loaded Twitch global emotes", "count", len(resp.Data))
		}
	}

	// Channel emotes
	channelBody, err := s.twitchGet(ctx, token,
		fmt.Sprintf("https://api.twitch.tv/helix/chat/emotes?broadcaster_id=%s", s.channelID))
	if err != nil {
		slog.Error("error fetching channel Twitch emotes", "error", err)
	} else {
		var resp struct {
			Data []struct {
				ID     string   `json:"id"`
				Name   string   `json:"name"`
				Format []string `json:"format"`
			} `json:"data"`
		}
		if json.Unmarshal(channelBody, &resp) == nil {
			for _, e := range resp.Data {
				animated := containsString(e.Format, "animated")
				emotes = append(emotes, Emote{
					Name:      e.Name,
					ID:        e.ID,
					URL:       twitchEmoteURL(e.ID, animated),
					StaticURL: twitchEmoteURL(e.ID, false),
					Provider:  "twitch",
					Animated:  animated,
				})
			}
			slog.Info("loaded Twitch channel emotes", "count", len(resp.Data))
		}
	}

	return emotes, nil
}

func (s *EmoteService) twitchGet(ctx context.Context, token, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Client-Id", s.clientID)

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("twitch emotes API returned %d: %s", resp.StatusCode, body)
	}
	return body, nil
}

// --- BTTV emotes ---

func (s *EmoteService) fetchBTTVEmotes(ctx context.Context) ([]Emote, error) {
	var emotes []Emote

	// Global BTTV emotes
	globalBody, err := s.httpGet(ctx, "https://api.betterttv.net/3/cached/emotes/global")
	if err != nil {
		slog.Error("error fetching global BTTV emotes", "error", err)
	} else {
		var data []struct {
			ID       string `json:"id"`
			Code     string `json:"code"`
			Animated bool   `json:"animated"`
		}
		if json.Unmarshal(globalBody, &data) == nil {
			for _, e := range data {
				emotes = append(emotes, Emote{
					Name:      e.Code,
					ID:        e.ID,
					URL:       bttvEmoteURL(e.ID, e.Animated),
					StaticURL: bttvEmoteURL(e.ID, false),
					Provider:  "bttv",
					Animated:  e.Animated,
				})
			}
			slog.Info("loaded BTTV global emotes", "count", len(data))
		}
	}

	// Channel BTTV emotes
	channelBody, err := s.httpGet(ctx,
		fmt.Sprintf("https://api.betterttv.net/3/cached/users/twitch/%s", s.channelID))
	if err != nil {
		slog.Error("error fetching channel BTTV emotes", "error", err)
	} else {
		var resp struct {
			ChannelEmotes []struct {
				ID       string `json:"id"`
				Code     string `json:"code"`
				Animated bool   `json:"animated"`
			} `json:"channelEmotes"`
			SharedEmotes []struct {
				ID       string `json:"id"`
				Code     string `json:"code"`
				Animated bool   `json:"animated"`
			} `json:"sharedEmotes"`
		}
		if json.Unmarshal(channelBody, &resp) == nil {
			channelCount := 0
			for _, e := range resp.ChannelEmotes {
				emotes = append(emotes, Emote{
					Name:      e.Code,
					ID:        e.ID,
					URL:       bttvEmoteURL(e.ID, e.Animated),
					StaticURL: bttvEmoteURL(e.ID, false),
					Provider:  "bttv",
					Animated:  e.Animated,
				})
				channelCount++
			}
			for _, e := range resp.SharedEmotes {
				emotes = append(emotes, Emote{
					Name:      e.Code,
					ID:        e.ID,
					URL:       bttvEmoteURL(e.ID, e.Animated),
					StaticURL: bttvEmoteURL(e.ID, false),
					Provider:  "bttv",
					Animated:  e.Animated,
				})
				channelCount++
			}
			slog.Info("loaded BTTV channel emotes", "count", channelCount)
		}
	}

	return emotes, nil
}

// --- 7TV emotes ---

func (s *EmoteService) fetch7TVEmotes(ctx context.Context) ([]Emote, error) {
	var emotes []Emote

	// Global 7TV emotes
	globalBody, err := s.httpGet(ctx, "https://7tv.io/v3/emote-sets/global")
	if err != nil {
		slog.Error("error fetching global 7TV emotes", "error", err)
	} else {
		var resp struct {
			Emotes []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
				Data struct {
					Animated bool `json:"animated"`
				} `json:"data"`
			} `json:"emotes"`
		}
		if json.Unmarshal(globalBody, &resp) == nil {
			for _, e := range resp.Emotes {
				url, staticURL := sevenTVEmoteURL(e.ID, e.Data.Animated)
				emotes = append(emotes, Emote{
					Name:      e.Name,
					ID:        e.ID,
					URL:       url,
					StaticURL: staticURL,
					Provider:  "7tv",
					Animated:  e.Data.Animated,
				})
			}
			slog.Info("loaded 7TV global emotes", "count", len(resp.Emotes))
		}
	}

	// Channel 7TV emotes
	channelBody, err := s.httpGet(ctx,
		fmt.Sprintf("https://7tv.io/v3/users/twitch/%s", s.channelID))
	if err != nil {
		slog.Error("error fetching channel 7TV emotes", "error", err)
	} else {
		var resp struct {
			EmoteSet struct {
				Emotes []struct {
					ID   string `json:"id"`
					Name string `json:"name"`
					Data struct {
						Animated bool `json:"animated"`
					} `json:"data"`
				} `json:"emotes"`
			} `json:"emote_set"`
		}
		if json.Unmarshal(channelBody, &resp) == nil {
			for _, e := range resp.EmoteSet.Emotes {
				url, staticURL := sevenTVEmoteURL(e.ID, e.Data.Animated)
				emotes = append(emotes, Emote{
					Name:      e.Name,
					ID:        e.ID,
					URL:       url,
					StaticURL: staticURL,
					Provider:  "7tv",
					Animated:  e.Data.Animated,
				})
			}
			slog.Info("loaded 7TV channel emotes", "count", len(resp.EmoteSet.Emotes))
		}
	}

	return emotes, nil
}

// --- Emote URL helpers ---

// twitchEmoteURL constructs a Twitch CDN emote URL with explicit format.
// Use animated=true for the animated GIF variant, false for static PNG.
func twitchEmoteURL(id string, animated bool) string {
	format := "static"
	if animated {
		format = "animated"
	}
	return fmt.Sprintf("https://static-cdn.jtvnw.net/emoticons/v2/%s/%s/dark/2.0", id, format)
}

// bttvEmoteURL constructs a BTTV CDN emote URL.
// Animated emotes use .gif extension; static use the extensionless URL (auto-negotiates to PNG).
func bttvEmoteURL(id string, animated bool) string {
	if animated {
		return fmt.Sprintf("https://cdn.betterttv.net/emote/%s/2x.gif", id)
	}
	return fmt.Sprintf("https://cdn.betterttv.net/emote/%s/2x", id)
}

// sevenTVEmoteURL returns the primary and static URLs for a 7TV emote.
// Animated emotes use 2x.webp (animated WEBP); static fallback uses 2x_static.webp.
// For non-animated emotes, both URLs are the same (2x.webp is already static).
func sevenTVEmoteURL(id string, animated bool) (url, staticURL string) {
	url = fmt.Sprintf("https://cdn.7tv.app/emote/%s/2x.webp", id)
	if animated {
		staticURL = fmt.Sprintf("https://cdn.7tv.app/emote/%s/2x_static.webp", id)
	} else {
		staticURL = url
	}
	return url, staticURL
}

// containsString reports whether the slice contains the target string.
func containsString(slice []string, target string) bool {
	for _, s := range slice {
		if s == target {
			return true
		}
	}
	return false
}

// --- HTTP helper ---

func (s *EmoteService) httpGet(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s returned %d: %s", url, resp.StatusCode, body)
	}
	return body, nil
}
