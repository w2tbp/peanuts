package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaskedSecret replaces secrets in admin config responses. Clients must omit
// fields carrying this value when submitting updates.
const MaskedSecret = "****"

// AdminError carries an HTTP status and optional structured fields from admin
// implementations back to the HTTP layer.
type AdminError struct {
	Status   int
	Message  string
	LockedBy string
	Key      string
}

func (e *AdminError) Error() string { return e.Message }

// NewBadRequest builds a 400 AdminError.
func NewBadRequest(msg string) error {
	return &AdminError{Status: http.StatusBadRequest, Message: msg}
}

// NewLockedError builds a 400 AdminError for settings locked by file/env.
func NewLockedError(key, by, msg string) error {
	return &AdminError{Status: http.StatusBadRequest, Message: msg, LockedBy: by, Key: key}
}

// NewNotFound builds a 404 AdminError.
func NewNotFound(msg string) error {
	return &AdminError{Status: http.StatusNotFound, Message: msg}
}

// NewConflict builds a 409 AdminError.
func NewConflict(msg string) error {
	return &AdminError{Status: http.StatusConflict, Message: msg}
}

// NewBadGateway builds a 502 AdminError for upstream provider failures.
func NewBadGateway(msg string) error {
	return &AdminError{Status: http.StatusBadGateway, Message: msg}
}

// ConfigView is the effective config with per-key sources and editability.
type ConfigView struct {
	Config   map[string]any    `json:"config"`
	Sources  map[string]string `json:"sources"`
	Dynamic  []string          `json:"dynamic"`
	Locked   map[string]string `json:"locked"`
	Warnings []string          `json:"warnings"`
}

// SettingsUpdate is the PATCH /settings request body. Set values equal to
// "****" are ignored (unchanged secrets).
type SettingsUpdate struct {
	Set   map[string]json.RawMessage `json:"set,omitempty"`
	Unset []string                   `json:"unset,omitempty"`
}

// ConfigAdmin serves config, rules and dynamic settings.
type ConfigAdmin interface {
	Config() ConfigView
	Rules() RulesView
	UpdateSettings(ctx context.Context, req SettingsUpdate) (ConfigView, error)
}

// RulesChannelView is the per-channel access/owner slice shown on the group
// rules page.
type RulesChannelView struct {
	Index   int            `json:"index"`
	ID      string         `json:"id"`
	Enabled bool           `json:"enabled"`
	Owners  []string       `json:"owners"`
	Access  map[string]any `json:"access"`
	// Sources/Locked use channel-relative keys such as "owners" or
	// "access.group_mode".
	// Rules holds the explicit per-bot rules overrides (snake_case, only keys
	// that were set). Empty means the bot inherits the global rules.
	Rules   map[string]any    `json:"rules"`
	Sources map[string]string `json:"sources"`
	Locked  map[string]string `json:"locked"`
}

// RulesView is the rules page payload derived from the effective config.
type RulesView struct {
	Rules    map[string]any     `json:"rules"`
	Channels []RulesChannelView `json:"channels"`
	Sources  map[string]string  `json:"sources"`
	Dynamic  []string           `json:"dynamic"`
	Locked   map[string]string  `json:"locked"`
}

// ChannelView describes one configured channel with runtime status and
// channel-relative sources/locked metadata.
type ChannelView struct {
	Index       int               `json:"index"`
	ID          string            `json:"id"`
	Kind        string            `json:"kind"`
	Enabled     bool              `json:"enabled"`
	Bound       bool              `json:"bound"`
	State       string            `json:"state"`
	Runtime     bool              `json:"runtime"`
	Since       *time.Time        `json:"since,omitempty"`
	LastError   string            `json:"last_error,omitempty"`
	LastEventAt *time.Time        `json:"last_event_at,omitempty"`
	Config      map[string]any    `json:"config"`
	Sources     map[string]string `json:"sources"`
	Locked      map[string]string `json:"locked"`
	// Deletable marks channels created in the admin console (bots.<id> in
	// SQLite settings). Channels from config.yaml are read-only entries.
	Deletable bool `json:"deletable"`
}

// ChannelsView is returned by GET /channels.
type ChannelsView struct {
	Channels []ChannelView `json:"channels"`
}

// AccessPatch is the access sub-object of PATCH /channels/{id}.
type AccessPatch struct {
	C2CMode    *string   `json:"c2c_mode,omitempty"`
	C2CAllow   *[]string `json:"c2c_allow,omitempty"`
	C2CDeny    *[]string `json:"c2c_deny,omitempty"`
	GroupMode  *string   `json:"group_mode,omitempty"`
	GroupAllow *[]string `json:"group_allow,omitempty"`
	GroupDeny  *[]string `json:"group_deny,omitempty"`
}

// ChannelPatch is the PATCH /channels/{id} request body. Absent fields stay
// unchanged; app_secret equal to MaskedSecret is ignored.
type ChannelPatch struct {
	Enabled        *bool        `json:"enabled,omitempty"`
	AppID          *string      `json:"app_id,omitempty"`
	AppSecret      *string      `json:"app_secret,omitempty"`
	Streaming      *bool        `json:"streaming,omitempty"`
	TextChunkLimit *int         `json:"text_chunk_limit,omitempty"`
	Owners         *[]string    `json:"owners,omitempty"`
	Access         *AccessPatch `json:"access,omitempty"`
}

// ChannelCreate is the POST /channels request body.
type ChannelCreate struct {
	ID string `json:"id"`
}

// ChannelAdmin manages channel configuration and runtimes.
type ChannelAdmin interface {
	Channels() ChannelsView
	CreateChannel(ctx context.Context, req ChannelCreate) (ChannelView, error)
	DeleteChannel(ctx context.Context, id string) error
	PatchChannel(ctx context.Context, id string, patch ChannelPatch) (ChannelView, error)
	RestartChannel(ctx context.Context, id string) error
}

// SessionView is one session with live queue state.
type SessionView struct {
	ID        string    `json:"id"`
	ChannelID string    `json:"channel_id"`
	Scope     string    `json:"scope"`
	PeerID    string    `json:"peer_id"`
	Title     string    `json:"title,omitempty"`
	Model     string    `json:"model,omitempty"`
	Preset    string    `json:"preset,omitempty"`
	Epoch     int       `json:"epoch"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Pending   int       `json:"pending"`
	Running   int       `json:"running"`
	Busy      bool      `json:"busy"`
}

// MessageView is one transcript row.
type MessageView struct {
	ID         int64     `json:"id"`
	Epoch      int       `json:"epoch"`
	Role       string    `json:"role"`
	SenderID   string    `json:"sender_id,omitempty"`
	SenderName string    `json:"sender_name,omitempty"`
	Content    string    `json:"content"`
	Compacted  bool      `json:"compacted"`
	CreatedAt  time.Time `json:"created_at"`
}

// SessionAdmin lists sessions, reads transcripts and controls live runs.
type SessionAdmin interface {
	ListSessions(ctx context.Context) ([]SessionView, error)
	SessionMessages(ctx context.Context, id string, limit int) (SessionView, []MessageView, error)
	ResetSession(ctx context.Context, id string) (SessionView, error)
	StopSession(ctx context.Context, id string) (bool, error)
	DeleteSession(ctx context.Context, id string) error
}

// PersonaFileInfo is a listed persona file.
type PersonaFileInfo struct {
	Path      string     `json:"path"`
	Kind      string     `json:"kind"` // direct | group | sticker_levels | lessons | worldbook
	Exists    bool       `json:"exists"`
	Size      int64      `json:"size"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// PersonaPreview is the assembled system prompt per scope.
type PersonaPreview struct {
	Direct string `json:"direct"`
	Group  string `json:"group"`
}

// PersonaView is returned by GET /persona.
type PersonaView struct {
	Enabled      bool              `json:"enabled"`
	StickerLevel string            `json:"sticker_level"`
	Files        []PersonaFileInfo `json:"files"`
	Preview      PersonaPreview    `json:"preview"`
}

// PersonaFile is a single persona file read/write result.
type PersonaFile struct {
	Path      string     `json:"path"`
	Content   string     `json:"content"`
	Exists    bool       `json:"exists"`
	Size      int64      `json:"size"`
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
}

// PersonaFileWrite is the PUT /persona request body.
type PersonaFileWrite struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// PersonaAdmin edits file-backed persona prompts and previews them.
// PersonaAdmin serves persona files. channelID "" means the global persona;
// otherwise the files of <data>/bots/<channelID>/persona are used.
type PersonaAdmin interface {
	PersonaView(ctx context.Context, channelID string) (PersonaView, error)
	ReadPersonaFile(ctx context.Context, channelID, path string) (PersonaFile, error)
	WritePersonaFile(ctx context.Context, channelID, path, content string) (PersonaFile, error)
	DeletePersonaFile(ctx context.Context, channelID, path string) error
}

func personaChannelID(r *http.Request) string {
	return strings.TrimSpace(r.URL.Query().Get("channel_id"))
}

// MemoryChunkView is one memory chunk shown in admin search results.
type MemoryChunkView struct {
	ID         int64     `json:"id"`
	ChannelID  string    `json:"channel_id"`
	Scope      string    `json:"scope"`
	PeerID     string    `json:"peer_id"`
	SessionID  string    `json:"session_id"`
	SeqStart   int64     `json:"seq_start"`
	SeqEnd     int64     `json:"seq_end"`
	Kind       string    `json:"kind"`
	Text       string    `json:"text"`
	Status     string    `json:"status"`
	EmbedModel string    `json:"embed_model,omitempty"`
	Dims       int       `json:"dims,omitempty"`
	HasVector  bool      `json:"has_vector"`
	CreatedAt  time.Time `json:"created_at"`
}

// MemorySearchQuery is the normalized GET /memory/search query.
type MemorySearchQuery struct {
	Q       string
	Peer    string
	Channel string
	Scope   string
	Limit   int
}

// MemoryPeerStat aggregates chunk counts per peer.
type MemoryPeerStat struct {
	ChannelID string     `json:"channel_id"`
	Scope     string     `json:"scope"`
	PeerID    string     `json:"peer_id"`
	Chunks    int64      `json:"chunks"`
	Active    int64      `json:"active"`
	Embedded  int64      `json:"embedded"`
	LastAt    *time.Time `json:"last_at,omitempty"`
}

// MemoryEmbedderView describes the configured embedder.
type MemoryEmbedderView struct {
	Type  string `json:"type"`
	Model string `json:"model,omitempty"`
	Dims  int    `json:"dims,omitempty"`
}

// MemoryStatsView is returned by GET /memory/stats.
type MemoryStatsView struct {
	Enabled        bool               `json:"enabled"`
	Total          int64              `json:"total"`
	Active         int64              `json:"active"`
	Archived       int64              `json:"archived"`
	Unattributed   int64              `json:"unattributed"`
	Embedded       int64              `json:"embedded"`
	PendingVectors int64              `json:"pending_vectors"`
	Facts          int64              `json:"facts"`
	FactsActive    int64              `json:"facts_active"`
	Diaries        int64              `json:"diaries"`
	DiariesActive  int64              `json:"diaries_active"`
	Edges          int64              `json:"edges"`
	EdgesActive    int64              `json:"edges_active"`
	LatestAt       *time.Time         `json:"latest_at,omitempty"`
	Embedder       MemoryEmbedderView `json:"embedder"`
	Retrieval      map[string]int     `json:"retrieval"`
	Peers          []MemoryPeerStat   `json:"peers"`
}

// MemoryConsolidateView is returned by POST /memory/consolidate.
type MemoryConsolidateView struct {
	Day     string `json:"day"`
	Peers   int    `json:"peers"`
	Diaries int    `json:"diaries"`
	Edges   int    `json:"edges"`
}

// MemoryAdmin searches, inspects and prunes memory chunks.
type MemoryAdmin interface {
	MemorySearch(ctx context.Context, q MemorySearchQuery) ([]MemoryChunkView, error)
	MemoryStats(ctx context.Context) (MemoryStatsView, error)
	DeleteMemoryPeer(ctx context.Context, peerID, mode, channelID, scope string) (int64, error)
	ConsolidateMemory(ctx context.Context, day string) (MemoryConsolidateView, error)
}

// ToolView describes one registered tool.
type ToolView struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	MinTier     string   `json:"min_tier"`
	Scopes      []string `json:"scopes"`
	Source      string   `json:"source,omitempty"`
	Extension   string   `json:"extension,omitempty"`
}

// ToolAdmin lists registered tools.
type ToolAdmin interface {
	Tools() []ToolView
}

// StickerItemView is one sticker shown on the admin media page.
type StickerItemView struct {
	Index        int        `json:"index"`
	Category     string     `json:"category"`
	Name         string     `json:"name"`
	File         string     `json:"file"`
	Tags         []string   `json:"tags"`
	ExplicitTags []string   `json:"explicit_tags"`
	Size         int64      `json:"size"`
	UpdatedAt    *time.Time `json:"updated_at,omitempty"`
}

// StickerCategoryView is a category name with its sticker count.
type StickerCategoryView struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

// StickerView is returned by GET /stickers.
type StickerView struct {
	Level       string                `json:"level"`
	LevelSource string                `json:"level_source"`
	LevelLocked string                `json:"level_locked,omitempty"`
	Levels      []string              `json:"levels"`
	Total       int                   `json:"total"`
	Categories  []StickerCategoryView `json:"categories"`
	Stickers    []StickerItemView     `json:"stickers"`
}

// StickerUpload is the parsed multipart body of POST /stickers/upload.
type StickerUpload struct {
	Category string
	Filename string
	Tags     []string
	Data     []byte
}

// StickerTagsUpdate is the PUT /stickers/tags request body.
type StickerTagsUpdate struct {
	Category string   `json:"category"`
	File     string   `json:"file"`
	Tags     []string `json:"tags"`
}

// StickerAdmin lists, uploads and edits the sticker library.
type StickerAdmin interface {
	Stickers(ctx context.Context) (StickerView, error)
	UploadSticker(ctx context.Context, in StickerUpload) (StickerItemView, error)
	UpdateStickerTags(ctx context.Context, category, file string, tags []string) (StickerItemView, error)
	DeleteSticker(ctx context.Context, category, file string) error
	ReadSticker(ctx context.Context, category, file string) ([]byte, string, error)
}

// MediaUsageView summarizes the media ledger.
type MediaUsageView struct {
	TotalFiles   int64 `json:"total_files"`
	TotalBytes   int64 `json:"total_bytes"`
	ExpiredFiles int64 `json:"expired_files"`
	ExpiredBytes int64 `json:"expired_bytes"`
}

// MediaChannelUsageView aggregates media usage for one channel.
type MediaChannelUsageView struct {
	ChannelID string `json:"channel_id"`
	Files     int64  `json:"files"`
	Bytes     int64  `json:"bytes"`
}

// MediaEntryView is one cached media file. File is the base name only; server
// paths are never exposed.
type MediaEntryView struct {
	ID        int64      `json:"id"`
	ChannelID string     `json:"channel_id"`
	File      string     `json:"file"`
	Size      int64      `json:"size"`
	MIME      string     `json:"mime"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Expired   bool       `json:"expired"`
}

// MediaView is returned by GET /media.
type MediaView struct {
	Enabled    bool                    `json:"enabled"`
	MaxMB      int                     `json:"max_mb"`
	TTLHours   int                     `json:"ttl_hours"`
	DailyLimit int                     `json:"daily_limit"`
	Usage      MediaUsageView          `json:"usage"`
	Channels   []MediaChannelUsageView `json:"channels"`
	Entries    []MediaEntryView        `json:"entries"`
}

// MediaCleanupView is returned by POST /media/cleanup.
type MediaCleanupView struct {
	Removed    int   `json:"removed"`
	FreedBytes int64 `json:"freed_bytes"`
}

// MediaAdmin inspects cached media and removes files.
type MediaAdmin interface {
	MediaView(ctx context.Context) (MediaView, error)
	RemoveMedia(ctx context.Context, id int64) (bool, error)
	CleanupMedia(ctx context.Context) (MediaCleanupView, error)
}

// UsageTotalsView aggregates token usage over the trend window.
type UsageTotalsView struct {
	Turns        int   `json:"turns"`
	Errors       int   `json:"errors"`
	InputTokens  int   `json:"input_tokens"`
	OutputTokens int   `json:"output_tokens"`
	CachedTokens int   `json:"cached_tokens"`
	DurationMS   int64 `json:"duration_ms"`
}

// UsageDayView is one calendar day in the usage trend series.
type UsageDayView struct {
	Day          string `json:"day"`
	Turns        int    `json:"turns"`
	Errors       int    `json:"errors"`
	InputTokens  int    `json:"input_tokens"`
	OutputTokens int    `json:"output_tokens"`
	CachedTokens int    `json:"cached_tokens"`
	DurationMS   int64  `json:"duration_ms"`
}

// UsageView is returned by GET /usage for a 7/30/90-day window.
type UsageView struct {
	Days   int             `json:"days"`
	From   string          `json:"from"`
	To     string          `json:"to"`
	Totals UsageTotalsView `json:"totals"`
	Series []UsageDayView  `json:"series"`
}

// UsageAdmin serves aggregated usage trends.
type UsageAdmin interface {
	UsageTrend(ctx context.Context, days int) (UsageView, error)
}

func (s *Server) adminUnavailable(w http.ResponseWriter) {
	writeJSON(w, http.StatusNotImplemented, errorBody{Error: "admin api unavailable"})
}

func (s *Server) writeAdminError(w http.ResponseWriter, err error) {
	var ae *AdminError
	if errors.As(err, &ae) {
		status := ae.Status
		if status == 0 {
			status = http.StatusBadRequest
		}
		writeJSON(w, status, errorBody{Error: ae.Message, LockedBy: ae.LockedBy, Key: ae.Key})
		return
	}
	s.log.Error("admin request failed", "err", err)
	writeJSON(w, http.StatusInternalServerError, errorBody{Error: "internal error"})
}

func decodeAdminJSON(w http.ResponseWriter, r *http.Request, dst any, strict bool) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(dst); err != nil {
		if errors.Is(err, io.EOF) {
			return errors.New("request body is required")
		}
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("request body must be a single JSON value")
	}
	return nil
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	if s.opts.ConfigAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	writeJSON(w, http.StatusOK, s.opts.ConfigAdmin.Config())
}

func (s *Server) handleRules(w http.ResponseWriter, r *http.Request) {
	if s.opts.ConfigAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	writeJSON(w, http.StatusOK, s.opts.ConfigAdmin.Rules())
}

func (s *Server) handleSettingsPatch(w http.ResponseWriter, r *http.Request) {
	if s.opts.ConfigAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	var req SettingsUpdate
	if err := decodeAdminJSON(w, r, &req, false); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid json body: " + err.Error()})
		return
	}
	view, err := s.opts.ConfigAdmin.UpdateSettings(r.Context(), req)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleChannelsList(w http.ResponseWriter, r *http.Request) {
	if s.opts.ChannelAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	view := s.opts.ChannelAdmin.Channels()
	if view.Channels == nil {
		view.Channels = []ChannelView{}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleChannelCreate(w http.ResponseWriter, r *http.Request) {
	if s.opts.ChannelAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	var req ChannelCreate
	if err := decodeAdminJSON(w, r, &req, true); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid json body: " + err.Error()})
		return
	}
	view, err := s.opts.ChannelAdmin.CreateChannel(r.Context(), req)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, view)
}

func (s *Server) handleChannelDelete(w http.ResponseWriter, r *http.Request) {
	if s.opts.ChannelAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "channel id is required"})
		return
	}
	if err := s.opts.ChannelAdmin.DeleteChannel(r.Context(), id); err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleChannelPatch(w http.ResponseWriter, r *http.Request) {
	if s.opts.ChannelAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "channel id is required"})
		return
	}
	var patch ChannelPatch
	if err := decodeAdminJSON(w, r, &patch, true); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid json body: " + err.Error()})
		return
	}
	view, err := s.opts.ChannelAdmin.PatchChannel(r.Context(), id, patch)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleChannelRestart(w http.ResponseWriter, r *http.Request) {
	if s.opts.ChannelAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "channel id is required"})
		return
	}
	if err := s.opts.ChannelAdmin.RestartChannel(r.Context(), id); err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleSessionsList(w http.ResponseWriter, r *http.Request) {
	if s.opts.SessionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	list, err := s.opts.SessionAdmin.ListSessions(r.Context())
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if list == nil {
		list = []SessionView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"sessions": list})
}

func (s *Server) handleSessionMessages(w http.ResponseWriter, r *http.Request) {
	if s.opts.SessionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "session id is required"})
		return
	}
	limit := 200
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid limit"})
			return
		}
		limit = n
	}
	if limit > 1000 {
		limit = 1000
	}
	sess, msgs, err := s.opts.SessionAdmin.SessionMessages(r.Context(), id, limit)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if msgs == nil {
		msgs = []MessageView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess, "messages": msgs})
}

func (s *Server) handleSessionReset(w http.ResponseWriter, r *http.Request) {
	if s.opts.SessionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "session id is required"})
		return
	}
	sess, err := s.opts.SessionAdmin.ResetSession(r.Context(), id)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"session": sess})
}

func (s *Server) handleSessionStop(w http.ResponseWriter, r *http.Request) {
	if s.opts.SessionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "session id is required"})
		return
	}
	stopped, err := s.opts.SessionAdmin.StopSession(r.Context(), id)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "stopped": stopped})
}

func (s *Server) handleSessionDelete(w http.ResponseWriter, r *http.Request) {
	if s.opts.SessionAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "session id is required"})
		return
	}
	if err := s.opts.SessionAdmin.DeleteSession(r.Context(), id); err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}

func (s *Server) handlePersonaView(w http.ResponseWriter, r *http.Request) {
	if s.opts.PersonaAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	view, err := s.opts.PersonaAdmin.PersonaView(r.Context(), personaChannelID(r))
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if view.Files == nil {
		view.Files = []PersonaFileInfo{}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handlePersonaRead(w http.ResponseWriter, r *http.Request) {
	if s.opts.PersonaAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	if path == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "path is required"})
		return
	}
	file, err := s.opts.PersonaAdmin.ReadPersonaFile(r.Context(), personaChannelID(r), path)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, file)
}

func (s *Server) handlePersonaWrite(w http.ResponseWriter, r *http.Request) {
	if s.opts.PersonaAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	var req PersonaFileWrite
	if err := decodeAdminJSON(w, r, &req, true); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid json body: " + err.Error()})
		return
	}
	file, err := s.opts.PersonaAdmin.WritePersonaFile(r.Context(), personaChannelID(r), req.Path, req.Content)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, file)
}

func (s *Server) handlePersonaDelete(w http.ResponseWriter, r *http.Request) {
	if s.opts.PersonaAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	path := strings.TrimSpace(r.URL.Query().Get("path"))
	if path == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "path is required"})
		return
	}
	if err := s.opts.PersonaAdmin.DeletePersonaFile(r.Context(), personaChannelID(r), path); err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": path})
}

func (s *Server) handleMemorySearch(w http.ResponseWriter, r *http.Request) {
	if s.opts.MemoryAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	q := r.URL.Query()
	text := strings.TrimSpace(q.Get("q"))
	if text == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "q is required"})
		return
	}
	if utf8.RuneCountInString(text) > 200 {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "q is too long (max 200 characters)"})
		return
	}
	scope := strings.TrimSpace(q.Get("scope"))
	switch scope {
	case "", "c2c", "group":
	default:
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid scope"})
		return
	}
	limit := 20
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n <= 0 {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid limit"})
			return
		}
		limit = n
	}
	if limit > 100 {
		limit = 100
	}
	hits, err := s.opts.MemoryAdmin.MemorySearch(r.Context(), MemorySearchQuery{
		Q:       text,
		Peer:    strings.TrimSpace(q.Get("peer")),
		Channel: strings.TrimSpace(q.Get("channel")),
		Scope:   scope,
		Limit:   limit,
	})
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if hits == nil {
		hits = []MemoryChunkView{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

func (s *Server) handleMemoryStats(w http.ResponseWriter, r *http.Request) {
	if s.opts.MemoryAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	stats, err := s.opts.MemoryAdmin.MemoryStats(r.Context())
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if stats.Peers == nil {
		stats.Peers = []MemoryPeerStat{}
	}
	if stats.Retrieval == nil {
		stats.Retrieval = map[string]int{}
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *Server) handleMemoryConsolidate(w http.ResponseWriter, r *http.Request) {
	if s.opts.MemoryAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	var req struct {
		Day string `json:"day"`
	}
	if r.Body != nil {
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid JSON body"})
			return
		}
	}
	day := strings.TrimSpace(req.Day)
	if day == "" {
		day = strings.TrimSpace(r.URL.Query().Get("day"))
	}
	if day != "" {
		if parsed, err := time.Parse("2006-01-02", day); err != nil || parsed.Format("2006-01-02") != day {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "day must be YYYY-MM-DD"})
			return
		}
	}
	res, err := s.opts.MemoryAdmin.ConsolidateMemory(r.Context(), day)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleMemoryPeerDelete(w http.ResponseWriter, r *http.Request) {
	if s.opts.MemoryAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	peerID := strings.TrimSpace(r.PathValue("id"))
	if peerID == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "peer id is required"})
		return
	}
	q := r.URL.Query()
	mode := strings.TrimSpace(q.Get("mode"))
	if mode == "" {
		mode = "archive"
	}
	if mode != "break" && mode != "archive" && mode != "delete" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "mode must be break, archive or delete"})
		return
	}
	scope := strings.TrimSpace(q.Get("scope"))
	switch scope {
	case "", "c2c", "group":
	default:
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid scope"})
		return
	}
	n, err := s.opts.MemoryAdmin.DeleteMemoryPeer(r.Context(), peerID, mode, strings.TrimSpace(q.Get("channel")), scope)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "mode": mode, "affected": n})
}

func (s *Server) handleToolsList(w http.ResponseWriter, r *http.Request) {
	if s.opts.ToolAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	list := s.opts.ToolAdmin.Tools()
	if list == nil {
		list = []ToolView{}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	for i := range list {
		if list[i].Scopes == nil {
			list[i].Scopes = []string{}
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"tools": list})
}
