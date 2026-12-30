// Package media downloads inbound chat attachments into the local media cache
// and keeps the media_ledger bookkeeping in sync.
//
// Files are stored at <root>/<channel>/<yyyymmdd>/<hash>.<ext>. A ledger row
// keyed by (channel_id, url_hash) deduplicates repeated attachments, in-flight
// downloads for the same key are coalesced, and expired rows are removed by the
// cleanup loop.
package media

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
)

var (
	ErrNoURL        = errors.New("media: attachment has no url")
	ErrTooLarge     = errors.New("media: attachment exceeds size limit")
	ErrEmpty        = errors.New("media: attachment is empty")
	ErrStoreMissing = errors.New("media: ledger store unavailable")
	ErrFetch        = errors.New("media: download failed")
	ErrQuota        = errors.New("media: daily download quota exceeded")
	ErrUnsafePath   = errors.New("media: refusing to remove file outside media root")
)

// Request describes one inbound attachment to cache.
type Request struct {
	ChannelID string
	Kind      string // image | video | voice | audio | file
	URL       string
	Filename  string
	Size      int64
	MIME      string
}

// Ref points at a cached attachment file.
type Ref struct {
	Path     string
	Filename string
	Size     int64
	MIME     string
	Cached   bool
}

// Entry is one media_ledger row.
type Entry struct {
	ID        int64
	ChannelID string
	URLHash   string
	Path      string
	Size      int64
	MIME      string
	CreatedAt time.Time
	ExpiresAt time.Time // zero means never expires
}

// Store is the persistence contract for media_ledger; the implementation lives
// in internal/storage.
type Store interface {
	FindMedia(ctx context.Context, channelID, urlHash string) (Entry, bool, error)
	PutMedia(ctx context.Context, entry Entry) error
	DeleteMedia(ctx context.Context, id int64) error
	ExpiredMedia(ctx context.Context, now time.Time) ([]Entry, error)
}

// EntryLookup is an optional Store extension used by the admin API to remove a
// single ledger entry by id.
type EntryLookup interface {
	GetMedia(ctx context.Context, id int64) (Entry, bool, error)
}

// CleanupResult reports what a cleanup pass removed.
type CleanupResult struct {
	Removed    int
	FreedBytes int64
}

// RemoveResult reports a single-entry removal.
type RemoveResult struct {
	Entry       Entry
	FileRemoved bool
}

// Options configures a Manager. MaxMB <= 0 falls back to 200. TTLHours <= 0
// disables expiry cleanup. DailyLimit <= 0 disables the per-channel daily
// download quota.
type Options struct {
	Root       string
	MaxMB      int
	TTLHours   int
	DailyLimit int
	Store      Store
	Fetcher    Fetcher
	Logger     *slog.Logger
	Now        func() time.Time
}

const (
	defaultMaxMB      = 200
	defaultDailyLimit = 200
)

type call struct {
	done chan struct{}
	ref  Ref
	err  error
}

type quotaSlot struct {
	day   string
	count int
}

// Manager caches inbound attachments. It is safe for concurrent use.
type Manager struct {
	root       string
	maxMB      int
	ttlHours   int
	dailyLimit int
	store      Store
	fetcher    Fetcher
	log        *slog.Logger
	now        func() time.Time

	mu       sync.Mutex
	inflight map[string]*call
	quota    map[string]quotaSlot
}

func New(opts Options) *Manager {
	root := strings.TrimSpace(opts.Root)
	if root == "" {
		root = filepath.Join("data", "media")
	}
	if abs, err := filepath.Abs(root); err == nil {
		root = abs
	}
	root = filepath.Clean(root)
	maxMB := opts.MaxMB
	if maxMB <= 0 {
		maxMB = defaultMaxMB
	}
	ttl := opts.TTLHours
	if ttl < 0 {
		ttl = 0
	}
	fetcher := opts.Fetcher
	if fetcher == nil {
		fetcher = NewHTTPFetcher(HTTPFetcherOptions{})
	}
	logger := opts.Logger
	if logger == nil {
		logger = slog.Default()
	}
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	return &Manager{
		root:       root,
		maxMB:      maxMB,
		ttlHours:   ttl,
		dailyLimit: opts.DailyLimit,
		store:      opts.Store,
		fetcher:    fetcher,
		log:        logger,
		now:        now,
		inflight:   make(map[string]*call),
		quota:      make(map[string]quotaSlot),
	}
}

func (m *Manager) Root() string { return m.root }

func (m *Manager) MaxBytes() int64 { return int64(m.maxMB) * 1024 * 1024 }

func (m *Manager) TTLHours() int { return m.ttlHours }

// Fetch returns a cached local file for req, downloading it when the ledger has
// no live entry. Concurrent requests for the same (channel, dedup key) share
// one download; failures are not cached.
func (m *Manager) Fetch(ctx context.Context, req Request) (Ref, error) {
	if m == nil {
		return Ref{}, ErrStoreMissing
	}
	if strings.TrimSpace(req.URL) == "" {
		return Ref{}, ErrNoURL
	}
	key := DedupKey(req)
	if key == "" {
		return Ref{}, ErrNoURL
	}
	urlHash := HashKey(key)
	maxBytes := m.MaxBytes()
	if req.Size > maxBytes {
		return Ref{}, fmt.Errorf("%w: %d > %d", ErrTooLarge, req.Size, maxBytes)
	}
	flightKey := req.ChannelID + "\x00" + urlHash

	m.mu.Lock()
	if c, ok := m.inflight[flightKey]; ok {
		m.mu.Unlock()
		select {
		case <-c.done:
			return c.ref, c.err
		case <-ctx.Done():
			return Ref{}, ctx.Err()
		}
	}
	c := &call{done: make(chan struct{})}
	m.inflight[flightKey] = c
	m.mu.Unlock()

	ref, err := m.fetchOnce(ctx, req, urlHash, maxBytes)

	c.ref = ref
	c.err = err
	m.mu.Lock()
	delete(m.inflight, flightKey)
	m.mu.Unlock()
	close(c.done)
	if err != nil {
		return Ref{}, err
	}
	return ref, nil
}

func (m *Manager) fetchOnce(ctx context.Context, req Request, urlHash string, maxBytes int64) (Ref, error) {
	if m.store == nil {
		return Ref{}, ErrStoreMissing
	}
	now := m.now()
	if entry, ok, err := m.store.FindMedia(ctx, req.ChannelID, urlHash); err != nil {
		return Ref{}, fmt.Errorf("media: find ledger entry: %w", err)
	} else if ok {
		if !entryExpired(entry, now) {
			if st, serr := os.Stat(entry.Path); serr == nil && st.Mode().IsRegular() && st.Size() > 0 {
				return Ref{
					Path:     entry.Path,
					Filename: displayName(req.Filename, entry.Path),
					Size:     entry.Size,
					MIME:     entry.MIME,
					Cached:   true,
				}, nil
			}
		}
		if entry.Path != "" {
			_ = os.Remove(entry.Path)
		}
		if derr := m.store.DeleteMedia(ctx, entry.ID); derr != nil {
			m.log.Warn("media ledger stale row delete failed", "id", entry.ID, "err", derr)
		}
	}

	day := now.Format("20060102")
	if !m.reserveQuota(req.ChannelID, day) {
		return Ref{}, ErrQuota
	}
	ref, saved, err := m.download(ctx, req, urlHash, maxBytes, now)
	if err != nil {
		m.releaseQuota(req.ChannelID, day)
		return Ref{}, err
	}
	expires := time.Time{}
	if m.ttlHours > 0 {
		expires = now.Add(time.Duration(m.ttlHours) * time.Hour)
	}
	entry := Entry{
		ChannelID: req.ChannelID,
		URLHash:   urlHash,
		Path:      ref.Path,
		Size:      ref.Size,
		MIME:      ref.MIME,
		CreatedAt: now,
		ExpiresAt: expires,
	}
	if perr := m.store.PutMedia(ctx, entry); perr != nil {
		m.releaseQuota(req.ChannelID, day)
		if saved {
			_ = os.Remove(ref.Path)
		}
		return Ref{}, fmt.Errorf("media: record ledger entry: %w", perr)
	}
	return ref, nil
}

func (m *Manager) reserveQuota(channelID, day string) bool {
	if m.dailyLimit <= 0 {
		return true
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	slot := m.quota[channelID]
	if slot.day != day {
		slot = quotaSlot{day: day}
	}
	if slot.count >= m.dailyLimit {
		return false
	}
	slot.count++
	m.quota[channelID] = slot
	return true
}

func (m *Manager) releaseQuota(channelID, day string) {
	if m.dailyLimit <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	slot := m.quota[channelID]
	if slot.day == day && slot.count > 0 {
		slot.count--
		m.quota[channelID] = slot
	}
}

func (m *Manager) download(ctx context.Context, req Request, urlHash string, maxBytes int64, now time.Time) (Ref, bool, error) {
	resp, err := m.fetcher.Get(ctx, normalizeURL(req.URL))
	if err != nil {
		return Ref{}, false, fmt.Errorf("%w: %v", ErrFetch, err)
	}
	if resp == nil || resp.Body == nil {
		return Ref{}, false, fmt.Errorf("%w: empty response", ErrFetch)
	}
	defer resp.Body.Close()
	if resp.ContentLength > maxBytes {
		return Ref{}, false, fmt.Errorf("%w: content-length %d > %d", ErrTooLarge, resp.ContentLength, maxBytes)
	}

	var head [512]byte
	n, rerr := io.ReadFull(resp.Body, head[:])
	if rerr != nil && !errors.Is(rerr, io.EOF) && !errors.Is(rerr, io.ErrUnexpectedEOF) {
		return Ref{}, false, fmt.Errorf("%w: read body: %v", ErrFetch, rerr)
	}
	if n == 0 {
		return Ref{}, false, ErrEmpty
	}

	dir := filepath.Join(m.root, sanitizeSegment(req.ChannelID, "channel"), now.Format("20060102"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Ref{}, false, fmt.Errorf("media: create media dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".dl-*")
	if err != nil {
		return Ref{}, false, fmt.Errorf("media: create temp file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	written, werr := tmp.Write(head[:n])
	if werr != nil {
		_ = tmp.Close()
		return Ref{}, false, fmt.Errorf("media: write temp file: %w", werr)
	}
	remaining := maxBytes + 1 - int64(written)
	copied, cerr := io.Copy(tmp, io.LimitReader(resp.Body, remaining))
	if cerr != nil {
		_ = tmp.Close()
		return Ref{}, false, fmt.Errorf("%w: read body: %v", ErrFetch, cerr)
	}
	total := int64(written) + copied
	if total > maxBytes {
		_ = tmp.Close()
		return Ref{}, false, fmt.Errorf("%w: body exceeds %d bytes", ErrTooLarge, maxBytes)
	}
	if serr := tmp.Close(); serr != nil {
		return Ref{}, false, fmt.Errorf("media: close temp file: %w", serr)
	}

	ext, mimeType := fileType(req, head[:n], resp.ContentType)
	dest := filepath.Join(dir, urlHash+ext)
	if rerr := replaceFile(tmpPath, dest); rerr != nil {
		return Ref{}, false, fmt.Errorf("media: move file into place: %w", rerr)
	}
	cleanup = false
	return Ref{
		Path:     dest,
		Filename: displayName(req.Filename, dest),
		Size:     total,
		MIME:     mimeType,
	}, true, nil
}

// fileType picks the stored extension and MIME type. Image uploads are matched
// against magic bytes first because platform-declared image MIME/extension is
// not trustworthy.
func fileType(req Request, head []byte, contentType string) (string, string) {
	if isImageRequest(req) {
		if ext := imageExtension(head); ext != "" {
			return ext, imageMIME(ext)
		}
		ext := safeExt(req.Filename)
		if ext == "" {
			ext = ".bin"
		}
		return ext, firstMIME(contentType, req.MIME, "application/octet-stream")
	}
	ext := safeExt(req.Filename)
	if ext == "" {
		ext = ".bin"
	}
	return ext, firstMIME(contentType, req.MIME, "application/octet-stream")
}

func isImageRequest(req Request) bool {
	if strings.EqualFold(strings.TrimSpace(req.Kind), "image") {
		return true
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(req.MIME)), "image/")
}

func imageExtension(head []byte) string {
	switch {
	case len(head) >= 8 && string(head[:8]) == "\x89PNG\r\n\x1a\n":
		return ".png"
	case len(head) >= 3 && head[0] == 0xff && head[1] == 0xd8 && head[2] == 0xff:
		return ".jpg"
	case len(head) >= 6 && (string(head[:6]) == "GIF87a" || string(head[:6]) == "GIF89a"):
		return ".gif"
	case len(head) >= 12 && string(head[:4]) == "RIFF" && string(head[8:12]) == "WEBP":
		return ".webp"
	case len(head) >= 2 && head[0] == 'B' && head[1] == 'M':
		return ".bmp"
	}
	return ""
}

func imageMIME(ext string) string {
	switch ext {
	case ".png":
		return "image/png"
	case ".jpg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".bmp":
		return "image/bmp"
	}
	return "application/octet-stream"
}

func firstMIME(values ...string) string {
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if i := strings.IndexByte(v, ';'); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		if v != "" {
			return strings.ToLower(v)
		}
	}
	return "application/octet-stream"
}

func safeExt(name string) string {
	ext := strings.ToLower(filepath.Ext(baseName(name)))
	if len(ext) < 2 || len(ext) > 9 {
		return ""
	}
	for _, r := range ext[1:] {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9')) {
			return ""
		}
	}
	return ext
}

func displayName(filename, fallback string) string {
	if base := baseName(filename); base != "" {
		return base
	}
	return filepath.Base(fallback)
}

func baseName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndexAny(name, "/\\"); i >= 0 {
		name = name[i+1:]
	}
	return name
}

func sanitizeSegment(s, fallback string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := strings.Trim(b.String(), ".")
	if out == "" {
		return fallback
	}
	return out
}

func replaceFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	} else if _, statErr := os.Stat(dst); statErr != nil {
		return err
	}
	_ = os.Remove(dst)
	return os.Rename(src, dst)
}

func normalizeURL(raw string) string {
	s := strings.TrimSpace(raw)
	if strings.HasPrefix(s, "//") {
		return "https:" + s
	}
	return s
}

var md5NameRe = regexp.MustCompile(`^([0-9a-fA-F]{32})(?:\.[0-9a-zA-Z]+)?$`)

// DedupKey builds the stable identity used by the ledger. QQ media file names
// are content MD5 hashes; otherwise fall back to name+size or query-less URL+size.
func DedupKey(req Request) string {
	if name := baseName(req.Filename); name != "" {
		if m := md5NameRe.FindStringSubmatch(name); m != nil {
			return "h:" + strings.ToLower(m[1])
		}
		return fmt.Sprintf("n:%s|%d", name, req.Size)
	}
	raw := strings.TrimSpace(req.URL)
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(normalizeURL(raw)); err == nil {
		u.RawQuery = ""
		u.Fragment = ""
		return fmt.Sprintf("u:%s|%d", u.String(), req.Size)
	}
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		raw = raw[:i]
	}
	return fmt.Sprintf("u:%s|%d", raw, req.Size)
}

// HashKey returns the 32-hex ledger key and file stem for a dedup key.
func HashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

func entryExpired(entry Entry, now time.Time) bool {
	if entry.ExpiresAt.IsZero() {
		return false
	}
	return !now.Before(entry.ExpiresAt)
}

// Cleanup removes expired ledger rows and their files. TTLHours <= 0 disables
// expiry entirely.
func (m *Manager) Cleanup(ctx context.Context) (int, error) {
	res, err := m.CleanupDetails(ctx)
	return res.Removed, err
}

// CleanupDetails is Cleanup plus the number of file bytes actually freed.
func (m *Manager) CleanupDetails(ctx context.Context) (CleanupResult, error) {
	var res CleanupResult
	if m == nil || m.store == nil || m.ttlHours <= 0 {
		return res, nil
	}
	entries, err := m.store.ExpiredMedia(ctx, m.now())
	if err != nil {
		return res, fmt.Errorf("media: list expired entries: %w", err)
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		removed, rerr := m.removeFile(entry.Path)
		if rerr != nil {
			m.log.Warn("remove expired media file failed", "path", entry.Path, "err", rerr)
			continue
		}
		if derr := m.store.DeleteMedia(ctx, entry.ID); derr != nil {
			m.log.Warn("delete expired media ledger row failed", "id", entry.ID, "err", derr)
			continue
		}
		res.Removed++
		if removed {
			res.FreedBytes += entry.Size
		}
	}
	return res, nil
}

// Remove deletes one ledger entry and its cached file. found is false when the
// ledger row does not exist.
func (m *Manager) Remove(ctx context.Context, id int64) (RemoveResult, bool, error) {
	if m == nil || m.store == nil {
		return RemoveResult{}, false, ErrStoreMissing
	}
	lookup, ok := m.store.(EntryLookup)
	if !ok {
		return RemoveResult{}, false, ErrStoreMissing
	}
	entry, found, err := lookup.GetMedia(ctx, id)
	if err != nil {
		return RemoveResult{}, false, fmt.Errorf("media: get ledger entry: %w", err)
	}
	if !found {
		return RemoveResult{}, false, nil
	}
	removed, err := m.removeFile(entry.Path)
	if err != nil {
		return RemoveResult{}, true, err
	}
	if err := m.store.DeleteMedia(ctx, entry.ID); err != nil {
		return RemoveResult{}, true, fmt.Errorf("media: delete ledger entry: %w", err)
	}
	return RemoveResult{Entry: entry, FileRemoved: removed}, true, nil
}

func (m *Manager) removeFile(path string) (bool, error) {
	if strings.TrimSpace(path) == "" {
		return false, nil
	}
	absRoot, err := filepath.Abs(m.root)
	if err != nil {
		return false, fmt.Errorf("media: resolve media root: %w", err)
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return false, fmt.Errorf("media: resolve media path: %w", err)
	}
	rel, err := filepath.Rel(absRoot, absPath)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false, fmt.Errorf("%w: %s", ErrUnsafePath, path)
	}
	if err := os.Remove(absPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("media: remove file: %w", err)
	}
	return true, nil
}

// CleanupLoop runs Cleanup once immediately and then on every interval tick
// until ctx is cancelled.
func (m *Manager) CleanupLoop(ctx context.Context, interval time.Duration) {
	if m == nil || m.ttlHours <= 0 {
		return
	}
	if interval <= 0 {
		interval = time.Hour
	}
	logResult := func(n int, err error) {
		if err != nil {
			m.log.Warn("media cleanup failed", "err", err)
		} else if n > 0 {
			m.log.Info("expired media cleaned", "count", n)
		}
	}
	n, err := m.Cleanup(ctx)
	logResult(n, err)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := m.Cleanup(ctx)
			logResult(n, err)
		}
	}
}
