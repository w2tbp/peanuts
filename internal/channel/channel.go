package channel

import (
	"context"
	"time"
)

type Scope string

const (
	ScopeC2C   Scope = "c2c"
	ScopeGroup Scope = "group"
)

type EventKind string

const (
	KindMessage     EventKind = "message"
	KindInteraction EventKind = "interaction" // button / approval callback
	KindNotice      EventKind = "notice"      // join / leave / member change
)

// Event is the normalized inbound event produced by adapters.
type Event struct {
	ID          string // platform event id (dedup)
	Kind        EventKind
	ChannelID   string
	Scope       Scope
	PeerID      string // c2c: user openid; group: group_openid
	SenderID    string
	SenderName  string
	Text        string
	Attachments []Attachment
	ReplyRef    *ReplyRef
	ReceivedAt  time.Time
	Raw         []byte
	// AtBot is true when the platform explicitly addressed the bot (e.g. QQ
	// group @ message). QuoteBot is true when the message quotes a bot reply.
	AtBot    bool
	QuoteBot bool
	// RawType is the platform event type (e.g. GROUP_AT_MESSAGE_CREATE),
	// kept for adapters that need platform-specific wake semantics.
	RawType  string
	Mentions []Mention
}

// Mention is one @ entity attached to an inbound message.
type Mention struct {
	ID       string
	Nickname string
	Username string
	IsYou    bool
	Bot      bool
}

type Attachment struct {
	Kind      string // image | file | audio | video | voice
	URL       string
	Filename  string
	Size      int64
	MIME      string
	ASRText   string
	LocalPath string // cached local path set by the attachment pipeline stage
}

// ReplyRef is the passive-reply anchor. Seq (msg_seq) is assigned exclusively
// by Dispatcher before the Outbound reaches an adapter; callers must leave it
// zero.
type ReplyRef struct {
	MsgID   string
	EventID string
	Seq     int
}

func (r *ReplyRef) Clone() *ReplyRef {
	if r == nil {
		return nil
	}
	cp := *r
	return &cp
}

func (r *ReplyRef) Valid() bool {
	return r != nil && (r.MsgID != "" || r.EventID != "")
}

type OutboundKind string

const (
	OutKindText     OutboundKind = "text"
	OutKindMarkdown OutboundKind = "markdown"
	OutKindMedia    OutboundKind = "media"
	OutKindCard     OutboundKind = "card"
)

// Outbound is a normalized outbound message; adapters degrade it to platform
// capabilities.
type Outbound struct {
	Scope     Scope
	PeerID    string
	Kind      OutboundKind
	Text      string
	Media     *OutMedia
	Card      *Card
	ReplyTo   *ReplyRef // nil => active push (msg_seq assigned by Dispatcher)
	StreamKey string
}

type OutMedia struct {
	Kind     string // image | file | voice | video
	Path     string // local path, uploaded by adapter
	URL      string
	Filename string
	MIMEType string
}

type Card struct {
	Title, Desc, URL, CoverURL string
}

type Capabilities struct {
	Markdown   bool
	Streaming  bool
	Media      []string
	Card       bool
	Buttons    bool
	MaxTextLen int
}

type Receipt struct {
	PlatformMsgID string
	SentAt        time.Time
	Passive       bool
	Seq           int
}

type Health struct {
	State       string // connecting | connected | degraded | disconnected
	Since       time.Time
	LastError   string
	LastEventAt time.Time
}

type Adapter interface {
	ID() string
	// Start blocks until ctx is cancelled or an unrecoverable error occurs.
	Start(ctx context.Context) error
	Events() <-chan Event
	// Send must be concurrency-safe. msg_seq is taken from msg.ReplyTo.Seq when
	// doing a passive reply.
	Send(ctx context.Context, msg Outbound) (Receipt, error)
	Capabilities() Capabilities
	Health() Health
}
