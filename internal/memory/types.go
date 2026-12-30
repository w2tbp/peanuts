// Package memory implements the recallable memory layer: transcript chunking,
// keyword + vector retrieval with RRF fusion, and incremental backfill. It
// holds no SQL; persistence is an interface implemented by internal/storage.
package memory

import (
	"context"
	"time"

	"peanuts/internal/channel"
	"peanuts/internal/session"
)

const (
	StatusActive       = "active"
	StatusArchived     = "archived"
	StatusForgotten    = "forgotten"
	StatusUnattributed = "unattributed"

	KindTranscript = "transcript"

	DefaultFactConfidence = 0.8
	DefaultFactImportance = 0.5
	MaxFactStatementRunes = 500
	MaxFactFieldRunes     = 120

	// DefaultChunkGap is the maximum idle gap between two messages that may
	// still be folded into the same chunk.
	DefaultChunkGap = 30 * time.Minute

	DefaultTopK = 6
	MaxTopK     = 50
	DefaultRRFK = 60
	// VectorFloor drops weak cosine matches from the vector lane entirely.
	VectorFloor = 0.45

	MaxFragmentRunes = 600
	MaxReturnRunes   = 3000
	MaxPromptRunes   = 2000

	MaxDiaryRunes        = 600
	MaxDiaryExcerptRunes = 120
	MaxDiaryFacts        = 8
	MaxDiaryChunks       = 4
	MaxEdgesPerPeer      = 100
	DefaultDiaryDecay    = 0.95
	MinDiaryDecay        = 0.05

	SourceKeyword = "keyword"
	SourceVector  = "vector"

	ModeKeyword         = "keyword"
	ModeHybrid          = "hybrid"
	ModeKeywordFallback = "keyword-fallback"
)

// Chunk is one recallable memory unit bound to an attribution
// (channel_id, scope, peer_id, session_id).
type Chunk struct {
	ID         int64
	ChannelID  string
	Scope      channel.Scope
	PeerID     string
	SessionID  string
	SeqStart   int64
	SeqEnd     int64
	Kind       string
	Text       string
	Importance float64
	Vector     []float32
	Dims       int
	EmbedModel string
	Status     string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// SearchRequest is a keyword search bound to one peer. All terms must match
// (AND semantics); attribution fields are mandatory and never relaxed.
type SearchRequest struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	Terms     []string
	Limit     int
}

// ScoredChunk is a keyword search hit in rank order (best first).
type ScoredChunk struct {
	Chunk
	Score float64
}

// ScanFilter selects the chunks streamed to a vector scan callback.
type ScanFilter struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
}

// Store is the persistence contract for memory chunks; the implementation
// lives in internal/storage.
type Store interface {
	InsertChunk(ctx context.Context, c Chunk) (int64, error)
	// ChunkCursor returns the highest seq_end already chunked for a session.
	ChunkCursor(ctx context.Context, sessionID string) (int64, error)
	// SearchChunks returns active same-peer chunks matching every term.
	SearchChunks(ctx context.Context, req SearchRequest) ([]ScoredChunk, error)
	// ScanActiveChunks streams active same-peer chunks row by row so callers
	// can score vectors without loading the whole peer into memory.
	ScanActiveChunks(ctx context.Context, filter ScanFilter, fn func(Chunk) error) error
	// PendingVectors lists active chunks whose stored vector is missing or was
	// produced by a different model/dimension.
	PendingVectors(ctx context.Context, model string, dims, limit int) ([]Chunk, error)
	UpdateChunkVector(ctx context.Context, id int64, vector []float32, model string, dims int) error
}

// Fact is one durable note/fact attributed to a conversation peer.
type Fact struct {
	ID            int64
	ChannelID     string
	Scope         channel.Scope
	PeerID        string
	Shared        bool
	Subject       string
	Predicate     string
	Object        string
	Statement     string
	Confidence    float64
	Importance    float64
	SourceChunkID int64
	Status        string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// FactQuery is a keyword search bound to one peer. All terms must match
// (AND semantics) across statement/subject/predicate/object; attribution
// fields are mandatory and never relaxed.
type FactQuery struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	Terms     []string
	Limit     int
}

// FactStore is the persistence contract for facts/notes.
type FactStore interface {
	InsertFact(ctx context.Context, f Fact) (int64, error)
	// SearchFacts returns active same-peer facts matching every term.
	SearchFacts(ctx context.Context, q FactQuery) ([]Fact, error)
}

// ForgetMode selects how much of a peer's memory is forgotten.
type ForgetMode string

const (
	// ForgetBreak severs the memory: records are marked forgotten and graph
	// edges are removed, but the data stays recoverable.
	ForgetBreak ForgetMode = "break"
	// ForgetArchive hides memory while keeping a snapshot.
	ForgetArchive ForgetMode = "archive"
	// ForgetDelete permanently removes memory records.
	ForgetDelete ForgetMode = "delete"
)

// ForgetResult counts the records touched by a forget operation.
type ForgetResult struct {
	Chunks  int64
	Facts   int64
	Diaries int64
	Edges   int64
}

func (r ForgetResult) Total() int64 {
	return r.Chunks + r.Facts + r.Diaries
}

// ForgetStore is the persistence contract for forgetting one peer.
type ForgetStore interface {
	ForgetPeer(ctx context.Context, channelID string, scope channel.Scope, peerID string, mode ForgetMode) (ForgetResult, error)
}

// SessionStore is the transcript source used by incremental backfill; it is
// satisfied by storage.DB.
type SessionStore interface {
	GetSession(ctx context.Context, id string) (session.Session, error)
	ListSessions(ctx context.Context) ([]session.Session, error)
	ListMessages(ctx context.Context, sessionID string, limit int) ([]session.Message, error)
}

// Query asks for memory snippets relevant to Text within one conversation.
// TopK <= 0 falls back to the service default.
type Query struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	Text      string
	TopK      int
}

// Hit is one recalled chunk with its provenance.
type Hit struct {
	Chunk
	Score       float64
	Sources     []string
	KeywordRank int
	VectorRank  int
	VectorScore float64
}

// Result is the outcome of a recall. Flags describe why the hit list is empty
// so callers can render a friendly message without guessing.
type Result struct {
	Hits     []Hit
	Facts    []Fact
	Diaries  []Diary
	Edges    []Edge
	Mode     string
	Degraded bool
	Disabled bool
	NoTerms  bool
	NoPeer   bool
}

// Diary is a per-day consolidated summary for one peer.
type Diary struct {
	ID        int64
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	Day       string
	Content   string
	Mood      string
	Decay     float64
	Status    string
	CreatedAt time.Time
	UpdatedAt time.Time
}

// DiaryQuery is a keyword search bound to one peer; attribution is mandatory
// and all terms must match (AND semantics) the diary content.
type DiaryQuery struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	Terms     []string
	Limit     int
}

// Edge is one knowledge-graph relation extracted from a fact.
type Edge struct {
	ID           int64
	ChannelID    string
	Scope        channel.Scope
	PeerID       string
	Src          string
	Rel          string
	Dst          string
	Weight       float64
	SourceFactID int64
	Status       string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// EdgeQuery is a keyword search bound to one peer; all terms must match
// across src/rel/dst and only active edges are returned.
type EdgeQuery struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
	Terms     []string
	Limit     int
}

// PeerRef identifies one peer's memory namespace.
type PeerRef struct {
	ChannelID string
	Scope     channel.Scope
	PeerID    string
}

// LayerStore is the persistence contract for diaries, graph edges and the
// consolidation inputs. Implementations must enforce exact peer attribution
// and never return archived/forgotten rows from search methods.
type LayerStore interface {
	ConsolidatePeers(ctx context.Context, from, to time.Time, limit int) ([]PeerRef, error)
	ChunksBetween(ctx context.Context, peer PeerRef, from, to time.Time, limit int) ([]Chunk, error)
	FactsTouchedBetween(ctx context.Context, peer PeerRef, from, to time.Time, limit int) ([]Fact, error)
	ActiveFacts(ctx context.Context, peer PeerRef, limit int) ([]Fact, error)
	UpsertDiary(ctx context.Context, d Diary) (int64, error)
	SearchDiaries(ctx context.Context, q DiaryQuery) ([]Diary, error)
	ReplaceEdges(ctx context.Context, peer PeerRef, edges []Edge) (int, error)
	SearchEdges(ctx context.Context, q EdgeQuery) ([]Edge, error)
}

// ConsolidateResult summarizes one consolidation run for a single day.
type ConsolidateResult struct {
	Day     string
	Peers   int
	Diaries int
	Edges   int
}

// Embedder turns text into vectors. Embedder.Model and Dims identify the
// vector space so stale vectors from another model are never mixed in.
type Embedder interface {
	Model() string
	Dims() int
	Embed(ctx context.Context, texts []string) ([][]float32, error)
}
