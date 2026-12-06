package twitch

import (
	"errors"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	twitch "github.com/gempir/go-twitch-irc/v4"
)

// ChatUser holds user information extracted from a Twitch chat message.
type ChatUser struct {
	ID            string
	Name          string // login name (lowercase)
	DisplayName   string
	Color         string
	IsMod         bool
	IsVIP         bool
	IsSubscriber  bool
	IsBroadcaster bool
	Badges        map[string]int
}

// ChatGIF represents a single GIF from the Twitch GIF Keyboard (powered by GIPHY).
type ChatGIF struct {
	Start int    // zero-based start position in message text (inclusive)
	End   int    // zero-based end position in message text (inclusive)
	ID    string // GIPHY media ID
	URL   string // full GIPHY CDN URL (use as-is, do not modify)
}

// ChatMessage is our internal representation of a Twitch chat message.
type ChatMessage struct {
	User    ChatUser
	Channel string
	Text    string // original text (preserved case)
	Emotes  []*twitch.Emote
	GIFs    []ChatGIF // parsed from the IRC "gifs" tag (Twitch GIF Keyboard)
	ID      string
	Time    time.Time
}

// MessageHandler is the callback type for incoming chat messages.
type MessageHandler func(msg *ChatMessage)

// TokenFunc returns a fresh OAuth access token for the bot user.
type TokenFunc func() (string, error)

// ChatClient wraps go-twitch-irc with message deduplication, bot-message filtering,
// and automatic reconnection with token refresh.
type ChatClient struct {
	username  string
	channel   string
	botUserID string
	tokenFunc TokenFunc
	handler   MessageHandler

	mu             sync.Mutex
	client         *twitch.Client
	recentMessages map[string]time.Time // keyed by Twitch message ID

	// messagesReceived counts all PRIVMSGs that passed dedupe and were
	// forwarded to the handler. Logged periodically for observability.
	messagesReceived atomic.Int64
}

// NewChatClient creates a new IRC chat client.
// tokenFunc is called on each (re)connect to get a fresh OAuth token.
func NewChatClient(username string, tokenFunc TokenFunc, channel, botUserID string) *ChatClient {
	cc := &ChatClient{
		username:       username,
		channel:        channel,
		botUserID:      botUserID,
		tokenFunc:      tokenFunc,
		recentMessages: make(map[string]time.Time),
	}
	return cc
}

// OnMessage sets the handler for incoming chat messages.
func (cc *ChatClient) OnMessage(handler MessageHandler) {
	cc.handler = handler
}

// MessagesReceived returns the total number of messages forwarded to the
// handler since startup. Useful for periodic health logging.
func (cc *ChatClient) MessagesReceived() int64 {
	return cc.messagesReceived.Load()
}

// buildClient creates a new go-twitch-irc client with the given token.
func (cc *ChatClient) buildClient(token string) {
	client := twitch.NewClient(cc.username, "oauth:"+token)
	client.OnPrivateMessage(cc.onMessage)
	client.Join(cc.channel)

	cc.mu.Lock()
	cc.client = client
	cc.mu.Unlock()
}

// Connect connects to Twitch IRC with automatic reconnection and token refresh.
// Blocks indefinitely, reconnecting on errors with exponential backoff.
// On authentication failures the token is refreshed immediately with no
// backoff growth, since tokenFunc returns a fresh token on each call.
func (cc *ChatClient) Connect() error {
	backoff := 2 * time.Second
	maxBackoff := 2 * time.Minute

	// Start periodic message count logging.
	go cc.messageCountLogger()

	for {
		token, err := cc.tokenFunc()
		if err != nil {
			slog.Error("failed to get IRC token, retrying", "error", err, "backoff", backoff)
			time.Sleep(backoff)
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		cc.buildClient(token)
		slog.Info("connecting to Twitch IRC", "channel", cc.channel)

		err = cc.client.Connect()
		if err != nil {
			if errors.Is(err, twitch.ErrLoginAuthenticationFailed) {
				// Auth failed — token may be stale. tokenFunc will return
				// a fresh token on the next iteration, so retry immediately
				// without growing backoff.
				slog.Error("IRC auth failed, refreshing token and retrying", "error", err)
				backoff = 2 * time.Second
				continue
			}
			slog.Error("IRC connection error, reconnecting", "error", err, "backoff", backoff)
		} else {
			slog.Warn("IRC connection closed, reconnecting", "backoff", backoff)
		}

		time.Sleep(backoff)
		backoff = min(backoff*2, maxBackoff)
	}
}

// messageCountLogger logs the running total of received messages every 5
// minutes. This provides observability into chat activity without per-message
// logging, making silent gaps detectable from logs.
func (cc *ChatClient) messageCountLogger() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	var lastCount int64
	for range ticker.C {
		current := cc.messagesReceived.Load()
		delta := current - lastCount
		lastCount = current
		slog.Info("IRC message stats", "totalReceived", current, "sinceLastLog", delta)
	}
}

// Disconnect closes the IRC connection.
func (cc *ChatClient) Disconnect() error {
	slog.Info("disconnecting from Twitch IRC")
	cc.mu.Lock()
	client := cc.client
	cc.mu.Unlock()
	if client != nil {
		return client.Disconnect()
	}
	return nil
}

// Say sends a message to the channel.
func (cc *ChatClient) Say(message string) {
	cc.mu.Lock()
	client := cc.client
	cc.mu.Unlock()
	if client != nil {
		client.Say(cc.channel, message)
	}
}

// parseGIFsTag parses the Twitch IRC "gifs" tag.
// Format: <start>-<end>|<gifID>|<gifURL>[,<start>-<end>|<gifID>|<gifURL>]...
// Returns nil if the tag is empty or malformed. GIFs with invalid URLs are dropped.
func parseGIFsTag(rawGIFs string) []ChatGIF {
	if rawGIFs == "" {
		return nil
	}
	var gifs []ChatGIF
	for _, entry := range strings.Split(rawGIFs, ",") {
		// Format: start-end|gifID|gifURL
		// The URL is the last field and may contain |? No — Twitch uses | as
		// the field separator, so split into exactly 3 parts.
		parts := strings.SplitN(entry, "|", 3)
		if len(parts) != 3 {
			continue
		}
		posParts := strings.SplitN(parts[0], "-", 2)
		if len(posParts) != 2 {
			continue
		}
		start, err1 := strconv.Atoi(posParts[0])
		end, err2 := strconv.Atoi(posParts[1])
		if err1 != nil || err2 != nil {
			continue
		}
		gifURL := parts[2]
		if !isValidGiphyURL(gifURL) {
			slog.Warn("dropping GIF with invalid GIPHY URL", "url", gifURL)
			continue
		}
		gifs = append(gifs, ChatGIF{
			Start: start,
			End:   end,
			ID:    parts[1],
			URL:   gifURL,
		})
	}
	return gifs
}

// isValidGiphyURL validates that a URL is an HTTPS GIPHY CDN URL.
// The host must be giphy.com or a subdomain ending with .giphy.com.
// Userinfo (e.g. user:pass@host) is rejected.
func isValidGiphyURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if u.Scheme != "https" {
		return false
	}
	host := u.Host
	if !strings.HasSuffix(host, ".giphy.com") && host != "giphy.com" {
		return false
	}
	if u.User != nil {
		return false
	}
	return true
}

// onMessage handles incoming IRC messages with deduplication.
//
// The bot's own messages are NOT filtered here — they are forwarded to the
// handler so they appear in the /chat overlay. The handler (bot.Bot) is
// responsible for skipping command processing for the bot's own user ID.
func (cc *ChatClient) onMessage(msg twitch.PrivateMessage) {
	// Deduplicate by Twitch's unique message ID. Twitch assigns a unique
	// UUID to every PRIVMSG, so this only catches true duplicates (which
	// should not occur in normal operation).
	if msg.ID != "" {
		cc.mu.Lock()
		now := time.Now()
		if _, exists := cc.recentMessages[msg.ID]; exists {
			cc.mu.Unlock()
			slog.Debug("skipping duplicate message id", "user", msg.User.Name, "id", msg.ID)
			return
		}
		cc.recentMessages[msg.ID] = now

		// Clean up old entries (older than 5s).
		for k, t := range cc.recentMessages {
			if now.Sub(t) > 5*time.Second {
				delete(cc.recentMessages, k)
			}
		}
		cc.mu.Unlock()
	}

	if cc.handler == nil {
		return
	}

	// Convert to our ChatMessage type
	chatMsg := &ChatMessage{
		User: ChatUser{
			ID:            msg.User.ID,
			Name:          msg.User.Name,
			DisplayName:   msg.User.DisplayName,
			Color:         msg.User.Color,
			IsMod:         msg.User.Badges["moderator"] > 0,
			IsVIP:         msg.User.Badges["vip"] > 0,
			IsSubscriber:  msg.User.Badges["subscriber"] > 0,
			IsBroadcaster: msg.User.Badges["broadcaster"] > 0,
			Badges:        msg.User.Badges,
		},
		Channel: msg.Channel,
		Text:    msg.Message,
		Emotes:  msg.Emotes,
		GIFs:    parseGIFsTag(msg.Tags["gifs"]),
		ID:      msg.ID,
		Time:    msg.Time,
	}

	cc.messagesReceived.Add(1)
	cc.handler(chatMsg)
}
