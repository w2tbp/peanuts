package app

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"peanuts/internal/config"
	"peanuts/internal/kb"
	"peanuts/internal/server"
)

var _ server.KBAdmin = (*App)(nil)

func effectiveKBEmbedderConfig(cfg *config.Config) config.EmbedderConfig {
	ec := cfg.KB.Embedder
	if strings.TrimSpace(ec.Type) == "" {
		return cfg.Memory.Embedder
	}
	if strings.TrimSpace(ec.Type) == "none" {
		return ec
	}
	if strings.TrimSpace(ec.BaseURL) == "" {
		ec.BaseURL = cfg.Memory.Embedder.BaseURL
	}
	if strings.TrimSpace(ec.APIKey) == "" {
		ec.APIKey = cfg.Memory.Embedder.APIKey
	}
	if strings.TrimSpace(ec.Model) == "" {
		ec.Model = cfg.Memory.Embedder.Model
	}
	if ec.Dims <= 0 {
		ec.Dims = cfg.Memory.Embedder.Dims
	}
	return ec
}

func kbDocToView(d kb.Doc) server.KBDocView {
	return server.KBDocView{
		ID:            d.ID,
		KBID:          d.KBID,
		Title:         d.Title,
		SourcePath:    d.SourcePath,
		ContentHash:   d.ContentHash,
		TotalChapters: d.TotalChapters,
		TotalChunks:   d.TotalChunks,
		IndexedChunks: d.IndexedChunks,
		Status:        d.Status,
		Error:         d.Error,
		CreatedAt:     d.CreatedAt,
		UpdatedAt:     d.UpdatedAt,
	}
}

func (a *App) ListKBDocs(ctx context.Context, kbID string) (server.KBDocsResponse, error) {
	cfg := a.cfgMgr.Current().Config()
	ec := effectiveKBEmbedderConfig(cfg)
	rc := cfg.KB.Reranker
	out := server.KBDocsResponse{
		Enabled: cfg.KB.Enabled,
		Embedder: server.KBEmbedderState{
			Type:  ec.Type,
			Model: ec.Model,
			Dims:  ec.Dims,
		},
		Reranker: server.KBRerankerState{
			Type:  rc.Type,
			Model: rc.Model,
			TopN:  rc.TopN,
		},
		Docs: []server.KBDocView{},
	}
	if a.kbMgr == nil {
		return out, nil
	}
	docs, err := a.kbMgr.ListDocs(ctx, kbID)
	if err != nil {
		return server.KBDocsResponse{}, err
	}
	out.Docs = make([]server.KBDocView, 0, len(docs))
	for _, d := range docs {
		out.Docs = append(out.Docs, kbDocToView(d))
	}
	return out, nil
}

func (a *App) ImportKBDoc(ctx context.Context, req server.KBImportRequest) (server.KBImportResponse, error) {
	if a.kbMgr == nil {
		return server.KBImportResponse{}, server.NewBadRequest("知识库服务未初始化")
	}
	if kbID := strings.TrimSpace(req.KBID); kbID != "" && !kb.ValidKBID(kbID) {
		return server.KBImportResponse{}, server.NewBadRequest("无效的 kb_id")
	}
	sourcePath := strings.TrimSpace(req.SourcePath)
	if sourcePath != "" && strings.TrimSpace(req.Content) == "" {
		ext := strings.ToLower(filepath.Ext(sourcePath))
		if ext != ".txt" && ext != ".md" {
			return server.KBImportResponse{}, server.NewBadRequest("仅支持导入 .txt 或 .md 文件")
		}
	}
	if strings.TrimSpace(req.Content) == "" && sourcePath == "" {
		return server.KBImportResponse{}, server.NewBadRequest("请上传文件或提供 source_path")
	}
	res, err := a.kbMgr.ImportAsync(ctx, kb.ImportRequest{
		KBID:       req.KBID,
		Title:      req.Title,
		SourcePath: sourcePath,
		Content:    req.Content,
	})
	if err != nil {
		return server.KBImportResponse{}, server.NewBadRequest(err.Error())
	}
	return server.KBImportResponse{
		Doc:     kbDocToView(res.Doc),
		Skipped: res.Skipped,
	}, nil
}

func (a *App) ReindexKBDoc(ctx context.Context, id int64) (server.KBDocView, error) {
	if a.kbMgr == nil {
		return server.KBDocView{}, server.NewBadRequest("知识库服务未初始化")
	}
	doc, err := a.kbMgr.Reindex(ctx, id)
	if err != nil {
		if errors.Is(err, kb.ErrNotFound) {
			return server.KBDocView{}, server.NewNotFound("文档不存在")
		}
		if errors.Is(err, kb.ErrAlreadyIndexing) {
			return server.KBDocView{}, server.NewBadRequest("文档正在索引中，请稍后再试")
		}
		return server.KBDocView{}, server.NewBadRequest(err.Error())
	}
	return kbDocToView(doc), nil
}

func (a *App) DeleteKBDoc(ctx context.Context, id int64) error {
	if a.kbMgr == nil {
		return server.NewBadRequest("知识库服务未初始化")
	}
	err := a.kbMgr.DeleteDoc(ctx, id)
	if err != nil {
		if errors.Is(err, kb.ErrNotFound) {
			return server.NewNotFound("文档不存在")
		}
		return fmt.Errorf("delete kb doc: %w", err)
	}
	return nil
}

func (a *App) SearchKB(ctx context.Context, req server.KBSearchRequest) (server.KBSearchResponse, error) {
	if a.kbMgr == nil {
		return server.KBSearchResponse{}, server.NewBadRequest("知识库服务未初始化")
	}
	if kbID := strings.TrimSpace(req.KBID); kbID != "" && !kb.ValidKBID(kbID) {
		return server.KBSearchResponse{}, server.NewBadRequest("无效的 kb_id")
	}
	q := strings.TrimSpace(req.Query)
	if q == "" {
		return server.KBSearchResponse{}, server.NewBadRequest("query 不能为空")
	}
	if req.MaxChapter < 0 {
		return server.KBSearchResponse{}, server.NewBadRequest("max_chapter 不能为负数")
	}
	// Admin debug search works even if kb.enabled is false so operators can
	// verify indexing before exposing kb_search to chat.
	res, err := a.kbMgr.SearchDebug(ctx, kb.Query{
		KBID:       req.KBID,
		Text:       q,
		TopK:       req.TopK,
		MaxChapter: req.MaxChapter,
	})
	if err != nil {
		return server.KBSearchResponse{}, err
	}
	hits := make([]server.KBHitView, 0, len(res.Hits))
	for _, h := range res.Hits {
		hits = append(hits, server.KBHitView{
			ChunkID:      h.Chunk.ID,
			DocID:        h.Chunk.DocID,
			KBID:         h.Chunk.KBID,
			DocTitle:     h.Chunk.DocTitle,
			ChapterNum:   h.Chunk.ChapterNum,
			ChapterTitle: h.Chunk.ChapterTitle,
			ChunkIndex:   h.Chunk.ChunkIndex,
			Source:       kb.FormatHitHeader(h.Chunk),
			Text:         h.Chunk.Text,
			Score:        h.Score,
			RRFScore:     h.RRFScore,
			VectorScore:  h.VectorScore,
			RerankScore:  h.RerankScore,
			Reranked:     h.Reranked,
		})
	}
	return server.KBSearchResponse{
		Hits:          hits,
		Degraded:      res.Degraded,
		Reranked:      res.Reranked,
		RerankSkipped: res.RerankSkip,
	}, nil
}

func (a *App) defaultKBForChannel(channelID string) string {
	cfg := a.cfgMgr.Current().Config()
	for _, cc := range cfg.Channels {
		if cc.ID == channelID && strings.TrimSpace(cc.KBID) != "" {
			return strings.TrimSpace(cc.KBID)
		}
	}
	return kb.DefaultKBID
}
