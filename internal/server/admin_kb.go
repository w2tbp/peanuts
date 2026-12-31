package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const maxKBUploadBytes = 32 << 20 // 32 MiB max text/markdown upload

// KBDocView represents one KB document in the admin API.
type KBDocView struct {
	ID            int64     `json:"id"`
	KBID          string    `json:"kb_id"`
	Title         string    `json:"title"`
	SourcePath    string    `json:"source_path,omitempty"`
	ContentHash   string    `json:"content_hash,omitempty"`
	TotalChapters int       `json:"total_chapters"`
	TotalChunks   int       `json:"total_chunks"`
	IndexedChunks int       `json:"indexed_chunks"`
	Status        string    `json:"status"`
	Error         string    `json:"error,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// KBDocsResponse is returned by GET /api/v1/kb/docs.
type KBDocsResponse struct {
	Enabled  bool            `json:"enabled"`
	Embedder KBEmbedderState `json:"embedder"`
	Reranker KBRerankerState `json:"reranker"`
	Docs     []KBDocView     `json:"docs"`
}

type KBEmbedderState struct {
	Type  string `json:"type"`
	Model string `json:"model"`
	Dims  int    `json:"dims"`
}

type KBRerankerState struct {
	Type  string `json:"type"`
	Model string `json:"model"`
	TopN  int    `json:"top_n"`
}

// KBImportRequest carries an upload or server-path import.
type KBImportRequest struct {
	KBID       string `json:"kb_id"`
	Title      string `json:"title"`
	SourcePath string `json:"source_path"`
	Content    string `json:"content"`
}

// KBImportResponse is returned by POST /api/v1/kb/import.
type KBImportResponse struct {
	Doc     KBDocView `json:"doc"`
	Skipped bool      `json:"skipped"`
}

// KBSearchRequest is the body of POST /api/v1/kb/search.
type KBSearchRequest struct {
	KBID       string `json:"kb_id"`
	Query      string `json:"query"`
	MaxChapter int    `json:"max_chapter"`
	TopK       int    `json:"top_k"`
}

// KBHitView is one debug search hit returned by POST /api/v1/kb/search.
type KBHitView struct {
	ChunkID      int64   `json:"chunk_id"`
	DocID        int64   `json:"doc_id"`
	KBID         string  `json:"kb_id"`
	DocTitle     string  `json:"doc_title"`
	ChapterNum   int     `json:"chapter_num"`
	ChapterTitle string  `json:"chapter_title"`
	ChunkIndex   int     `json:"chunk_index"`
	Source       string  `json:"source"`
	Text         string  `json:"text"`
	Score        float64 `json:"score"`
	RRFScore     float64 `json:"rrf_score"`
	VectorScore  float64 `json:"vector_score,omitempty"`
	RerankScore  float64 `json:"rerank_score,omitempty"`
	Reranked     bool    `json:"reranked"`
}

// KBSearchResponse is returned by POST /api/v1/kb/search.
type KBSearchResponse struct {
	Hits          []KBHitView `json:"hits"`
	Degraded      bool        `json:"degraded"`
	Reranked      bool        `json:"reranked"`
	RerankSkipped bool        `json:"rerank_skipped"`
}

// KBAdmin manages knowledge base documents and debug search.
type KBAdmin interface {
	ListKBDocs(ctx context.Context, kbID string) (KBDocsResponse, error)
	ImportKBDoc(ctx context.Context, req KBImportRequest) (KBImportResponse, error)
	ReindexKBDoc(ctx context.Context, id int64) (KBDocView, error)
	DeleteKBDoc(ctx context.Context, id int64) error
	SearchKB(ctx context.Context, req KBSearchRequest) (KBSearchResponse, error)
}

func (s *Server) handleKBDocsList(w http.ResponseWriter, r *http.Request) {
	if s.opts.KBAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	kbID := strings.TrimSpace(r.URL.Query().Get("kb_id"))
	res, err := s.opts.KBAdmin.ListKBDocs(r.Context(), kbID)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if res.Docs == nil {
		res.Docs = []KBDocView{}
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleKBImport(w http.ResponseWriter, r *http.Request) {
	if s.opts.KBAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	var req KBImportRequest
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "multipart/form-data") {
		r.Body = http.MaxBytesReader(w, r.Body, maxKBUploadBytes+1<<20)
		if err := r.ParseMultipartForm(4 << 20); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeJSON(w, http.StatusBadRequest, errorBody{Error: "上传文件超过 32MB 限制"})
				return
			}
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "解析上传表单失败"})
			return
		}
		req.KBID = strings.TrimSpace(r.FormValue("kb_id"))
		req.Title = strings.TrimSpace(r.FormValue("title"))
		file, header, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "缺少上传文件字段 file"})
			return
		}
		defer file.Close()
		ext := strings.ToLower(filepath.Ext(header.Filename))
		if ext != ".txt" && ext != ".md" {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "仅支持上传 .txt 或 .md UTF-8 文本文件"})
			return
		}
		raw, err := io.ReadAll(io.LimitReader(file, maxKBUploadBytes+1))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "读取上传文件失败"})
			return
		}
		if len(raw) > maxKBUploadBytes {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "上传文件超过 32MB 限制"})
			return
		}
		req.Content = string(raw)
		if req.Title == "" {
			base := filepath.Base(header.Filename)
			req.Title = strings.TrimSuffix(base, filepath.Ext(base))
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, maxKBUploadBytes)
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				writeJSON(w, http.StatusBadRequest, errorBody{Error: "请求体超过 32MB 限制"})
				return
			}
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid JSON body"})
			return
		}
	}

	res, err := s.opts.KBAdmin.ImportKBDoc(r.Context(), req)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	status := http.StatusCreated
	if res.Skipped {
		status = http.StatusOK
	}
	writeJSON(w, status, res)
}

func (s *Server) handleKBReindex(w http.ResponseWriter, r *http.Request) {
	if s.opts.KBAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "无效的文档 ID"})
		return
	}
	doc, err := s.opts.KBAdmin.ReindexKBDoc(r.Context(), id)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"doc": doc})
}

func (s *Server) handleKBDelete(w http.ResponseWriter, r *http.Request) {
	if s.opts.KBAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "无效的文档 ID"})
		return
	}
	if err := s.opts.KBAdmin.DeleteKBDoc(r.Context(), id); err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleKBSearch(w http.ResponseWriter, r *http.Request) {
	if s.opts.KBAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	var req KBSearchRequest
	if err := decodeAdminJSON(w, r, &req, false); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid JSON body"})
		return
	}
	res, err := s.opts.KBAdmin.SearchKB(r.Context(), req)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if res.Hits == nil {
		res.Hits = []KBHitView{}
	}
	writeJSON(w, http.StatusOK, res)
}
