// Package server implements the admin HTTP API (REST + SSE) and serves the
// embedded web console.
package server

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"peanuts/internal/kernel"
)

// ChannelStatus is a snapshot of one channel adapter's health.
type ChannelStatus struct {
	ID          string     `json:"id"`
	Bound       bool       `json:"bound"`
	State       string     `json:"state"`
	Since       *time.Time `json:"since,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	LastEventAt *time.Time `json:"last_event_at,omitempty"`
}

// BindState is the QR bind state of one QQ channel.
type BindState struct {
	ChannelID string     `json:"channel_id,omitempty"`
	Phase     string     `json:"phase"` // idle | waiting | saving | bound | failed | unavailable
	Bound     bool       `json:"bound"`
	URL       string     `json:"url,omitempty"`
	IssuedAt  *time.Time `json:"issued_at,omitempty"`
	AppID     string     `json:"app_id,omitempty"`
	Reason    string     `json:"reason,omitempty"`
	LockedBy  string     `json:"locked_by,omitempty"`
}

// Binder drives QQ QR binding: start/refresh an ephemeral bind task, report
// its state, and unbind stored credentials.
type Binder interface {
	// channelID "" selects the first qqofficial channel (legacy routes).
	BindState(channelID string) BindState
	StartBind(ctx context.Context, channelID string) (BindState, error)
	RefreshBind(ctx context.Context, channelID string) (BindState, error)
	Unbind(ctx context.Context, channelID string) (BindState, error)
}

// DebugUsage is the token usage of a debug turn.
type DebugUsage struct {
	InputTokens  int `json:"input_tokens"`
	OutputTokens int `json:"output_tokens"`
	CachedTokens int `json:"cached_tokens"`
}

// DebugResult is the outcome of POST /debug/chat.
type DebugResult struct {
	Reply      string     `json:"reply"`
	Model      string     `json:"model"`
	Provider   string     `json:"provider"`
	Usage      DebugUsage `json:"usage"`
	Iterations int        `json:"iterations"`
}

// DebugChatter runs one debug turn without going through QQ.
type DebugChatter interface {
	DebugChat(ctx context.Context, message string) (DebugResult, error)
}

type Options struct {
	Addr       string
	Token      string
	Version    string
	Ring       *kernel.LogRing
	Bus        kernel.Bus
	Channels   func() []ChannelStatus
	Warnings   []string
	WarningsFn func() []string
	Binder     Binder
	Debug      DebugChatter
	// Admin interfaces for the P1 console pages; nil disables the group.
	ConfigAdmin    ConfigAdmin
	ProviderAdmin  ProviderAdmin
	ChannelAdmin   ChannelAdmin
	SessionAdmin   SessionAdmin
	PersonaAdmin   PersonaAdmin
	MemoryAdmin    MemoryAdmin
	ToolAdmin      ToolAdmin
	StickerAdmin   StickerAdmin
	MediaAdmin     MediaAdmin
	UsageAdmin     UsageAdmin
	JobAdmin       JobAdmin
	ExtensionAdmin ExtensionAdmin
	BackupAdmin    BackupAdmin
	KBAdmin        KBAdmin
	Static         fs.FS // web/dist; nil disables the console
	Logger         *slog.Logger
	StartedAt      time.Time
	Now            func() time.Time
	TicketTTL      time.Duration
	Heartbeat      time.Duration
}

type Server struct {
	opts    Options
	log     *slog.Logger
	now     func() time.Time
	httpSrv *http.Server
	tickets *ticketStore
}

func New(opts Options) *Server {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.StartedAt.IsZero() {
		opts.StartedAt = opts.Now()
	}
	if opts.TicketTTL <= 0 {
		opts.TicketTTL = 30 * time.Second
	}
	if opts.Heartbeat <= 0 {
		opts.Heartbeat = 15 * time.Second
	}
	s := &Server{
		opts:    opts,
		log:     opts.Logger,
		now:     opts.Now,
		tickets: newTicketStore(opts.TicketTTL, opts.Now),
	}
	s.httpSrv = &http.Server{
		Addr:              opts.Addr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	return s
}

// Handler returns the HTTP handler (useful for tests).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/status", s.withAuth(s.handleStatus))
	mux.HandleFunc("GET /api/v1/logs", s.withAuth(s.handleLogs))
	mux.HandleFunc("POST /api/v1/events/ticket", s.withAuth(s.handleTicket))
	mux.HandleFunc("GET /api/v1/events", s.handleEvents)
	mux.HandleFunc("POST /api/v1/debug/chat", s.withAuth(s.handleDebugChat))
	mux.HandleFunc("GET /api/v1/bind/qq", s.withAuth(s.handleBindState))
	mux.HandleFunc("POST /api/v1/bind/qq/start", s.withAuth(s.handleBindStart))
	mux.HandleFunc("POST /api/v1/bind/qq/refresh", s.withAuth(s.handleBindRefresh))
	mux.HandleFunc("POST /api/v1/bind/qq/unbind", s.withAuth(s.handleBindUnbind))
	mux.HandleFunc("GET /api/v1/bind/qq/{id}", s.withAuth(s.handleBindState))
	mux.HandleFunc("POST /api/v1/bind/qq/{id}/start", s.withAuth(s.handleBindStart))
	mux.HandleFunc("POST /api/v1/bind/qq/{id}/refresh", s.withAuth(s.handleBindRefresh))
	mux.HandleFunc("POST /api/v1/bind/qq/{id}/unbind", s.withAuth(s.handleBindUnbind))
	mux.HandleFunc("GET /api/v1/config", s.withAuth(s.handleConfig))
	mux.HandleFunc("PATCH /api/v1/settings", s.withAuth(s.handleSettingsPatch))
	mux.HandleFunc("GET /api/v1/providers", s.withAuth(s.handleProvidersList))
	mux.HandleFunc("POST /api/v1/providers", s.withAuth(s.handleProviderCreate))
	mux.HandleFunc("PATCH /api/v1/providers/{name}", s.withAuth(s.handleProviderPatch))
	mux.HandleFunc("DELETE /api/v1/providers/{name}", s.withAuth(s.handleProviderDelete))
	mux.HandleFunc("POST /api/v1/providers/{name}/test", s.withAuth(s.handleProviderProbe))
	mux.HandleFunc("GET /api/v1/rules", s.withAuth(s.handleRules))
	mux.HandleFunc("GET /api/v1/channels", s.withAuth(s.handleChannelsList))
	mux.HandleFunc("POST /api/v1/channels", s.withAuth(s.handleChannelCreate))
	mux.HandleFunc("DELETE /api/v1/channels/{id}", s.withAuth(s.handleChannelDelete))
	mux.HandleFunc("PATCH /api/v1/channels/{id}", s.withAuth(s.handleChannelPatch))
	mux.HandleFunc("POST /api/v1/channels/{id}/restart", s.withAuth(s.handleChannelRestart))
	mux.HandleFunc("GET /api/v1/sessions", s.withAuth(s.handleSessionsList))
	mux.HandleFunc("GET /api/v1/sessions/{id}/messages", s.withAuth(s.handleSessionMessages))
	mux.HandleFunc("POST /api/v1/sessions/{id}/reset", s.withAuth(s.handleSessionReset))
	mux.HandleFunc("POST /api/v1/sessions/{id}/stop", s.withAuth(s.handleSessionStop))
	mux.HandleFunc("DELETE /api/v1/sessions/{id}", s.withAuth(s.handleSessionDelete))
	mux.HandleFunc("GET /api/v1/persona", s.withAuth(s.handlePersonaView))
	mux.HandleFunc("GET /api/v1/persona/file", s.withAuth(s.handlePersonaRead))
	mux.HandleFunc("PUT /api/v1/persona", s.withAuth(s.handlePersonaWrite))
	mux.HandleFunc("DELETE /api/v1/persona/file", s.withAuth(s.handlePersonaDelete))
	mux.HandleFunc("GET /api/v1/memory/search", s.withAuth(s.handleMemorySearch))
	mux.HandleFunc("GET /api/v1/memory/stats", s.withAuth(s.handleMemoryStats))
	mux.HandleFunc("POST /api/v1/memory/consolidate", s.withAuth(s.handleMemoryConsolidate))
	mux.HandleFunc("DELETE /api/v1/memory/peer/{id}", s.withAuth(s.handleMemoryPeerDelete))
	mux.HandleFunc("GET /api/v1/tools", s.withAuth(s.handleToolsList))
	mux.HandleFunc("PUT /api/v1/tools/{name}", s.withAuth(s.handleExtensionToolUpdate))
	mux.HandleFunc("GET /api/v1/extensions", s.withAuth(s.handleExtensionsList))
	mux.HandleFunc("POST /api/v1/extensions", s.withAuth(s.handleExtensionInstall))
	mux.HandleFunc("PUT /api/v1/extensions/{name}", s.withAuth(s.handleExtensionUpdate))
	mux.HandleFunc("DELETE /api/v1/extensions/{name}", s.withAuth(s.handleExtensionUninstall))
	mux.HandleFunc("POST /api/v1/extensions/{name}/enable", s.withAuth(s.handleExtensionEnable))
	mux.HandleFunc("POST /api/v1/extensions/{name}/disable", s.withAuth(s.handleExtensionDisable))
	mux.HandleFunc("POST /api/v1/extensions/{name}/reload", s.withAuth(s.handleExtensionReload))
	mux.HandleFunc("GET /api/v1/stickers", s.withAuth(s.handleStickersList))
	mux.HandleFunc("POST /api/v1/stickers/upload", s.withAuth(s.handleStickerUpload))
	mux.HandleFunc("GET /api/v1/stickers/file", s.withAuth(s.handleStickerFile))
	mux.HandleFunc("PUT /api/v1/stickers/tags", s.withAuth(s.handleStickerTags))
	mux.HandleFunc("DELETE /api/v1/stickers", s.withAuth(s.handleStickerDelete))
	mux.HandleFunc("GET /api/v1/media", s.withAuth(s.handleMediaView))
	mux.HandleFunc("POST /api/v1/media/cleanup", s.withAuth(s.handleMediaCleanup))
	mux.HandleFunc("DELETE /api/v1/media/{id}", s.withAuth(s.handleMediaDelete))
	mux.HandleFunc("GET /api/v1/usage", s.withAuth(s.handleUsage))
	mux.HandleFunc("GET /api/v1/jobs", s.withAuth(s.handleJobsList))
	mux.HandleFunc("POST /api/v1/jobs", s.withAuth(s.handleJobsCreate))
	mux.HandleFunc("PATCH /api/v1/jobs/{id}", s.withAuth(s.handleJobUpdate))
	mux.HandleFunc("DELETE /api/v1/jobs/{id}", s.withAuth(s.handleJobDelete))
	mux.HandleFunc("POST /api/v1/jobs/{id}/run", s.withAuth(s.handleJobRun))
	mux.HandleFunc("GET /api/v1/backups", s.withAuth(s.handleBackupsList))
	mux.HandleFunc("POST /api/v1/backups", s.withAuth(s.handleBackupCreate))
	mux.HandleFunc("POST /api/v1/backups/restore", s.withAuth(s.handleBackupRestoreUpload))
	mux.HandleFunc("GET /api/v1/backups/{name}/download", s.withAuth(s.handleBackupDownload))
	mux.HandleFunc("DELETE /api/v1/backups/{name}", s.withAuth(s.handleBackupDelete))
	mux.HandleFunc("POST /api/v1/backups/{name}/restore", s.withAuth(s.handleBackupRestore))
	mux.HandleFunc("GET /api/v1/kb/docs", s.withAuth(s.handleKBDocsList))
	mux.HandleFunc("POST /api/v1/kb/import", s.withAuth(s.handleKBImport))
	mux.HandleFunc("POST /api/v1/kb/docs/{id}/reindex", s.withAuth(s.handleKBReindex))
	mux.HandleFunc("DELETE /api/v1/kb/docs/{id}", s.withAuth(s.handleKBDelete))
	mux.HandleFunc("POST /api/v1/kb/search", s.withAuth(s.handleKBSearch))
	mux.Handle("/", s.staticHandler())
	return mux
}

// Run listens on the configured address and serves until ctx is cancelled.
func (s *Server) Run(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.opts.Addr)
	if err != nil {
		return fmt.Errorf("server: listen %s: %w", s.opts.Addr, err)
	}
	s.log.Info("admin server listening", "addr", ln.Addr().String())
	// Derive request contexts from ctx so long-lived SSE streams end promptly
	// on shutdown instead of holding Shutdown open until the client leaves.
	s.httpSrv.BaseContext = func(net.Listener) context.Context { return ctx }
	errCh := make(chan error, 1)
	go func() { errCh <- s.httpSrv.Serve(ln) }()
	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.httpSrv.Shutdown(shutCtx)
		err := <-errCh
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

type errorBody struct {
	Error    string `json:"error"`
	LockedBy string `json:"locked_by,omitempty"`
	Key      string `json:"key,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) withAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		const prefix = "Bearer "
		authz := r.Header.Get("Authorization")
		ok := false
		if strings.HasPrefix(authz, prefix) && s.opts.Token != "" {
			got := strings.TrimPrefix(authz, prefix)
			ok = subtle.ConstantTimeCompare([]byte(got), []byte(s.opts.Token)) == 1
		}
		if !ok {
			writeJSON(w, http.StatusUnauthorized, errorBody{Error: "unauthorized"})
			return
		}
		h(w, r)
	}
}

type memoryStats struct {
	AllocBytes     uint64 `json:"alloc_bytes"`
	HeapAllocBytes uint64 `json:"heap_alloc_bytes"`
	SysBytes       uint64 `json:"sys_bytes"`
	NumGC          uint32 `json:"num_gc"`
	Goroutines     int    `json:"goroutines"`
}

type statusResponse struct {
	Version   string          `json:"version"`
	StartedAt time.Time       `json:"started_at"`
	Now       time.Time       `json:"now"`
	UptimeMS  int64           `json:"uptime_ms"`
	Memory    memoryStats     `json:"memory"`
	Channels  []ChannelStatus `json:"channels"`
	Warnings  []string        `json:"config_warnings,omitempty"`
}

func (s *Server) statusSnapshot() statusResponse {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	now := s.now()
	channels := make([]ChannelStatus, 0)
	if s.opts.Channels != nil {
		channels = append(channels, s.opts.Channels()...)
	}
	warnings := s.opts.Warnings
	if s.opts.WarningsFn != nil {
		warnings = s.opts.WarningsFn()
	}
	return statusResponse{
		Version:   s.opts.Version,
		StartedAt: s.opts.StartedAt,
		Now:       now,
		UptimeMS:  now.Sub(s.opts.StartedAt).Milliseconds(),
		Memory: memoryStats{
			AllocBytes:     ms.Alloc,
			HeapAllocBytes: ms.HeapAlloc,
			SysBytes:       ms.Sys,
			NumGC:          ms.NumGC,
			Goroutines:     runtime.NumGoroutine(),
		},
		Channels: channels,
		Warnings: warnings,
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.statusSnapshot())
}

func (s *Server) handleLogs(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	level := strings.ToLower(strings.TrimSpace(q.Get("level")))
	switch level {
	case "", "debug", "info", "warn", "warning", "error":
	default:
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid level"})
		return
	}
	limit := 200
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid limit"})
			return
		}
		limit = n
	}
	if limit > 1000 {
		limit = 1000
	}
	entries := make([]kernel.LogEntry, 0)
	if s.opts.Ring != nil {
		entries = append(entries, s.opts.Ring.Snapshot(level, limit)...)
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleTicket(w http.ResponseWriter, r *http.Request) {
	ticket, err := s.tickets.issue()
	if err != nil {
		s.log.Error("issue sse ticket failed", "err", err)
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: "failed to issue ticket"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ticket":     ticket,
		"expires_in": int(s.opts.TicketTTL.Seconds()),
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	ticket := r.URL.Query().Get("ticket")
	if ticket == "" || !s.tickets.consume(ticket) {
		writeJSON(w, http.StatusUnauthorized, errorBody{Error: "invalid or expired ticket"})
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeJSON(w, http.StatusInternalServerError, errorBody{Error: "streaming unsupported"})
		return
	}
	// Subscribe before signaling ready so events emitted after the client
	// sees "ready" are never missed.
	var logCh <-chan kernel.LogEntry
	if s.opts.Ring != nil {
		sub, unsubscribe := s.opts.Ring.Subscribe(64)
		defer unsubscribe()
		logCh = sub
	}
	var busCh <-chan kernel.Event
	if s.opts.Bus != nil {
		ch := make(chan kernel.Event, 64)
		topics := []string{
			kernel.TopicMessageInbound,
			kernel.TopicMessageOutbound,
			kernel.TopicUsage,
			kernel.TopicSession,
		}
		var unsubs []func()
		for _, topic := range topics {
			topic := topic
			unsubs = append(unsubs, s.opts.Bus.Subscribe(topic, func(_ context.Context, ev kernel.Event) {
				ev.Topic = topic
				select {
				case ch <- ev:
				default:
				}
			}))
		}
		defer func() {
			for _, unsubscribe := range unsubs {
				unsubscribe()
			}
		}()
		busCh = ch
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream; charset=utf-8")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "event: ready\ndata: {\"ok\":true}\n\n")
	if data, err := json.Marshal(s.statusSnapshot()); err == nil {
		if _, err := fmt.Fprintf(w, "event: status\ndata: %s\n\n", data); err != nil {
			return
		}
	}
	flusher.Flush()

	ticker := time.NewTicker(s.opts.Heartbeat)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case entry, ok := <-logCh:
			if !ok {
				return
			}
			data, err := json.Marshal(entry)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: log\ndata: %s\n\n", data); err != nil {
				return
			}
			flusher.Flush()
		case ev := <-busCh:
			payload := any(ev)
			if ev.Payload != nil {
				payload = ev.Payload
			}
			data, err := json.Marshal(payload)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", sseEventName(ev.Topic), data); err != nil {
				return
			}
			flusher.Flush()
		case <-ticker.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func sseEventName(topic string) string {
	switch topic {
	case kernel.TopicMessageInbound, kernel.TopicMessageOutbound:
		return "message"
	case kernel.TopicUsage:
		return "usage"
	case kernel.TopicSession:
		return "session"
	default:
		return topic
	}
}

func (s *Server) handleDebugChat(w http.ResponseWriter, r *http.Request) {
	if s.opts.Debug == nil {
		writeJSON(w, http.StatusNotImplemented, errorBody{Error: "debug chat unavailable"})
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req struct {
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid json body"})
		return
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "message is required"})
		return
	}
	res, err := s.opts.Debug.DebugChat(r.Context(), msg)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, errorBody{Error: err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleBindState(w http.ResponseWriter, r *http.Request) {
	if s.opts.Binder == nil {
		writeJSON(w, http.StatusNotImplemented, errorBody{Error: "binding unavailable"})
		return
	}
	writeJSON(w, http.StatusOK, s.opts.Binder.BindState(strings.TrimSpace(r.PathValue("id"))))
}

func (s *Server) handleBindStart(w http.ResponseWriter, r *http.Request) {
	s.bindAction(w, r, "start")
}

func (s *Server) handleBindRefresh(w http.ResponseWriter, r *http.Request) {
	s.bindAction(w, r, "refresh")
}

func (s *Server) handleBindUnbind(w http.ResponseWriter, r *http.Request) {
	s.bindAction(w, r, "unbind")
}

func (s *Server) bindAction(w http.ResponseWriter, r *http.Request, action string) {
	if s.opts.Binder == nil {
		writeJSON(w, http.StatusNotImplemented, errorBody{Error: "binding unavailable"})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	var (
		st  BindState
		err error
	)
	switch action {
	case "start":
		st, err = s.opts.Binder.StartBind(r.Context(), id)
	case "refresh":
		st, err = s.opts.Binder.RefreshBind(r.Context(), id)
	case "unbind":
		st, err = s.opts.Binder.Unbind(r.Context(), id)
	}
	if err != nil {
		cur := s.opts.Binder.BindState(id)
		status := http.StatusBadGateway
		body := errorBody{Error: err.Error(), LockedBy: cur.LockedBy}
		switch {
		case cur.LockedBy != "":
			status = http.StatusConflict
		case cur.Phase == "unavailable":
			status = http.StatusConflict
		case action == "unbind":
			status = http.StatusInternalServerError
		}
		writeJSON(w, status, body)
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) staticHandler() http.Handler {
	if s.opts.Static == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/api/") {
				writeJSON(w, http.StatusNotFound, errorBody{Error: "not found"})
				return
			}
			http.NotFound(w, r)
		})
	}
	fileServer := http.FileServer(http.FS(s.opts.Static))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			writeJSON(w, http.StatusNotFound, errorBody{Error: "not found"})
			return
		}
		fileServer.ServeHTTP(w, r)
	})
}

type ticketStore struct {
	mu      sync.Mutex
	ttl     time.Duration
	now     func() time.Time
	tickets map[string]time.Time
}

func newTicketStore(ttl time.Duration, now func() time.Time) *ticketStore {
	if now == nil {
		now = time.Now
	}
	return &ticketStore{ttl: ttl, now: now, tickets: make(map[string]time.Time)}
}

func (t *ticketStore) issue() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	ticket := hex.EncodeToString(buf)
	now := t.now()
	t.mu.Lock()
	for k, exp := range t.tickets {
		if !now.Before(exp) {
			delete(t.tickets, k)
		}
	}
	t.tickets[ticket] = now.Add(t.ttl)
	t.mu.Unlock()
	return ticket, nil
}

// consume validates a ticket once; any presented ticket is removed so it can
// never be replayed.
func (t *ticketStore) consume(ticket string) bool {
	now := t.now()
	t.mu.Lock()
	defer t.mu.Unlock()
	exp, ok := t.tickets[ticket]
	if !ok {
		return false
	}
	delete(t.tickets, ticket)
	return now.Before(exp)
}
