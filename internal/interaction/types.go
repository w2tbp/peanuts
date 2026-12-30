// Package interaction implements QQ prompt flows that wait for the user:
// ask_question (single-select inline buttons or numbered text replies) and
// one-shot owner approval cards.
package interaction

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"peanuts/internal/channel"
)

const (
	DefaultQuestionTimeout = 5 * time.Minute
	DefaultApprovalTTL     = 5 * time.Minute
)

var (
	ErrQuestionUnavailable = errors.New("interaction: question unavailable")
	ErrAskTimeout          = errors.New("interaction: question timed out")
	ErrAskCancelled        = errors.New("interaction: question cancelled")
	ErrSuperseded          = errors.New("interaction: prompt superseded")
)

// QuestionOption is one selectable answer for a question.
type QuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// Question is one prompt shown to the user. Empty options means a free-text
// question; single-select questions with options render inline buttons.
type Question struct {
	ID          string           `json:"id,omitempty"`
	Header      string           `json:"header,omitempty"`
	Question    string           `json:"question"`
	Options     []QuestionOption `json:"options,omitempty"`
	MultiSelect bool             `json:"multi_select,omitempty"`
}

// Answer is the user's reply to one question.
type Answer struct {
	ID       string   `json:"id"`
	Selected []string `json:"selected,omitempty"`
	Custom   string   `json:"custom,omitempty"`
}

// QuestionRequest asks one or more questions in a QQ conversation.
type QuestionRequest struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	SenderID  string
	Questions []Question
}

// ApprovalRequest asks the owner to confirm a high-risk operation.
type ApprovalRequest struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	SenderID  string
	Tool      string
	Command   string
	Reason    string
}

// ApprovalOutcome is the closed set of approval results.
type ApprovalOutcome string

const (
	ApprovalAllowed     ApprovalOutcome = "allowed-once"
	ApprovalRejected    ApprovalOutcome = "rejected"
	ApprovalTimeout     ApprovalOutcome = "timeout"
	ApprovalCancelled   ApprovalOutcome = "cancelled"
	ApprovalUnavailable ApprovalOutcome = "unavailable"
)

// Sender delivers prompt messages into a channel. App implements it on top of
// channel.Dispatcher so anchors and msg_seq stay centralized.
type Sender interface {
	Deliver(ctx context.Context, channelID string, out channel.Outbound) error
	SupportsButtons(channelID string) bool
}

// Options configures a Manager. Zero timeouts fall back to the defaults.
type Options struct {
	Sender          Sender
	QuestionTimeout time.Duration
	ApprovalTTL     time.Duration
	Logger          *slog.Logger
}

func clipRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max]) + "…"
}
