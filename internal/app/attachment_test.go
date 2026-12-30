package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"peanuts/internal/channel"
	"peanuts/internal/media"
	"peanuts/internal/session"
)

type recordingFetcher struct {
	mu     sync.Mutex
	urls   []string
	bodies map[string][]byte
	types  map[string]string
	fails  map[string]error
}

func (f *recordingFetcher) Get(ctx context.Context, rawURL string) (*media.FetchResponse, error) {
	f.mu.Lock()
	f.urls = append(f.urls, rawURL)
	fail := f.fails[rawURL]
	data, ok := f.bodies[rawURL]
	ctype := f.types[rawURL]
	f.mu.Unlock()
	if fail != nil {
		return nil, fail
	}
	if !ok {
		return nil, errors.New("unexpected url " + rawURL)
	}
	return &media.FetchResponse{
		Body:          io.NopCloser(bytes.NewReader(data)),
		ContentType:   ctype,
		ContentLength: int64(len(data)),
	}, nil
}

func (f *recordingFetcher) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.urls...)
}

func mediaFiles(t *testing.T, dataDir string) []string {
	t.Helper()
	root := filepath.Join(dataDir, "media")
	var out []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			out = append(out, path)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk media: %v", err)
	}
	return out
}

func TestAttachmentDownloadDedupLedgerAndPrompt(t *testing.T) {
	md5Name := strings.Repeat("a", 32) + ".jpg"
	png := []byte("\x89PNG\r\n\x1a\n" + "payload-one")
	url1 := "https://cdn.example/pic?sign=1"
	url2 := "https://cdn.example/pic?sign=2"
	url3 := "https://cdn.example/other.jpg"
	ff := &recordingFetcher{
		bodies: map[string][]byte{url1: png, url2: png, url3: []byte("\xff\xd8\xff\xe0jpeg-bytes")},
		types:  map[string]string{url1: "image/jpeg", url2: "image/jpeg", url3: "image/jpeg"},
	}
	env := newTestEnvWithMediaFetcher(t, nil, ff)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)
	ctx := context.Background()

	ev := c2cEvent("e1", "u1", "u1", "小明", "看看这张图", "m1")
	ev.Attachments = []channel.Attachment{{Kind: "image", URL: url1, Filename: md5Name, Size: int64(len(png)), MIME: "image/jpeg"}}
	env.adapter.events <- ev
	out := waitOutbound(t, env.adapter)
	if out.Text != "回复:看看这张图" {
		t.Fatalf("reply = %q", out.Text)
	}
	files := mediaFiles(t, env.dir)
	if len(files) != 1 {
		t.Fatalf("media files = %v", files)
	}
	hash := media.HashKey("h:" + strings.Repeat("a", 32))
	if filepath.Base(files[0]) != hash+".png" {
		t.Fatalf("media file = %q, want %s.png", files[0], hash)
	}
	if !strings.HasPrefix(files[0], filepath.Join(env.dir, "media", "qq-main")+string(filepath.Separator)) {
		t.Fatalf("media file outside channel dir: %q", files[0])
	}
	if data, err := os.ReadFile(files[0]); err != nil || !bytes.Equal(data, png) {
		t.Fatalf("stored bytes err=%v", err)
	}
	entry, ok, err := env.app.db.FindMedia(ctx, "qq-main", hash)
	if err != nil || !ok || entry.Path != files[0] || entry.MIME != "image/png" || entry.Size != int64(len(png)) {
		t.Fatalf("ledger entry = %+v ok=%v err=%v", entry, ok, err)
	}
	calls := env.llm.callsCopy()
	if len(calls) != 1 {
		t.Fatalf("llm calls = %d", len(calls))
	}
	sys := calls[0].Messages[0].text()
	if !strings.Contains(sys, "[当前消息附件]\n") || !strings.Contains(sys, "- 图片（"+md5Name+"）：本地文件 "+files[0]) {
		t.Fatalf("system prompt missing attachment path:\n%s", sys)
	}
	if strings.Contains(sys, "cdn.example") || strings.Contains(sys, "sign=1") {
		t.Fatalf("system prompt leaked URL:\n%s", sys)
	}

	// Same image in a later message (different signed URL) is a ledger hit.
	ev2 := c2cEvent("e2", "u1", "u1", "小明", "再看一眼", "m2")
	ev2.Attachments = []channel.Attachment{{Kind: "image", URL: url2, Filename: md5Name, Size: int64(len(png))}}
	env.adapter.events <- ev2
	if out := waitOutbound(t, env.adapter); out.Text != "回复:再看一眼" {
		t.Fatalf("second reply = %q", out.Text)
	}
	if got := ff.calls(); len(got) != 1 || got[0] != url1 {
		t.Fatalf("fetcher calls after dedup = %v", got)
	}
	if files2 := mediaFiles(t, env.dir); len(files2) != 1 || files2[0] != files[0] {
		t.Fatalf("media files after dedup = %v", files2)
	}
	sys2 := env.llm.callsCopy()[1].Messages[0].text()
	if !strings.Contains(sys2, files[0]) {
		t.Fatalf("second prompt missing cached path:\n%s", sys2)
	}

	// A different image downloads to a second file.
	ev3 := c2cEvent("e3", "u1", "u1", "小明", "换一张", "m3")
	ev3.Attachments = []channel.Attachment{{Kind: "image", URL: url3, Filename: "other.jpg", Size: 12}}
	env.adapter.events <- ev3
	if out := waitOutbound(t, env.adapter); out.Text != "回复:换一张" {
		t.Fatalf("third reply = %q", out.Text)
	}
	if got := ff.calls(); len(got) != 2 {
		t.Fatalf("fetcher calls = %v", got)
	}
	if files3 := mediaFiles(t, env.dir); len(files3) != 2 {
		t.Fatalf("media files = %v", files3)
	}
}

func TestAttachmentZeroDownloadBlockedUntriggeredAndFailed(t *testing.T) {
	png := []byte("\x89PNG\r\n\x1a\n" + "payload")
	blockedURL := "https://cdn.example/blocked"
	groupURL := "https://cdn.example/group"
	allowedURL := "https://cdn.example/allowed"
	failURL := "https://cdn.example/fail"
	ff := &recordingFetcher{
		bodies: map[string][]byte{allowedURL: png, groupURL: png, blockedURL: png},
		types:  map[string]string{allowedURL: "image/png", groupURL: "image/png", blockedURL: "image/png"},
		fails:  map[string]error{failURL: errors.New("network down")},
	}
	env := newTestEnvWithMediaFetcher(t, nil, ff)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	// 1. Unauthorized (not in c2c allowlist) with attachment: silent drop, zero download.
	denied := c2cEvent("e1", "stranger", "stranger", "路人", "看", "m1")
	denied.Attachments = []channel.Attachment{{Kind: "image", URL: blockedURL, Filename: "blocked.png"}}
	env.adapter.events <- denied
	// 2. Untriggered group message with attachment: wake drops it before attachment stage.
	chat := groupEvent("e2", "g1", "u2", "member-u2", "围观", false, "gm1")
	chat.Attachments = []channel.Attachment{{Kind: "image", URL: groupURL, Filename: "group.png"}}
	env.adapter.events <- chat
	// 3. Allowed trigger without attachment lets us know the previous events passed.
	env.adapter.events <- c2cEvent("e3", "u1", "u1", "小明", "在吗", "m2")
	if out := waitOutbound(t, env.adapter); out.Text != "回复:在吗" {
		t.Fatalf("allowed reply = %q", out.Text)
	}
	if got := ff.calls(); len(got) != 0 {
		t.Fatalf("blocked/untriggered attachments were downloaded: %v", got)
	}
	if files := mediaFiles(t, env.dir); len(files) != 0 {
		t.Fatalf("blocked/untriggered leaked files: %v", files)
	}

	// The untriggered group message is still persisted as text context with a label.
	groupKey := session.Key{ChannelID: "qq-main", Scope: channel.ScopeGroup, PeerID: "g1"}
	gsess, err := env.app.sessions.Get(context.Background(), groupKey)
	if err != nil {
		t.Fatalf("group session: %v", err)
	}
	gmsgs, err := env.app.db.RecentMessages(context.Background(), gsess.ID, gsess.Epoch, 20)
	if err != nil {
		t.Fatalf("group messages: %v", err)
	}
	if len(gmsgs) != 1 || gmsgs[0].Role != "context" || !strings.Contains(gmsgs[0].Content, "[图片]") {
		t.Fatalf("group context row = %+v", gmsgs)
	}

	// 4. Triggered attachment with a failing download degrades to a label, no URL leaked.
	broken := c2cEvent("e4", "u1", "u1", "小明", "能看见吗", "m3")
	broken.Attachments = []channel.Attachment{{Kind: "image", URL: failURL, Filename: "broken.jpg"}}
	env.adapter.events <- broken
	if out := waitOutbound(t, env.adapter); out.Text != "回复:能看见吗" {
		t.Fatalf("failed-download reply = %q", out.Text)
	}
	sys := env.llm.callsCopy()[1].Messages[0].text()
	if !strings.Contains(sys, "- 图片（broken.jpg）：未下载到本地") || strings.Contains(sys, failURL) {
		t.Fatalf("failed download prompt = %s", sys)
	}

	// 5. Triggered attachment downloads normally.
	ok := c2cEvent("e5", "u1", "u1", "小明", "这张呢", "m4")
	ok.Attachments = []channel.Attachment{{Kind: "image", URL: allowedURL, Filename: "ok.png"}}
	env.adapter.events <- ok
	if out := waitOutbound(t, env.adapter); out.Text != "回复:这张呢" {
		t.Fatalf("triggered reply = %q", out.Text)
	}
	if got := ff.calls(); len(got) != 2 || got[0] != failURL || got[1] != allowedURL {
		t.Fatalf("fetcher calls = %v", got)
	}
	if files := mediaFiles(t, env.dir); len(files) != 1 {
		t.Fatalf("media files = %v", files)
	}
}

func TestAttachmentDisabledByConfig(t *testing.T) {
	ff := &recordingFetcher{
		bodies: map[string][]byte{"https://cdn.example/off": []byte("x")},
		types:  map[string]string{"https://cdn.example/off": "image/png"},
	}
	env := newTestEnvWithMediaFetcher(t, func(u string) string {
		return baseConfigYAML(u) + "media:\n  enabled: false\n"
	}, ff)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	ev := c2cEvent("e1", "u1", "u1", "小明", "看看", "m1")
	ev.Attachments = []channel.Attachment{{Kind: "image", URL: "https://cdn.example/off", Filename: "off.png"}}
	env.adapter.events <- ev
	if out := waitOutbound(t, env.adapter); out.Text != "回复:看看" {
		t.Fatalf("reply = %q", out.Text)
	}
	if got := ff.calls(); len(got) != 0 {
		t.Fatalf("disabled media downloaded: %v", got)
	}
	if files := mediaFiles(t, env.dir); len(files) != 0 {
		t.Fatalf("disabled media wrote files: %v", files)
	}
	sys := env.llm.callsCopy()[0].Messages[0].text()
	if !strings.Contains(sys, "未下载到本地") {
		t.Fatalf("disabled prompt missing fallback label:\n%s", sys)
	}
}

func TestAttachmentBeforeQuietWindowMerge(t *testing.T) {
	quietOff := "rules:\n  quiet_window:\n    idle_ms: 0"
	quietOn := `rules:
  wake:
    enabled: true
    strong: ["akane"]
  quiet_window:
    idle_ms: 30
    empty_shell_ms: 0
    max_wait_ms: 500
    max_fragments: 4`
	urlA := "https://cdn.example/qa"
	urlB := "https://cdn.example/qb"
	ff := &recordingFetcher{
		bodies: map[string][]byte{
			urlA: []byte("\x89PNG\r\n\x1a\n" + "a"),
			urlB: []byte("\xff\xd8\xff\xe0b"),
		},
		types: map[string]string{urlA: "image/png", urlB: "image/jpeg"},
	}
	env := newTestEnvWithMediaFetcher(t, func(u string) string {
		b := baseConfigYAML(u)
		return strings.Replace(b, quietOff, quietOn, 1)
	}, ff)
	cancel, errc := env.start()
	defer env.stop(cancel, errc)

	f1 := groupEvent("e1", "g1", "u1", "member-u1", "akane 这两张图", false, "gm1")
	f1.Attachments = []channel.Attachment{{Kind: "image", URL: urlA, Filename: "a.png"}}
	f2 := groupEvent("e2", "g1", "u1", "member-u1", "对比一下", false, "gm2")
	f2.Attachments = []channel.Attachment{{Kind: "image", URL: urlB, Filename: "b.jpg"}}
	env.adapter.events <- f1
	env.adapter.events <- f2
	out := waitOutbound(t, env.adapter)
	if out.Text != "回复:akane 这两张图\n对比一下" {
		t.Fatalf("merged reply = %q", out.Text)
	}
	if got := ff.calls(); len(got) != 2 {
		t.Fatalf("fetcher calls = %v", got)
	}
	sys := env.llm.callsCopy()[0].Messages[0].text()
	if !strings.Contains(sys, "[当前消息附件]\n") || !strings.Contains(sys, "a.png") || !strings.Contains(sys, "b.jpg") {
		t.Fatalf("merged prompt missing both attachments:\n%s", sys)
	}
	if strings.Count(sys, "本地文件 ") != 2 {
		t.Fatalf("merged prompt local paths = %d:\n%s", strings.Count(sys, "本地文件 "), sys)
	}
}
