package server

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

const (
	maxStickerUploadBytes = 8 << 20
	maxStickerUploadBody  = maxStickerUploadBytes + 1<<20
)

func (s *Server) handleStickersList(w http.ResponseWriter, r *http.Request) {
	if s.opts.StickerAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	view, err := s.opts.StickerAdmin.Stickers(r.Context())
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if view.Levels == nil {
		view.Levels = []string{}
	}
	if view.Categories == nil {
		view.Categories = []StickerCategoryView{}
	}
	if view.Stickers == nil {
		view.Stickers = []StickerItemView{}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleStickerUpload(w http.ResponseWriter, r *http.Request) {
	if s.opts.StickerAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxStickerUploadBody)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "uploaded sticker is too large (max 8 MB)"})
			return
		}
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid multipart form: " + err.Error()})
		return
	}
	if r.MultipartForm != nil {
		defer r.MultipartForm.RemoveAll()
	}
	category := strings.TrimSpace(r.FormValue("category"))
	if category == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "category is required"})
		return
	}
	file, header, err := r.FormFile("file")
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "file is required"})
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxStickerUploadBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "failed to read uploaded file"})
		return
	}
	if len(data) > maxStickerUploadBytes {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "uploaded sticker is too large (max 8 MB)"})
		return
	}
	filename := ""
	if header != nil {
		filename = header.Filename
	}
	var tags []string
	if r.MultipartForm != nil {
		tags = append(tags, r.MultipartForm.Value["tags"]...)
	}
	item, err := s.opts.StickerAdmin.UploadSticker(r.Context(), StickerUpload{
		Category: category,
		Filename: filename,
		Tags:     tags,
		Data:     data,
	})
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleStickerFile(w http.ResponseWriter, r *http.Request) {
	if s.opts.StickerAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	q := r.URL.Query()
	category := strings.TrimSpace(q.Get("category"))
	file := strings.TrimSpace(q.Get("file"))
	if category == "" || file == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "category and file are required"})
		return
	}
	data, mime, err := s.opts.StickerAdmin.ReadSticker(r.Context(), category, file)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, max-age=60")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleStickerTags(w http.ResponseWriter, r *http.Request) {
	if s.opts.StickerAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	var req StickerTagsUpdate
	if err := decodeAdminJSON(w, r, &req, true); err != nil {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid json body: " + err.Error()})
		return
	}
	category := strings.TrimSpace(req.Category)
	file := strings.TrimSpace(req.File)
	if category == "" || file == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "category and file are required"})
		return
	}
	item, err := s.opts.StickerAdmin.UpdateStickerTags(r.Context(), category, file, req.Tags)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, item)
}

func (s *Server) handleStickerDelete(w http.ResponseWriter, r *http.Request) {
	if s.opts.StickerAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	q := r.URL.Query()
	category := strings.TrimSpace(q.Get("category"))
	file := strings.TrimSpace(q.Get("file"))
	if category == "" || file == "" {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "category and file are required"})
		return
	}
	if err := s.opts.StickerAdmin.DeleteSticker(r.Context(), category, file); err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleMediaView(w http.ResponseWriter, r *http.Request) {
	if s.opts.MediaAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	view, err := s.opts.MediaAdmin.MediaView(r.Context())
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if view.Channels == nil {
		view.Channels = []MediaChannelUsageView{}
	}
	if view.Entries == nil {
		view.Entries = []MediaEntryView{}
	}
	writeJSON(w, http.StatusOK, view)
}

func (s *Server) handleMediaCleanup(w http.ResponseWriter, r *http.Request) {
	if s.opts.MediaAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	res, err := s.opts.MediaAdmin.CleanupMedia(r.Context())
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleMediaDelete(w http.ResponseWriter, r *http.Request) {
	if s.opts.MediaAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	raw := strings.TrimSpace(r.PathValue("id"))
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		writeJSON(w, http.StatusBadRequest, errorBody{Error: "invalid media id"})
		return
	}
	removed, err := s.opts.MediaAdmin.RemoveMedia(r.Context(), id)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if !removed {
		writeJSON(w, http.StatusNotFound, errorBody{Error: "media not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "id": id})
}
