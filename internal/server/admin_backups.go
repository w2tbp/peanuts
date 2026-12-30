package server

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"
)

const (
	// maxBackupUploadBytes mirrors the backup package default; the body limit
	// adds a small margin so the backup manager's own ErrTooLarge fires first
	// for ordinary oversized uploads while MaxBytesReader still caps streams.
	maxBackupUploadBytes = 256 << 20
	maxBackupUploadBody  = maxBackupUploadBytes + 1<<20
)

// BackupInfo describes one stored backup archive.
type BackupInfo struct {
	Name          string    `json:"name"`
	Size          int64     `json:"size"`
	CreatedAt     time.Time `json:"created_at"`
	AppVersion    string    `json:"app_version,omitempty"`
	DatabaseBytes int64     `json:"database_bytes,omitempty"`
	Files         int       `json:"files,omitempty"`
}

// BackupsView is returned by GET /backups.
type BackupsView struct {
	Backups []BackupInfo `json:"backups"`
}

// BackupRestoreResult reports the outcome of a restore operation.
type BackupRestoreResult struct {
	RestoredAt       time.Time `json:"restored_at"`
	Source           string    `json:"source"`
	PreRestoreBackup string    `json:"pre_restore_backup"`
	Files            int       `json:"files"`
	DatabaseBytes    int64     `json:"database_bytes"`
	RestartRequired  bool      `json:"restart_required"`
	Message          string    `json:"message"`
}

// BackupAdmin manages backup archives and restore operations.
type BackupAdmin interface {
	ListBackups(ctx context.Context) ([]BackupInfo, error)
	CreateBackup(ctx context.Context) (BackupInfo, error)
	OpenBackup(ctx context.Context, name string) (io.ReadCloser, BackupInfo, error)
	DeleteBackup(ctx context.Context, name string) error
	RestoreBackup(ctx context.Context, name string) (BackupRestoreResult, error)
	RestoreBackupUpload(ctx context.Context, r io.Reader) (BackupRestoreResult, error)
}

func (s *Server) handleBackupsList(w http.ResponseWriter, r *http.Request) {
	if s.opts.BackupAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	list, err := s.opts.BackupAdmin.ListBackups(r.Context())
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	if list == nil {
		list = []BackupInfo{}
	}
	writeJSON(w, http.StatusOK, BackupsView{Backups: list})
}

func (s *Server) handleBackupCreate(w http.ResponseWriter, r *http.Request) {
	if s.opts.BackupAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	info, err := s.opts.BackupAdmin.CreateBackup(r.Context())
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, info)
}

func (s *Server) handleBackupDownload(w http.ResponseWriter, r *http.Request) {
	if s.opts.BackupAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	name := r.PathValue("name")
	rc, info, err := s.opts.BackupAdmin.OpenBackup(r.Context(), name)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	defer rc.Close()
	filename := info.Name
	if filename == "" {
		filename = name
	}
	if disposition := mime.FormatMediaType("attachment", map[string]string{"filename": filename}); disposition != "" {
		w.Header().Set("Content-Disposition", disposition)
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if info.Size > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(info.Size, 10))
	}
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, rc); err != nil {
		s.log.Warn("backup download interrupted", "name", name, "err", err)
	}
}

func (s *Server) handleBackupDelete(w http.ResponseWriter, r *http.Request) {
	if s.opts.BackupAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	name := r.PathValue("name")
	if err := s.opts.BackupAdmin.DeleteBackup(r.Context(), name); err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleBackupRestoreUpload(w http.ResponseWriter, r *http.Request) {
	if s.opts.BackupAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBackupUploadBody)
	res, err := s.opts.BackupAdmin.RestoreBackupUpload(r.Context(), r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			writeJSON(w, http.StatusBadRequest, errorBody{Error: "uploaded backup is too large"})
			return
		}
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	if s.opts.BackupAdmin == nil {
		s.adminUnavailable(w)
		return
	}
	name := r.PathValue("name")
	res, err := s.opts.BackupAdmin.RestoreBackup(r.Context(), name)
	if err != nil {
		s.writeAdminError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}
