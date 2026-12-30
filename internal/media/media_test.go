package media_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"peanuts/internal/media"
)

type memStore struct {
	mu   sync.Mutex
	next int64
	rows map[string]media.Entry
}

func newMemStore() *memStore { return &memStore{rows: make(map[string]media.Entry)} }

func storeKey(channelID, urlHash string) string { return channelID + "\x00" + urlHash }

func (s *memStore) FindMedia(ctx context.Context, channelID, urlHash string) (media.Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.rows[storeKey(channelID, urlHash)]
	return e, ok, nil
}

func (s *memStore) PutMedia(ctx context.Context, entry media.Entry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := storeKey(entry.ChannelID, entry.URLHash)
	if old, ok := s.rows[key]; ok {
		entry.ID = old.ID
	} else {
		s.next++
		entry.ID = s.next
	}
	s.rows[key] = entry
	return nil
}

func (s *memStore) GetMedia(ctx context.Context, id int64) (media.Entry, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.rows {
		if e.ID == id {
			return e, true, nil
		}
	}
	return media.Entry{}, false, nil
}

func (s *memStore) DeleteMedia(ctx context.Context, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, e := range s.rows {
		if e.ID == id {
			delete(s.rows, k)
			return nil
		}
	}
	return nil
}

func (s *memStore) ExpiredMedia(ctx context.Context, now time.Time) ([]media.Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []media.Entry
	for _, e := range s.rows {
		if !e.ExpiresAt.IsZero() && !now.Before(e.ExpiresAt) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *memStore) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

type fakeFetcher struct {
	mu    sync.Mutex
	calls map[string]int
	fn    func(ctx context.Context, url string) (*media.FetchResponse, error)
}

func (f *fakeFetcher) Get(ctx context.Context, rawURL string) (*media.FetchResponse, error) {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = make(map[string]int)
	}
	f.calls[rawURL]++
	f.mu.Unlock()
	return f.fn(ctx, rawURL)
}

func (f *fakeFetcher) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		n += c
	}
	return n
}

func bodyResp(data []byte, contentType string) *media.FetchResponse {
	return &media.FetchResponse{
		Body:          io.NopCloser(bytes.NewReader(data)),
		ContentType:   contentType,
		ContentLength: int64(len(data)),
	}
}

var pngBytes = []byte("\x89PNG\r\n\x1a\n" + "png-payload")

func TestManagerFetchDedupMagicAndPath(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	st := newMemStore()
	ff := &fakeFetcher{fn: func(_ context.Context, u string) (*media.FetchResponse, error) {
		if strings.Contains(u, "fallback-url") {
			return bodyResp([]byte("hello world"), "text/plain; charset=utf-8"), nil
		}
		return bodyResp(pngBytes, "image/jpeg"), nil
	}}
	mgr := media.New(media.Options{
		Root: root, MaxMB: 1, TTLHours: 24, Store: st, Fetcher: ff,
		Now: func() time.Time { return now },
	})
	ctx := context.Background()
	md5Name := strings.Repeat("A", 32) + ".jpg"
	req := media.Request{
		ChannelID: "qq-main", Kind: "image", URL: "https://cdn.example/img?sign=1",
		Filename: md5Name, Size: int64(len(pngBytes)), MIME: "image/jpeg",
	}
	ref, err := mgr.Fetch(ctx, req)
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	hash := media.HashKey("h:" + strings.Repeat("a", 32))
	wantPath := filepath.Join(root, "qq-main", "20261230", hash+".png")
	if ref.Path != wantPath {
		t.Fatalf("path = %q, want %q", ref.Path, wantPath)
	}
	if ref.Cached || ref.Size != int64(len(pngBytes)) || ref.MIME != "image/png" || ref.Filename != md5Name {
		t.Fatalf("ref = %+v", ref)
	}
	data, err := os.ReadFile(ref.Path)
	if err != nil || !bytes.Equal(data, pngBytes) {
		t.Fatalf("stored file = %q err=%v", data, err)
	}
	if ff.total() != 1 || st.count() != 1 {
		t.Fatalf("calls=%d rows=%d", ff.total(), st.count())
	}
	entry, ok, _ := st.FindMedia(ctx, "qq-main", hash)
	if !ok || entry.Path != wantPath || entry.Size != int64(len(pngBytes)) || entry.MIME != "image/png" {
		t.Fatalf("ledger entry = %+v ok=%v", entry, ok)
	}
	if !entry.ExpiresAt.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("expires = %v", entry.ExpiresAt)
	}

	// Same content MD5 name, different URL/size/extension: ledger hit, no download.
	req2 := req
	req2.URL = "https://cdn.example/other?sign=2"
	req2.Filename = strings.Repeat("a", 32) + ".png"
	req2.Size = 999
	ref2, err := mgr.Fetch(ctx, req2)
	if err != nil {
		t.Fatalf("second Fetch: %v", err)
	}
	if !ref2.Cached || ref2.Path != wantPath || ff.total() != 1 || st.count() != 1 {
		t.Fatalf("cached ref=%+v calls=%d rows=%d", ref2, ff.total(), st.count())
	}

	// Non-MD5 names dedupe by name+size.
	plain := media.Request{ChannelID: "qq-main", Kind: "image", URL: "https://cdn.example/plain-a?x=1", Filename: "photo.jpg", Size: int64(len(pngBytes))}
	ref3, err := mgr.Fetch(ctx, plain)
	if err != nil {
		t.Fatalf("plain Fetch: %v", err)
	}
	plain.URL = "https://cdn.example/plain-b?x=2"
	ref4, err := mgr.Fetch(ctx, plain)
	if err != nil || !ref4.Cached || ref4.Path != ref3.Path || ff.total() != 2 {
		t.Fatalf("name dedup ref=%+v err=%v calls=%d", ref4, err, ff.total())
	}

	// Empty filenames fall back to query-less URL+size.
	noName := media.Request{ChannelID: "qq-main", Kind: "file", URL: "https://cdn.example/fallback-url?token=1", Size: 11}
	ref5, err := mgr.Fetch(ctx, noName)
	if err != nil {
		t.Fatalf("url fallback Fetch: %v", err)
	}
	if filepath.Ext(ref5.Path) != ".bin" || ref5.MIME != "text/plain" || ref5.Filename != filepath.Base(ref5.Path) {
		t.Fatalf("url fallback ref = %+v", ref5)
	}
	noName.URL = "https://cdn.example/fallback-url?token=2"
	ref6, err := mgr.Fetch(ctx, noName)
	if err != nil || !ref6.Cached || ref6.Path != ref5.Path || ff.total() != 3 {
		t.Fatalf("url dedup ref=%+v err=%v calls=%d", ref6, err, ff.total())
	}

	// Channel IDs are sanitized into a single path segment.
	odd := media.Request{ChannelID: "qq main/../evil", Kind: "file", URL: "https://cdn.example/x", Filename: "a.txt", Size: 3}
	oddRef, err := mgr.Fetch(ctx, odd)
	if err != nil {
		t.Fatalf("odd channel Fetch: %v", err)
	}
	rel, err := filepath.Rel(root, oddRef.Path)
	if err != nil || strings.HasPrefix(rel, "..") || strings.Contains(rel, ".."+string(filepath.Separator)) || strings.Count(rel, string(filepath.Separator)) != 2 {
		t.Fatalf("odd channel path = %q rel=%q err=%v", oddRef.Path, rel, err)
	}
}

func TestManagerSingleflightAndFailureNotCached(t *testing.T) {
	root := t.TempDir()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	st := newMemStore()
	started := make(chan struct{})
	release := make(chan struct{})
	ff := &fakeFetcher{fn: func(_ context.Context, _ string) (*media.FetchResponse, error) {
		select {
		case <-started:
		default:
			close(started)
		}
		<-release
		return bodyResp(pngBytes, "image/png"), nil
	}}
	mgr := media.New(media.Options{Root: root, MaxMB: 1, TTLHours: 24, Store: st, Fetcher: ff, Now: func() time.Time { return now }})
	req := media.Request{ChannelID: "qq-main", Kind: "image", URL: "https://cdn.example/same", Filename: "same.png", Size: int64(len(pngBytes))}

	type result struct {
		ref media.Ref
		err error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			ref, err := mgr.Fetch(context.Background(), req)
			results <- result{ref, err}
		}()
	}
	<-started
	time.Sleep(20 * time.Millisecond)
	close(release)
	first := <-results
	second := <-results
	if first.err != nil || second.err != nil {
		t.Fatalf("errors: %v %v", first.err, second.err)
	}
	if first.ref.Path != second.ref.Path || ff.total() != 1 || st.count() != 1 {
		t.Fatalf("singleflight refs=%+v/%+v calls=%d rows=%d", first.ref, second.ref, ff.total(), st.count())
	}

	// Failures are not cached: the next attempt downloads again.
	fail := false
	ff2 := &fakeFetcher{fn: func(_ context.Context, _ string) (*media.FetchResponse, error) {
		if fail {
			return nil, errors.New("boom")
		}
		return bodyResp(pngBytes, "image/png"), nil
	}}
	mgr2 := media.New(media.Options{Root: t.TempDir(), MaxMB: 1, TTLHours: 24, Store: newMemStore(), Fetcher: ff2, Now: func() time.Time { return now }})
	fail = true
	if _, err := mgr2.Fetch(context.Background(), req); !errors.Is(err, media.ErrFetch) {
		t.Fatalf("first failure err = %v", err)
	}
	fail = false
	if _, err := mgr2.Fetch(context.Background(), req); err != nil {
		t.Fatalf("retry Fetch: %v", err)
	}
	if ff2.total() != 2 {
		t.Fatalf("retry calls = %d", ff2.total())
	}
}

func TestManagerLimitsQuotaAndCleanup(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	root := t.TempDir()
	st := newMemStore()
	ff := &fakeFetcher{fn: func(_ context.Context, u string) (*media.FetchResponse, error) {
		if strings.Contains(u, "big") {
			return bodyResp(bytes.Repeat([]byte("x"), 1024*1024+1), "application/octet-stream"), nil
		}
		if strings.Contains(u, "empty") {
			return bodyResp(nil, "application/octet-stream"), nil
		}
		return bodyResp(pngBytes, "image/png"), nil
	}}
	mgr := media.New(media.Options{Root: root, MaxMB: 1, TTLHours: 1, DailyLimit: 1, Store: st, Fetcher: ff, Now: clock})

	tooBig := media.Request{ChannelID: "qq-main", Kind: "file", URL: "https://cdn.example/too-big", Filename: "big.bin", Size: 2 * 1024 * 1024}
	if _, err := mgr.Fetch(ctx, tooBig); !errors.Is(err, media.ErrTooLarge) || ff.total() != 0 {
		t.Fatalf("declared too large err=%v calls=%d", err, ff.total())
	}
	bigBody := media.Request{ChannelID: "qq-main", Kind: "file", URL: "https://cdn.example/big-body", Filename: "bigbody.bin"}
	if _, err := mgr.Fetch(ctx, bigBody); !errors.Is(err, media.ErrTooLarge) || st.count() != 0 {
		t.Fatalf("body too large err=%v rows=%d", err, st.count())
	}
	empty := media.Request{ChannelID: "qq-main", Kind: "file", URL: "https://cdn.example/empty", Filename: "empty.bin"}
	if _, err := mgr.Fetch(ctx, empty); !errors.Is(err, media.ErrEmpty) || st.count() != 0 {
		t.Fatalf("empty err=%v rows=%d", err, st.count())
	}

	reqA := media.Request{ChannelID: "qq-main", Kind: "image", URL: "https://cdn.example/a", Filename: "a.png", Size: int64(len(pngBytes))}
	refA, err := mgr.Fetch(ctx, reqA)
	if err != nil {
		t.Fatalf("Fetch a: %v", err)
	}
	reqB := reqA
	reqB.URL = "https://cdn.example/b"
	reqB.Filename = "b.png"
	// Quota=1: a different key is rejected, while a cached hit still succeeds.
	if _, err := mgr.Fetch(ctx, reqB); !errors.Is(err, media.ErrQuota) {
		t.Fatalf("quota err = %v", err)
	}
	if _, err := mgr.Fetch(ctx, reqA); err != nil {
		t.Fatalf("cached fetch under exhausted quota: %v", err)
	}
	now = now.Add(24 * time.Hour)
	refB, err := mgr.Fetch(ctx, reqB)
	if err != nil {
		t.Fatalf("next day Fetch b: %v", err)
	}
	// refA expired (TTL 1h); refB was fetched 24h later and lives 1h.
	now = now.Add(30 * time.Minute)
	cleaned, err := mgr.Cleanup(ctx)
	if err != nil || cleaned != 1 {
		t.Fatalf("Cleanup cleaned=%d err=%v", cleaned, err)
	}
	if _, err := os.Stat(refA.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired file still present: %v", err)
	}
	if _, err := os.Stat(refB.Path); err != nil {
		t.Fatalf("fresh file removed: %v", err)
	}
	if st.count() != 1 {
		t.Fatalf("rows after cleanup = %d", st.count())
	}
	now = now.Add(2 * time.Hour)
	cleaned, err = mgr.Cleanup(ctx)
	if err != nil || cleaned != 1 || st.count() != 0 {
		t.Fatalf("second Cleanup cleaned=%d err=%v rows=%d", cleaned, err, st.count())
	}

	// TTL <= 0 means never expire: cleanup is a no-op and the file stays.
	stNoTTL := newMemStore()
	ffNoTTL := &fakeFetcher{fn: func(_ context.Context, _ string) (*media.FetchResponse, error) {
		return bodyResp(pngBytes, "image/png"), nil
	}}
	never := media.New(media.Options{Root: t.TempDir(), MaxMB: 1, TTLHours: 0, Store: stNoTTL, Fetcher: ffNoTTL, Now: clock})
	refN, err := never.Fetch(ctx, reqA)
	if err != nil {
		t.Fatalf("never Fetch: %v", err)
	}
	now = now.Add(100 * time.Hour)
	if n, err := never.Cleanup(ctx); err != nil || n != 0 || stNoTTL.count() != 1 {
		t.Fatalf("never Cleanup n=%d err=%v rows=%d", n, err, stNoTTL.count())
	}
	if _, err := os.Stat(refN.Path); err != nil {
		t.Fatalf("never-expire file removed: %v", err)
	}
}

func TestManagerCleanupLoopStopsOnCancel(t *testing.T) {
	ctx := context.Background()
	past := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	st := newMemStore()
	root := t.TempDir()
	oldPath := filepath.Join(root, "old.png")
	if err := os.WriteFile(oldPath, []byte("old"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := st.PutMedia(ctx, media.Entry{ChannelID: "qq-main", URLHash: "expired", Path: oldPath, Size: 3, CreatedAt: past, ExpiresAt: past.Add(time.Hour)}); err != nil {
		t.Fatalf("put: %v", err)
	}
	mgr := media.New(media.Options{Root: root, MaxMB: 1, TTLHours: 1, Store: st, Fetcher: &fakeFetcher{}, Now: func() time.Time { return now }})
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		mgr.CleanupLoop(loopCtx, 5*time.Millisecond)
		close(done)
	}()
	deadline := time.After(2 * time.Second)
	for st.count() != 0 {
		select {
		case <-deadline:
			t.Fatal("cleanup loop did not remove expired entry")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("cleanup loop did not stop on context cancellation")
	}
}

func TestHTTPFetcherSecurityAndRedirect(t *testing.T) {
	ctx := context.Background()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/redir":
			http.Redirect(w, r, "http://example.com/evil", http.StatusFound)
		case "/missing":
			http.NotFound(w, r)
		default:
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		}
	}))
	defer srv.Close()

	fetcher := media.NewHTTPFetcher(media.HTTPFetcherOptions{Client: srv.Client(), AllowPrivate: true})
	resp, err := fetcher.Get(ctx, srv.URL)
	if err != nil {
		t.Fatalf("tls fetch: %v", err)
	}
	data, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || !bytes.Equal(data, pngBytes) || resp.ContentType != "image/png" {
		t.Fatalf("fetch body err=%v ct=%q", err, resp.ContentType)
	}
	if _, err := fetcher.Get(ctx, strings.Replace(srv.URL, "https://", "http://", 1)); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("http err = %v", err)
	}
	if _, err := fetcher.Get(ctx, srv.URL+"/redir"); err == nil || !strings.Contains(err.Error(), "https") {
		t.Fatalf("redirect err = %v", err)
	}
	if _, err := fetcher.Get(ctx, srv.URL+"/missing"); err == nil || !strings.Contains(err.Error(), "404") {
		t.Fatalf("404 err = %v", err)
	}

	// Default fetcher blocks loopback/private targets before connecting.
	strict := media.NewHTTPFetcher(media.HTTPFetcherOptions{})
	for _, target := range []string{srv.URL, "https://127.0.0.1/secret", "https://10.0.0.1/a", "https://169.254.169.254/latest", "https://[::1]/"} {
		if _, err := strict.Get(ctx, target); err == nil || !strings.Contains(err.Error(), "blocked") {
			t.Errorf("strict Get(%s) err = %v, want blocked", target, err)
		}
	}
}

func TestManagerCleanupDetailsAndRemove(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	root := t.TempDir()
	st := newMemStore()
	mgr := media.New(media.Options{Root: root, MaxMB: 1, TTLHours: 1, Store: st, Fetcher: &fakeFetcher{}, Now: func() time.Time { return now }})

	writeFile := func(name string, data []byte) string {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}
	expiredPath := writeFile("expired.png", []byte("old-data"))
	freshPath := writeFile("fresh.png", []byte("fresh-data"))
	if err := st.PutMedia(ctx, media.Entry{ChannelID: "qq-main", URLHash: "old", Path: expiredPath, Size: 8, MIME: "image/png", CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour)}); err != nil {
		t.Fatalf("put expired: %v", err)
	}
	if err := st.PutMedia(ctx, media.Entry{ChannelID: "qq-main", URLHash: "new", Path: freshPath, Size: 10, MIME: "image/png", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatalf("put fresh: %v", err)
	}
	oldEntry, _, _ := st.FindMedia(ctx, "qq-main", "old")
	freshEntry, _, _ := st.FindMedia(ctx, "qq-main", "new")

	res, err := mgr.CleanupDetails(ctx)
	if err != nil || res.Removed != 1 || res.FreedBytes != 8 {
		t.Fatalf("CleanupDetails = %+v, %v", res, err)
	}
	if _, err := os.Stat(expiredPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expired file still present: %v", err)
	}
	// A missing file still allows the ledger row to be removed.
	if err := st.PutMedia(ctx, media.Entry{ChannelID: "qq-main", URLHash: "gone", Path: filepath.Join(root, "missing.png"), Size: 5, CreatedAt: now, ExpiresAt: now.Add(-time.Minute)}); err != nil {
		t.Fatalf("put gone: %v", err)
	}
	if res, err = mgr.CleanupDetails(ctx); err != nil || res.Removed != 1 || res.FreedBytes != 0 {
		t.Fatalf("CleanupDetails missing file = %+v, %v", res, err)
	}
	if oldEntry.ID == 0 || freshEntry.ID == 0 {
		t.Fatalf("IDs missing: old=%+v fresh=%+v", oldEntry, freshEntry)
	}

	rm, found, err := mgr.Remove(ctx, freshEntry.ID)
	if err != nil || !found || !rm.FileRemoved || rm.Entry.URLHash != "new" {
		t.Fatalf("Remove = %+v found=%v err=%v", rm, found, err)
	}
	if _, err := os.Stat(freshPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("removed file still present: %v", err)
	}
	if _, found, err := mgr.Remove(ctx, freshEntry.ID); err != nil || found {
		t.Fatalf("Remove again found=%v err=%v", found, err)
	}

	// Ledger paths outside the media root must never be deleted.
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("keep"), 0o644); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	if err := st.PutMedia(ctx, media.Entry{ChannelID: "qq-main", URLHash: "evil", Path: outside, Size: 4, CreatedAt: now}); err != nil {
		t.Fatalf("put evil: %v", err)
	}
	evil, _, _ := st.FindMedia(ctx, "qq-main", "evil")
	if _, found, err := mgr.Remove(ctx, evil.ID); !found || !errors.Is(err, media.ErrUnsafePath) {
		t.Fatalf("Remove outside found=%v err=%v", found, err)
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatalf("outside file was touched: %v", err)
	}
	if _, ok, _ := st.FindMedia(ctx, "qq-main", "evil"); !ok {
		t.Fatal("unsafe entry should stay in ledger when removal fails")
	}
}
