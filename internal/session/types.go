package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"peanuts/internal/channel"
)

var ErrNotFound = errors.New("session not found")

// Key identifies a conversation partner on a channel.
type Key struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
}

func (k Key) String() string {
	return k.ChannelID + ":" + string(k.Scope) + ":" + k.PeerID
}

func ParseKey(s string) (Key, error) {
	parts := strings.SplitN(s, ":", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return Key{}, fmt.Errorf("invalid session key %q", s)
	}
	return Key{ChannelID: parts[0], Scope: channel.Scope(parts[1]), PeerID: parts[2]}, nil
}

type Session struct {
	ID        string
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	Title     string
	Model     string // per-session model override ("" = follow config)
	Preset    string
	Epoch     int
	CreatedAt time.Time
	UpdatedAt time.Time
}

func (s Session) Key() Key {
	return Key{ChannelID: s.ChannelID, Scope: s.Scope, PeerID: s.PeerID}
}

type Message struct {
	ID         int64
	ChannelID  string
	SessionID  string
	Epoch      int
	Role       string // user | assistant | tool | summary | system
	SenderID   string
	SenderName string
	Content    string
	MsgID      string
	ReplyTo    string
	MetaJSON   string
	Compacted  bool
	CreatedAt  time.Time
}

// Store is the persistence contract for sessions and transcript messages.
// The implementation lives in internal/storage.
type Store interface {
	GetOrCreateSession(ctx context.Context, channelID string, scope channel.Scope, peerID string) (Session, error)
	FindSession(ctx context.Context, channelID string, scope channel.Scope, peerID string) (Session, error)
	GetSession(ctx context.Context, id string) (Session, error)
	UpdateSessionModel(ctx context.Context, id, model string) error
	UpdateSessionPreset(ctx context.Context, id, preset string) error
	ResetEpoch(ctx context.Context, id string) (Session, error)
	ListSessions(ctx context.Context) ([]Session, error)
	DeleteSession(ctx context.Context, id string) error

	AppendMessage(ctx context.Context, m Message) (int64, error)
	RecentMessages(ctx context.Context, sessionID string, epoch, limit int) ([]Message, error)
	ListMessages(ctx context.Context, sessionID string, limit int) ([]Message, error)
	// EpochMessages returns all active (not compacted) messages of an epoch in
	// chronological order.
	EpochMessages(ctx context.Context, sessionID string, epoch int) ([]Message, error)
	// CompactToNewEpoch atomically marks compactedIDs as compacted in the given
	// epoch, moves the remaining active messages of that epoch to epoch+1,
	// advances the session epoch and appends summary as the opening
	// role=summary message of the new epoch. It returns the updated session.
	CompactToNewEpoch(ctx context.Context, channelID, sessionID string, epoch int, compactedIDs []int64, summary string) (Session, error)
}
