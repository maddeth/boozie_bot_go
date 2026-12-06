package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
)

// Config mirrors the structure of the existing config.json used by the JS bot.
type Config struct {
	Channels          []string    `json:"channels"`
	Username          string      `json:"username"`
	ClientID          string      `json:"clientId"`
	ClientSecret      string      `json:"clientSecret"`
	RedirectURI       string      `json:"redirectUri"`
	Scopes            []string    `json:"scopes"`
	Port              string      `json:"-"` // parsed from portRaw
	WebSocketPort     string      `json:"-"` // parsed from wsPortRaw
	MyChannel         string      `json:"myChannel"`
	MyChannelUserID   string      `json:"myChannelUserId"`
	BoozieBotUserID   string      `json:"boozieBotUserID"`
	EggUpdateInterval int         `json:"eggUpdateInterval"` // milliseconds
	LogLevel          string      `json:"logLevel"`
	CommandPrefix     string      `json:"commandPrefix"`
	DefaultCooldown   int         `json:"defaultCooldown"` // milliseconds
	OBSIP             string      `json:"obsIP"`
	OBSPassword       string      `json:"obsPassword"`
	TTSDirectory      string      `json:"ttsDirectory"`
	Secret             string      `json:"secret"`             // EventSub webhook HMAC secret
	WebAddress         string      `json:"webAddress"`         // Public URL for webhook callbacks
	PointsName         string      `json:"pointsName"`         // Plural name (default: "points", e.g. "eggs", "coins")
	PointsNameSingular string      `json:"pointsNameSingular"` // Singular name (default: "point", e.g. "egg", "coin")
	PointsEmoji        string      `json:"pointsEmoji"`        // Emoji (default: "🪙", e.g. "🥚", "💰")
	OpenAI             *OpenAIConf `json:"openai,omitempty"`
	Spotify            *SpotifyConf `json:"spotify,omitempty"`
	EntranceSound      *EntranceSoundConf `json:"entranceSound,omitempty"`
}

type OpenAIConf struct {
	APIKey string `json:"apiKey"`
}

// SpotifyConf holds Spotify Web API integration settings.
type SpotifyConf struct {
	Enabled                    bool   `json:"enabled"`
	ClientID                   string `json:"clientId"`
	ClientSecret               string `json:"clientSecret"`
	RedirectURI                string `json:"redirectUri"`
	SongRequestCost            *int   `json:"songRequestCost,omitempty"`
	SongRequestCooldownSeconds *int   `json:"songRequestCooldownSeconds,omitempty"`
	MaxTrackDurationSeconds    *int   `json:"maxTrackDurationSeconds,omitempty"`
	DuplicateCooldownSeconds   *int   `json:"duplicateCooldownSeconds,omitempty"`
}

// EntranceSoundConf holds entrance sound feature settings.
type EntranceSoundConf struct {
	Cost           int `json:"cost"`           // eggs to unlock (default: 2000)
	MaxDurationSec int `json:"maxDurationSec"` // max clip length (default: 7)
	GracePeriodMin int `json:"gracePeriodMin"` // no triggers during intro (default: 10)
}

// rawConfig is the intermediate struct for JSON unmarshalling.
// Handles port/webSocketPort being either string or number in config.json.
type rawConfig struct {
	Config
	PortRaw   json.RawMessage `json:"port"`
	WSPortRaw json.RawMessage `json:"webSocketPort"`
}

// parsePort extracts a string from a JSON value that may be a string or number.
func parsePort(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	// Try string first
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	// Try number
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return strconv.Itoa(n)
	}
	return ""
}

// Load reads and parses a config JSON file.
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config file: %w", err)
	}

	var raw rawConfig
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parsing config file: %w", err)
	}

	cfg := raw.Config
	cfg.Port = parsePort(raw.PortRaw)
	cfg.WebSocketPort = parsePort(raw.WSPortRaw)

	// Defaults
	if cfg.Port == "" {
		cfg.Port = "3000"
	}
	if cfg.WebSocketPort == "" {
		cfg.WebSocketPort = "3001"
	}
	if cfg.CommandPrefix == "" {
		cfg.CommandPrefix = "!"
	}
	if cfg.TTSDirectory == "" {
		cfg.TTSDirectory = "/home/html/tts"
	}
	if cfg.PointsName == "" {
		cfg.PointsName = "points"
	}
	if cfg.PointsNameSingular == "" {
		cfg.PointsNameSingular = "point"
	}
	if cfg.PointsEmoji == "" {
		cfg.PointsEmoji = "🪙"
	}
	if cfg.Spotify != nil && cfg.Spotify.Enabled {
		if cfg.Spotify.SongRequestCost == nil {
			v := 100
			cfg.Spotify.SongRequestCost = &v
		}
		if cfg.Spotify.SongRequestCooldownSeconds == nil {
			v := 60
			cfg.Spotify.SongRequestCooldownSeconds = &v
		}
		// MaxTrackDurationSeconds: nil means default 600s, explicit 0 means no limit
		if cfg.Spotify.MaxTrackDurationSeconds == nil {
			v := 600
			cfg.Spotify.MaxTrackDurationSeconds = &v
		}
		if cfg.Spotify.DuplicateCooldownSeconds == nil {
			v := 3600
			cfg.Spotify.DuplicateCooldownSeconds = &v
		}
	}

	// Entrance sound defaults
	if cfg.EntranceSound != nil {
		if cfg.EntranceSound.Cost == 0 {
			cfg.EntranceSound.Cost = 2000
		}
		if cfg.EntranceSound.MaxDurationSec == 0 {
			cfg.EntranceSound.MaxDurationSec = 7
		}
		if cfg.EntranceSound.GracePeriodMin == 0 {
			cfg.EntranceSound.GracePeriodMin = 10
		}
	}

	return &cfg, nil
}
