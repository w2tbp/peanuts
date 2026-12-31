package storage

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"peanuts/internal/kb"
	"peanuts/internal/memory"
)

var _ kb.Store = (*DB)(nil)

const kbDocCols = `id, kb_id, title, source_path, content_hash, total_chapters, total_chunks, indexed_chunks, status, error, created_at, updated_at`

const kbChunkCols = `c.id, c.doc_id, c.kb_id, d.title, c.chapter_num, c.chapter_title, c.chunk_index, c.text, COALESCE(c.embed_model, ''), c.dims, c.created_at`

const kbChunkColsWithVector = `c.id, c.doc_id, c.kb_id, d.title, c.chapter_num, c.chapter_title, c.chunk_index, c.text, c.vector, COALESCE(c.embed_model, ''), c.dims, c.created_at`

func scanKBDoc(sc rowScanner) (kb.Doc, error) {
	var (
		d       kb.Doc
		created int64
		updated int64
	)
	if err := sc.Scan(
		&d.ID, &d.KBID, &d.Title, &d.SourcePath, &d.ContentHash,
		&d.TotalChapters, &d.TotalChunks, &d.IndexedChunks,
		&d.Status, &d.Error, &created, &updated,
	); err != nil {
		return kb.Doc{}, err
	}
	d.CreatedAt = unixTime(created)
	d.UpdatedAt = unixTime(updated)
	return d, nil
}

func scanKBChunk(sc rowScanner, withVector bool) (kb.Chunk, error) {
	var (
		c       kb.Chunk
		blob    []byte
		dims    sql.NullInt64
		created int64
		err     error
	)
	if withVector {
		err = sc.Scan(&c.ID, &c.DocID, &c.KBID, &c.DocTitle, &c.ChapterNum, &c.ChapterTitle, &c.ChunkIndex, &c.Text, &blob, &c.EmbedModel, &dims, &created)
	} else {
		err = sc.Scan(&c.ID, &c.DocID, &c.KBID, &c.DocTitle, &c.ChapterNum, &c.ChapterTitle, &c.ChunkIndex, &c.Text, &c.EmbedModel, &dims, &created)
	}
	if err != nil {
		return kb.Chunk{}, err
	}
	if dims.Valid {
		c.Dims = int(dims.Int64)
	}
	if withVector {
		c.Vector = decodeVector(blob)
	}
	c.CreatedAt = unixTime(created)
	return c, nil
}

func (db *DB) CreateKBDoc(ctx context.Context, doc kb.Doc) (int64, error) {
	kbID := strings.TrimSpace(doc.KBID)
	if kbID == "" {
		kbID = kb.DefaultKBID
	}
	status := doc.Status
	if status == "" {
		status = kb.StatusIndexing
	}
	now := time.Now().UTC()
	created := doc.CreatedAt
	if created.IsZero() {
		created = now
	}
	updated := doc.UpdatedAt
	if updated.IsZero() {
		updated = created
	}
	res, err := db.sql.ExecContext(ctx,
		`INSERT INTO kb_docs (kb_id, title, source_path, content_hash, total_chapters, total_chunks, indexed_chunks, status, error, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		kbID, doc.Title, doc.SourcePath, doc.ContentHash,
		doc.TotalChapters, doc.TotalChunks, doc.IndexedChunks,
		status, doc.Error, created.Unix(), updated.Unix())
	if err != nil {
		return 0, fmt.Errorf("storage: create kb doc: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("storage: create kb doc id: %w", err)
	}
	return id, nil
}

func (db *DB) GetKBDoc(ctx context.Context, id int64) (kb.Doc, bool, error) {
	row := db.sql.QueryRowContext(ctx, `SELECT `+kbDocCols+` FROM kb_docs WHERE id = ?`, id)
	d, err := scanKBDoc(row)
	if err == sql.ErrNoRows {
		return kb.Doc{}, false, nil
	}
	if err != nil {
		return kb.Doc{}, false, fmt.Errorf("storage: get kb doc: %w", err)
	}
	return d, true, nil
}

func (db *DB) FindKBDocByHash(ctx context.Context, kbID, contentHash string) (kb.Doc, bool, error) {
	if strings.TrimSpace(contentHash) == "" {
		return kb.Doc{}, false, nil
	}
	if strings.TrimSpace(kbID) == "" {
		kbID = kb.DefaultKBID
	}
	row := db.sql.QueryRowContext(ctx,
		`SELECT `+kbDocCols+` FROM kb_docs WHERE kb_id = ? AND content_hash = ? ORDER BY id DESC LIMIT 1`,
		kbID, contentHash)
	d, err := scanKBDoc(row)
	if err == sql.ErrNoRows {
		return kb.Doc{}, false, nil
	}
	if err != nil {
		return kb.Doc{}, false, fmt.Errorf("storage: find kb doc by hash: %w", err)
	}
	return d, true, nil
}

func (db *DB) ListKBDocs(ctx context.Context, kbID string) ([]kb.Doc, error) {
	var (
		rows *sql.Rows
		err  error
	)
	if strings.TrimSpace(kbID) != "" {
		rows, err = db.sql.QueryContext(ctx,
			`SELECT `+kbDocCols+` FROM kb_docs WHERE kb_id = ? ORDER BY updated_at DESC, id DESC`,
			strings.TrimSpace(kbID))
	} else {
		rows, err = db.sql.QueryContext(ctx,
			`SELECT `+kbDocCols+` FROM kb_docs ORDER BY updated_at DESC, id DESC`)
	}
	if err != nil {
		return nil, fmt.Errorf("storage: list kb docs: %w", err)
	}
	defer rows.Close()
	var out []kb.Doc
	for rows.Next() {
		d, err := scanKBDoc(rows)
		if err != nil {
			return nil, fmt.Errorf("storage: scan kb doc: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: list kb docs rows: %w", err)
	}
	return out, nil
}

func (db *DB) UpdateKBDocStatus(ctx context.Context, id int64, status, errMsg string, totalChapters, totalChunks, indexedChunks int) error {
	now := time.Now().UTC().Unix()
	if _, err := db.sql.ExecContext(ctx,
		`UPDATE kb_docs
		 SET status = ?, error = ?, total_chapters = ?, total_chunks = ?, indexed_chunks = ?, updated_at = ?
		 WHERE id = ?`,
		status, errMsg, totalChapters, totalChunks, indexedChunks, now, id); err != nil {
		return fmt.Errorf("storage: update kb doc status: %w", err)
	}
	return nil
}

func (db *DB) DeleteKBDoc(ctx context.Context, id int64) (bool, error) {
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("storage: begin delete kb doc: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM kb_chunks WHERE doc_id = ?`, id); err != nil {
		return false, fmt.Errorf("storage: delete kb doc chunks: %w", err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM kb_docs WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("storage: delete kb doc: %w", err)
	}
	n, _ := res.RowsAffected()
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("storage: commit delete kb doc: %w", err)
	}
	return n > 0, nil
}

func (db *DB) DeleteKBDocChunks(ctx context.Context, docID int64) error {
	if _, err := db.sql.ExecContext(ctx, `DELETE FROM kb_chunks WHERE doc_id = ?`, docID); err != nil {
		return fmt.Errorf("storage: delete kb chunks: %w", err)
	}
	return nil
}

func (db *DB) InsertKBChunks(ctx context.Context, chunks []kb.Chunk) error {
	if len(chunks) == 0 {
		return nil
	}
	tx, err := db.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("storage: begin insert kb chunks: %w", err)
	}
	defer tx.Rollback()
	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO kb_chunks (doc_id, kb_id, chapter_num, chapter_title, chunk_index, text, vector, embed_model, dims, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("storage: prepare insert kb chunks: %w", err)
	}
	defer stmt.Close()
	now := time.Now().UTC().Unix()
	for _, c := range chunks {
		kbID := strings.TrimSpace(c.KBID)
		if kbID == "" {
			kbID = kb.DefaultKBID
		}
		created := now
		if !c.CreatedAt.IsZero() {
			created = c.CreatedAt.Unix()
		}
		var (
			vectorArg any
			dimsArg   any
		)
		if len(c.Vector) > 0 {
			vectorArg = encodeVector(c.Vector)
			dimsArg = len(c.Vector)
		} else if c.Dims > 0 {
			dimsArg = c.Dims
		}
		if _, err := stmt.ExecContext(ctx,
			c.DocID, kbID, c.ChapterNum, c.ChapterTitle, c.ChunkIndex,
			c.Text, vectorArg, c.EmbedModel, dimsArg, created); err != nil {
			return fmt.Errorf("storage: insert kb chunk: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("storage: commit insert kb chunks: %w", err)
	}
	return nil
}

func (db *DB) SearchKBChunks(ctx context.Context, req kb.KeywordSearchRequest) ([]kb.Chunk, error) {
	if len(req.Terms) == 0 || req.Limit <= 0 {
		return nil, nil
	}
	kbID := strings.TrimSpace(req.KBID)
	if kbID == "" {
		kbID = kb.DefaultKBID
	}
	limit := req.Limit
	if limit > 200 {
		limit = 200
	}

	var long, short []string
	seen := make(map[string]bool, len(req.Terms))
	for _, term := range req.Terms {
		t := strings.ToLower(strings.TrimSpace(term))
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		if memory.IsTrigramTerm(t) {
			long = append(long, t)
		} else {
			short = append(short, t)
		}
	}
	if len(long)+len(short) == 0 {
		return nil, nil
	}

	useFTS := db.fts && len(long) > 0
	from := ` FROM kb_chunks c JOIN kb_docs d ON d.id = c.doc_id`
	where := []string{
		`c.kb_id = ?`,
		`d.status = 'ready'`,
	}
	args := []any{kbID}
	if req.MaxChapter > 0 {
		where = append(where, `c.chapter_num <= ?`)
		args = append(args, req.MaxChapter)
	}
	order := `c.id ASC`
	if useFTS {
		from += ` JOIN kb_chunks_fts ON kb_chunks_fts.rowid = c.id`
		phrases := make([]string, len(long))
		for i, t := range long {
			phrases[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
		}
		where = append(where, `kb_chunks_fts MATCH ?`)
		args = append(args, strings.Join(phrases, " AND "))
		order = `bm25(kb_chunks_fts) ASC, c.id ASC`
		for _, t := range short {
			where = append(where, `c.text LIKE ? ESCAPE '\'`)
			args = append(args, likePattern(t))
		}
	} else {
		for _, t := range append(append([]string{}, long...), short...) {
			where = append(where, `c.text LIKE ? ESCAPE '\'`)
			args = append(args, likePattern(t))
		}
	}

	query := `SELECT ` + kbChunkCols + from + ` WHERE ` + strings.Join(where, " AND ") + ` ORDER BY ` + order + ` LIMIT ?`
	args = append(args, limit)
	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("storage: search kb chunks: %w", err)
	}
	defer rows.Close()
	var out []kb.Chunk
	for rows.Next() {
		c, err := scanKBChunk(rows, false)
		if err != nil {
			return nil, fmt.Errorf("storage: scan kb chunk: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("storage: search kb chunks rows: %w", err)
	}
	return out, nil
}

func (db *DB) ScanKBChunks(ctx context.Context, filter kb.ScanFilter, fn func(kb.Chunk) error) error {
	if fn == nil {
		return nil
	}
	kbID := strings.TrimSpace(filter.KBID)
	if kbID == "" {
		kbID = kb.DefaultKBID
	}
	where := []string{
		`c.kb_id = ?`,
		`d.status = 'ready'`,
		`c.vector IS NOT NULL`,
	}
	args := []any{kbID}
	if filter.MaxChapter > 0 {
		where = append(where, `c.chapter_num <= ?`)
		args = append(args, filter.MaxChapter)
	}
	query := `SELECT ` + kbChunkColsWithVector + ` FROM kb_chunks c JOIN kb_docs d ON d.id = c.doc_id WHERE ` + strings.Join(where, " AND ") + ` ORDER BY c.id ASC`
	rows, err := db.sql.QueryContext(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("storage: scan kb chunks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := ctx.Err(); err != nil {
			return err
		}
		c, err := scanKBChunk(rows, true)
		if err != nil {
			return fmt.Errorf("storage: scan kb chunk: %w", err)
		}
		if err := fn(c); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("storage: scan kb chunks rows: %w", err)
	}
	return nil
}
