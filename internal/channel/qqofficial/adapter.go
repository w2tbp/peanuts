package qqofficial

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"peanuts/internal/channel"
)

// Options configures a QQ official bot adapter (one bot app = one channel).
type Options struct {
	ChannelID  string
	AppID      string
	AppSecret  string
	BaseURL    string // API base, default https://api.sgroup.qq.com
	TokenURL   string // token endpoint, default https://bots.qq.com/app/getAppAccessToken
	Intents    int    // default DefaultIntents
	HTTPClient *http.Client
	Logger     *slog.Logger
}

// Adapter implements channel.Adapter on top of the QQ official bot API.
type Adapter struct {
	id     string
	log    *slog.Logger
	client *Client
	gw     *Gateway
	events chan channel.Event

	healthMu sync.Mutex
	health   channel.Health
}

func NewAdapter(opts Options) *Adapter {
	if opts.ChannelID == "" {
		opts.ChannelID = "qq"
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.HTTPClient == nil {
		opts.HTTPClient = &http.Client{Timeout: 15 * time.Second}
	}
	tokens := NewTokenSource(opts.AppID, opts.AppSecret, opts.TokenURL, opts.HTTPClient)
	client := NewClient(opts.AppID, opts.BaseURL, tokens, opts.HTTPClient)

	a := &Adapter{
		id:     opts.ChannelID,
		log:    opts.Logger,
		client: client,
		events: make(chan channel.Event, 256),
		health: channel.Health{State: "disconnected", Since: time.Now()},
	}
	a.gw = NewGateway(GatewayConfig{
		Token:      tokens.Token,
		GatewayURL: client.GatewayURL,
		Intents:    opts.Intents,
		Shard:      [2]int{0, 1},
		OnDispatch: a.handleDispatch,
		OnState:    a.setState,
		Log:        opts.Logger,
	})
	return a
}

func (a *Adapter) ID() string { return a.id }

func (a *Adapter) Events() <-chan channel.Event { return a.events }

func (a *Adapter) Capabilities() channel.Capabilities {
	return channel.Capabilities{
		Markdown:   true,
		Streaming:  false,
		Media:      []string{"image", "file", "voice", "video"},
		Card:       true,
		Buttons:    true,
		MaxTextLen: 4500,
	}
}

func (a *Adapter) Health() channel.Health {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	return a.health
}

// Start runs the gateway loop and blocks until ctx is cancelled or the
// gateway fails fatally.
func (a *Adapter) Start(ctx context.Context) error {
	err := a.gw.Run(ctx)
	if ctx.Err() != nil {
		a.setState("disconnected", nil)
		return nil
	}
	return err
}

// Probe verifies the bot credentials and API reachability without opening a
// gateway connection: it fetches an app access token, then requests the
// gateway URL so the token is checked against the OpenAPI endpoint.
func (a *Adapter) Probe(ctx context.Context) error {
	if _, err := a.client.tokens.Token(ctx); err != nil {
		return err
	}
	_, err := a.client.GatewayURL(ctx)
	return err
}

func (a *Adapter) setState(state string, err error) {
	a.healthMu.Lock()
	defer a.healthMu.Unlock()
	if a.health.State != state {
		a.health.State = state
		a.health.Since = time.Now()
	}
	if err != nil {
		a.health.LastError = err.Error()
	} else if state == GatewayStateConnected {
		a.health.LastError = ""
	}
}

// handleDispatch is invoked by the gateway for each dispatch frame.
func (a *Adapter) handleDispatch(ctx context.Context, t string, s int64, d json.RawMessage) {
	a.log.Debug("qq dispatch", "t", t, "s", s, "d", truncate(string(d), 4000))

	// Interaction callbacks must be acknowledged or the client keeps spinning.
	if t == "INTERACTION_CREATE" {
		var inter interactionEvent
		if err := json.Unmarshal(d, &inter); err == nil && inter.ID != "" {
			if err := a.client.PutInteraction(ctx, inter.ID, 0); err != nil {
				a.log.Warn("qq interaction ack failed", "id", inter.ID, "err", err)
			}
		}
	}

	frame := dispatchFrame{Op: opDispatch, S: &s, T: t, D: d}
	ev, ok := normalizeDispatch(a.id, frame, time.Now())
	if !ok {
		return
	}
	a.healthMu.Lock()
	a.health.LastEventAt = ev.ReceivedAt
	a.healthMu.Unlock()

	select {
	case a.events <- ev:
	case <-ctx.Done():
	}
}

// Send delivers one outbound message. Chunking, anchor fallback and msg_seq
// assignment all happen in channel.Dispatcher before Send is called.
func (a *Adapter) Send(ctx context.Context, msg channel.Outbound) (channel.Receipt, error) {
	if msg.PeerID == "" {
		return channel.Receipt{}, fmt.Errorf("qqofficial: empty peer id")
	}
	var p SendPayload
	switch msg.Kind {
	case "", channel.OutKindText:
		p.MsgType = 0
		p.Content = msg.Text
	case channel.OutKindMarkdown:
		p.MsgType = 2
		p.Content = ""
		p.Markdown = &Markdown{Content: msg.Text}
		if msg.Keyboard != nil {
			p.Keyboard = msg.Keyboard
		}
	case channel.OutKindMedia:
		if msg.Media == nil {
			return channel.Receipt{}, fmt.Errorf("qqofficial: media outbound without media payload")
		}
		fileInfo, err := a.uploadMedia(ctx, msg)
		if err != nil {
			return channel.Receipt{}, err
		}
		p.MsgType = 7
		p.Content = msg.Text
		p.Media = &Media{FileInfo: fileInfo}
	case channel.OutKindCard:
		if msg.Card == nil {
			return channel.Receipt{}, fmt.Errorf("qqofficial: card outbound without card payload")
		}
		if err := msg.Card.Validate(); err != nil {
			return channel.Receipt{}, fmt.Errorf("qqofficial: invalid card: %w", err)
		}
		p.MsgType = 8
		p.Content = ""
		p.Card = &TuwenCard{
			Type: "tuwen",
			Content: TuwenContent{
				Title:       strings.TrimSpace(msg.Card.Title),
				Description: strings.TrimSpace(msg.Card.Desc),
				URL:         strings.TrimSpace(msg.Card.URL),
				PicURL:      strings.TrimSpace(msg.Card.CoverURL),
			},
		}
	default:
		return channel.Receipt{}, fmt.Errorf("%w: kind %q", channel.ErrUnsupported, msg.Kind)
	}

	if q := strings.TrimSpace(msg.QuoteID); q != "" {
		p.MessageReference = &MessageReference{MessageID: q}
	}

	if msg.ReplyTo.Valid() {
		switch {
		case msg.ReplyTo.EventID != "":
			p.EventID = msg.ReplyTo.EventID
		case msg.ReplyTo.MsgID != "":
			p.MsgID = msg.ReplyTo.MsgID
			seq := msg.ReplyTo.Seq
			if seq <= 0 {
				seq = 1
			}
			p.MsgSeq = seq
		}
	}

	id, err := a.client.SendMessage(ctx, msg.Scope, msg.PeerID, p)
	if err != nil {
		return channel.Receipt{}, err
	}
	return channel.Receipt{PlatformMsgID: id, SentAt: time.Now()}, nil
}

func (a *Adapter) uploadMedia(ctx context.Context, msg channel.Outbound) (string, error) {
	m := msg.Media
	fileType := FileTypeFile
	switch strings.ToLower(m.Kind) {
	case "image":
		fileType = FileTypeImage
	case "video":
		fileType = FileTypeVideo
	case "voice", "audio":
		fileType = FileTypeVoice
	}
	req := UploadRequest{FileType: fileType}
	switch {
	case m.URL != "":
		req.URL = m.URL
	case m.Path != "":
		data, err := readDirectUpload(m.Path)
		if err != nil {
			return "", err
		}
		req.FileData = base64.StdEncoding.EncodeToString(data)
		name := m.Filename
		if name == "" {
			name = filepath.Base(m.Path)
		}
		req.FileName = name
	default:
		return "", fmt.Errorf("qqofficial: media has neither url nor path")
	}
	resp, err := a.client.UploadMedia(ctx, msg.Scope, msg.PeerID, req)
	if err != nil {
		return "", err
	}
	return resp.FileInfo, nil
}

func readDirectUpload(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("qqofficial: stat media: %w", err)
	}
	if info.Size() > DirectUploadLimit {
		return nil, fmt.Errorf("%w: media file exceeds direct upload limit (%d bytes)", channel.ErrUnsupported, DirectUploadLimit)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("qqofficial: read media: %w", err)
	}
	return data, nil
}

var _ channel.Adapter = (*Adapter)(nil)
