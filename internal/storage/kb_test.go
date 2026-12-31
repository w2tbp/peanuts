package storage

import (
	"context"
	"testing"

	"peanuts/internal/kb"
)

func TestKBStorageCRUDAndSearch(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()
	ctx := context.Background()

	docID, err := db.CreateKBDoc(ctx, kb.Doc{
		KBID:        "novel-a",
		Title:       "星辰物语",
		ContentHash: "abc123",
		Status:      kb.StatusIndexing,
	})
	if err != nil {
		t.Fatalf("CreateKBDoc: %v", err)
	}

	chunks := []kb.Chunk{
		{
			DocID:        docID,
			KBID:         "novel-a",
			ChapterNum:   1,
			ChapterTitle: "第一章 启程",
			ChunkIndex:   0,
			Text:         "林明在星辰学院遇见了苏雪，两人约定一起寻找失落的星核。",
			Vector:       []float32{1, 0, 0},
			EmbedModel:   "BAAI/bge-m3",
			Dims:         3,
		},
		{
			DocID:        docID,
			KBID:         "novel-a",
			ChapterNum:   10,
			ChapterTitle: "第十章 真相",
			ChunkIndex:   1,
			Text:         "林明在第十章揭开了星核的真正秘密，原来苏雪是守护者。",
			Vector:       []float32{0.9, 0.1, 0},
			EmbedModel:   "BAAI/bge-m3",
			Dims:         3,
		},
	}
	if err := db.InsertKBChunks(ctx, chunks); err != nil {
		t.Fatalf("InsertKBChunks: %v", err)
	}
	if err := db.UpdateKBDocStatus(ctx, docID, kb.StatusReady, "", 2, 2, 2); err != nil {
		t.Fatalf("UpdateKBDocStatus: %v", err)
	}

	// Verify FindKBDocByHash
	found, ok, err := db.FindKBDocByHash(ctx, "novel-a", "abc123")
	if err != nil || !ok || found.ID != docID || found.Status != kb.StatusReady {
		t.Fatalf("FindKBDocByHash = (%+v, %v, %v)", found, ok, err)
	}

	// FTS5 search (trigram term >= 3 runes) with MaxChapter spoiler filter.
	hits, err := db.SearchKBChunks(ctx, kb.KeywordSearchRequest{
		KBID:       "novel-a",
		Terms:      []string{"星辰学院"},
		MaxChapter: 5,
		Limit:      10,
	})
	if err != nil {
		t.Fatalf("SearchKBChunks FTS: %v", err)
	}
	if len(hits) != 1 || hits[0].ChapterNum != 1 || hits[0].DocTitle != "星辰物语" {
		t.Fatalf("unexpected FTS hits: %+v", hits)
	}

	// MaxChapter filter should exclude chapter 10 even when keyword matches both.
	hits, err = db.SearchKBChunks(ctx, kb.KeywordSearchRequest{
		KBID:       "novel-a",
		Terms:      []string{"林明"},
		MaxChapter: 5,
		Limit:      10,
	})
	if err != nil {
		t.Fatalf("SearchKBChunks short term LIKE: %v", err)
	}
	if len(hits) != 1 || hits[0].ChapterNum != 1 {
		t.Fatalf("expected only chapter 1 with MaxChapter=5, got %+v", hits)
	}

	// Force LIKE fallback (simulate FTS disabled).
	origFTS := db.fts
	db.fts = false
	likeHits, err := db.SearchKBChunks(ctx, kb.KeywordSearchRequest{
		KBID:       "novel-a",
		Terms:      []string{"星核"},
		MaxChapter: 0,
		Limit:      10,
	})
	db.fts = origFTS
	if err != nil {
		t.Fatalf("SearchKBChunks LIKE fallback: %v", err)
	}
	if len(likeHits) != 2 {
		t.Fatalf("expected 2 LIKE hits, got %d", len(likeHits))
	}

	// Streaming vector scan with MaxChapter filter.
	var scanned []kb.Chunk
	err = db.ScanKBChunks(ctx, kb.ScanFilter{KBID: "novel-a", MaxChapter: 5}, func(c kb.Chunk) error {
		scanned = append(scanned, c)
		return nil
	})
	if err != nil {
		t.Fatalf("ScanKBChunks: %v", err)
	}
	if len(scanned) != 1 || scanned[0].ChapterNum != 1 || len(scanned[0].Vector) != 3 {
		t.Fatalf("unexpected scanned chunks: %+v", scanned)
	}

	// Delete document cascades chunks.
	deleted, err := db.DeleteKBDoc(ctx, docID)
	if err != nil || !deleted {
		t.Fatalf("DeleteKBDoc = (%v, %v)", deleted, err)
	}
	docs, err := db.ListKBDocs(ctx, "novel-a")
	if err != nil || len(docs) != 0 {
		t.Fatalf("ListKBDocs after delete = (%+v, %v)", docs, err)
	}
}
