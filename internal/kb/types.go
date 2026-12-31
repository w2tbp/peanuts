package kb

import (
	"context"
	"errors"
	"regexp"
	"time"
)

const (
	DefaultKBID         = "default"
	DefaultChunkSize    = 500
	DefaultChunkOverlap = 100
	DefaultBatchSize    = 16
	DefaultTopK         = 6
	MaxTopK             = 30
	DefaultRerankTopN   = 20
	DefaultRRFK         = 60
	MaxReturnRunes      = 4000
	MaxFragmentRunes    = 800

	StatusIndexing = "indexing"
	StatusReady    = "ready"
	StatusFailed   = "failed"
)

var (
	ErrDisabled        = errors.New("kb: disabled")
	ErrNotFound        = errors.New("kb: document not found")
	ErrAlreadyIndexing = errors.New("kb: document is already indexing")

	kbIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`)
)

// ValidKBID reports whether id is a safe knowledge base identifier.
func ValidKBID(id string) bool {
	return kbIDRe.MatchString(id)
}

// Doc describes one imported document in the knowledge base.
type Doc struct {
	ID            int64
	KBID          string
	Title         string
	SourcePath    string
	ContentHash   string
	TotalChapters int
	TotalChunks   int
	IndexedChunks int
	Status        string
	Error         string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// Chunk is one indexed passage belonging to a Doc.
type Chunk struct {
	ID           int64
	DocID        int64
	KBID         string
	DocTitle     string
	ChapterNum   int
	ChapterTitle string
	ChunkIndex   int
	Text         string
	Vector       []float32
	EmbedModel   string
	Dims         int
	CreatedAt    time.Time
}

// KeywordSearchRequest filters keyword retrieval against kb_chunks.
type KeywordSearchRequest struct {
	KBID       string
	Terms      []string
	MaxChapter int
	Limit      int
}

// ScanFilter filters streaming vector scans over kb_chunks.
type ScanFilter struct {
	KBID       string
	MaxChapter int
}

// Store is implemented by internal/storage.DB.
type Store interface {
	CreateKBDoc(ctx context.Context, doc Doc) (int64, error)
	GetKBDoc(ctx context.Context, id int64) (Doc, bool, error)
	FindKBDocByHash(ctx context.Context, kbID, contentHash string) (Doc, bool, error)
	ListKBDocs(ctx context.Context, kbID string) ([]Doc, error)
	UpdateKBDocStatus(ctx context.Context, id int64, status, errMsg string, totalChapters, totalChunks, indexedChunks int) error
	DeleteKBDoc(ctx context.Context, id int64) (bool, error)
	DeleteKBDocChunks(ctx context.Context, docID int64) error
	InsertKBChunks(ctx context.Context, chunks []Chunk) error
	SearchKBChunks(ctx context.Context, req KeywordSearchRequest) ([]Chunk, error)
	ScanKBChunks(ctx context.Context, filter ScanFilter, fn func(Chunk) error) error
	FTSEnabled() bool
}

// Query specifies a knowledge-base search request.
type Query struct {
	KBID       string
	Text       string
	TopK       int
	MaxChapter int
}

// Hit is one ranked passage returned by Service.Search.
type Hit struct {
	Chunk       Chunk
	Score       float64
	RRFScore    float64
	VectorScore float64
	RerankScore float64
	Reranked    bool
}

// SearchResult is the outcome of Service.Search.
type SearchResult struct {
	Hits       []Hit
	Disabled   bool
	NoTerms    bool
	Degraded   bool // vector retrieval unavailable or failed
	Reranked   bool // reranker succeeded
	RerankSkip bool // reranker configured but failed/skipped
}
