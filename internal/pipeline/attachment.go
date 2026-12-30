package pipeline

import (
	"context"
	"log/slog"
	"strings"

	"peanuts/internal/media"
)

// AttachmentFetcher downloads one attachment into the local media cache.
// *media.Manager implements it in the app.
type AttachmentFetcher interface {
	Fetch(ctx context.Context, req media.Request) (media.Ref, error)
}

// AttachmentOptions configures the attachment stage.
type AttachmentOptions struct {
	Fetcher AttachmentFetcher
	// Enabled is read per message so media.enabled changes apply without restart.
	Enabled func() bool
	Log     *slog.Logger
}

// Attachment downloads inbound attachments of triggered messages into the media
// cache. It runs after wake (untriggered group chatter and blacklisted traffic
// never reach it) and before quietwindow, so merged batches already carry local
// paths. Download failures degrade to labels: the chain always continues.
type Attachment struct {
	opts AttachmentOptions
}

func NewAttachment(opts AttachmentOptions) *Attachment {
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	return &Attachment{opts: opts}
}

func (*Attachment) Name() string { return "attachment" }

func (a *Attachment) Handle(ctx context.Context, m *Message, next Next) error {
	if a.opts.Fetcher == nil || m == nil || len(m.Ev.Attachments) == 0 {
		return next(ctx, m)
	}
	if a.opts.Enabled != nil && !a.opts.Enabled() {
		return next(ctx, m)
	}
	for i := range m.Ev.Attachments {
		att := &m.Ev.Attachments[i]
		kind := strings.ToLower(strings.TrimSpace(att.Kind))
		// Voice messages are transcribed by the platform; their URL is not a
		// regular downloadable attachment.
		if kind == "voice" || kind == "audio" {
			continue
		}
		if strings.TrimSpace(att.URL) == "" {
			continue
		}
		ref, err := a.opts.Fetcher.Fetch(ctx, media.Request{
			ChannelID: m.Ev.ChannelID,
			Kind:      kind,
			URL:       att.URL,
			Filename:  att.Filename,
			Size:      att.Size,
			MIME:      att.MIME,
		})
		if err != nil {
			a.opts.Log.Warn("attachment download failed",
				"channel", m.Ev.ChannelID, "kind", att.Kind, "filename", att.Filename, "err", err)
			continue
		}
		if strings.TrimSpace(ref.Path) == "" {
			continue
		}
		att.LocalPath = ref.Path
		if ref.MIME != "" {
			att.MIME = ref.MIME
		}
		if ref.Size > 0 {
			att.Size = ref.Size
		}
		if strings.TrimSpace(att.Filename) == "" && ref.Filename != "" {
			att.Filename = ref.Filename
		}
	}
	return next(ctx, m)
}

var _ Middleware = (*Attachment)(nil)
