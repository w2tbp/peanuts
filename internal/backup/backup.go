// Package backup creates and restores portable snapshots of peanuts data:
// a consistent SQLite copy, config.yaml, persona files and the sticker library.
package backup

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// FormatName and FormatVersion identify the backup manifest.
const (
	FormatName    = "peanuts-backup"
	FormatVersion = 1
)

const (
	manifestName   = "manifest.json"
	databaseName   = "peanuts.db"
	configName     = "config.yaml"
	personaPrefix  = "persona/"
	stickersPrefix = "stickers/"
)

const (
	defaultMaxUploadBytes   = 256 << 20
	defaultMaxExtractBytes  = 512 << 20
	defaultMaxExtractFiles  = 5000
	defaultMaxManifestBytes = 1 << 20
)

var (
	ErrNotFound       = errors.New("backup: backup not found")
	ErrInvalidName    = errors.New("backup: invalid backup name")
	ErrInvalidArchive = errors.New("backup: invalid backup archive")
	ErrTooLarge       = errors.New("backup: archive exceeds size limit")
)

// Store is the database snapshot/restore contract; the implementation lives in
// internal/storage.
type Store interface {
	SnapshotTo(ctx context.Context, dest string) error
	RestoreFrom(ctx context.Context, src string) error
}

// Options configures a Manager. Empty paths derive from DataDir.
type Options struct {
	DataDir         string
	BackupDir       string
	ConfigPath      string
	PersonaDir      string
	StickersDir     string
	Store           Store
	ValidateDB      func(path string) error
	Version         string
	Now             func() time.Time
	Logger          *slog.Logger
	MaxUploadBytes  int64
	MaxExtractBytes int64
	MaxExtractFiles int
}

// Info describes one backup file in the backups directory.
type Info struct {
	Name          string    `json:"name"`
	Size          int64     `json:"size"`
	CreatedAt     time.Time `json:"created_at"`
	AppVersion    string    `json:"app_version,omitempty"`
	DatabaseBytes int64     `json:"database_bytes,omitempty"`
	Files         int       `json:"files,omitempty"`
}

// Manifest is stored as manifest.json inside each backup archive.
type Manifest struct {
	Format        string    `json:"format"`
	Version       int       `json:"version"`
	CreatedAt     time.Time `json:"created_at"`
	AppVersion    string    `json:"app_version,omitempty"`
	DatabaseBytes int64     `json:"database_bytes"`
	Files         int       `json:"files"`
	Bytes         int64     `json:"bytes"`
}

// RestoreResult reports the outcome of a restore operation.
type RestoreResult struct {
	RestoredAt       time.Time `json:"restored_at"`
	Source           string    `json:"source"`
	PreRestoreBackup string    `json:"pre_restore_backup"`
	Files            int       `json:"files"`
	DatabaseBytes    int64     `json:"database_bytes"`
	RestartRequired  bool      `json:"restart_required"`
	Message          string    `json:"message"`
}

// Manager owns backup creation, listing, deletion and restore.
type Manager struct {
	opts Options
	log  *slog.Logger
	mu   sync.Mutex
}

// New validates opts and applies defaults.
func New(opts Options) (*Manager, error) {
	opts.DataDir = strings.TrimSpace(opts.DataDir)
	if opts.DataDir == "" {
		opts.DataDir = "data"
	}
	if opts.BackupDir == "" {
		opts.BackupDir = filepath.Join(opts.DataDir, "backups")
	}
	if opts.ConfigPath == "" {
		opts.ConfigPath = filepath.Join(opts.DataDir, "config.yaml")
	}
	if opts.PersonaDir == "" {
		opts.PersonaDir = filepath.Join(opts.DataDir, "persona")
	}
	if opts.StickersDir == "" {
		opts.StickersDir = filepath.Join(opts.DataDir, "stickers")
	}
	if opts.Store == nil {
		return nil, errors.New("backup: store is required")
	}
	if opts.ValidateDB == nil {
		return nil, errors.New("backup: database validator is required")
	}
	if opts.Version == "" {
		opts.Version = "dev"
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.MaxUploadBytes <= 0 {
		opts.MaxUploadBytes = defaultMaxUploadBytes
	}
	if opts.MaxExtractBytes <= 0 {
		opts.MaxExtractBytes = defaultMaxExtractBytes
	}
	if opts.MaxExtractFiles <= 0 {
		opts.MaxExtractFiles = defaultMaxExtractFiles
	}
	return &Manager{opts: opts, log: opts.Logger}, nil
}

// List returns backups sorted newest first.
func (m *Manager) List() ([]Info, error) {
	entries, err := os.ReadDir(m.opts.BackupDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []Info{}, nil
		}
		return nil, err
	}
	out := make([]Info, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() {
			continue
		}
		name := de.Name()
		if !validName(name) {
			continue
		}
		fi, err := de.Info()
		if err != nil || !fi.Mode().IsRegular() {
			continue
		}
		out = append(out, infoFromFile(name, filepath.Join(m.opts.BackupDir, name), fi))
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].Name > out[j].Name
		}
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}

// Open opens a backup file for download.
func (m *Manager) Open(name string) (io.ReadCloser, Info, error) {
	path, fi, err := m.resolve(name)
	if err != nil {
		return nil, Info{}, err
	}
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, Info{}, wrapNotFound(name)
		}
		return nil, Info{}, err
	}
	return f, infoFromFile(name, path, fi), nil
}

// Delete removes a backup file.
func (m *Manager) Delete(name string) error {
	if !validName(name) {
		return wrapInvalidName(name)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	path, _, err := m.resolve(name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return wrapNotFound(name)
		}
		return err
	}
	return nil
}

// Create writes a new backup of the current data and returns its info.
func (m *Manager) Create(ctx context.Context) (Info, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.createLocked(ctx, "backup")
}

func (m *Manager) now() time.Time {
	return m.opts.Now()
}

func (m *Manager) resolve(name string) (string, os.FileInfo, error) {
	if !validName(name) {
		return "", nil, wrapInvalidName(name)
	}
	full := filepath.Join(m.opts.BackupDir, name)
	rel, err := filepath.Rel(m.opts.BackupDir, full)
	if err != nil || rel != name || strings.HasPrefix(rel, "..") {
		return "", nil, wrapInvalidName(name)
	}
	fi, err := os.Stat(full)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil, wrapNotFound(name)
		}
		return "", nil, err
	}
	if !fi.Mode().IsRegular() {
		return "", nil, wrapNotFound(name)
	}
	return full, fi, nil
}

func validName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, ".") {
		return false
	}
	if filepath.Base(name) != name {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == ':' {
			return false
		}
	}
	if !utf8.ValidString(name) {
		return false
	}
	return strings.HasSuffix(strings.ToLower(name), ".zip")
}

func infoFromFile(name, path string, fi os.FileInfo) Info {
	info := Info{
		Name:      name,
		Size:      fi.Size(),
		CreatedAt: fi.ModTime().UTC(),
	}
	if man, ok := readManifestFromZip(path); ok {
		info.CreatedAt = man.CreatedAt
		info.AppVersion = man.AppVersion
		info.DatabaseBytes = man.DatabaseBytes
		info.Files = man.Files
	}
	return info
}

func readManifestFromZip(path string) (Manifest, bool) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return Manifest{}, false
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != manifestName {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return Manifest{}, false
		}
		data, err := readAtMost(rc, defaultMaxManifestBytes)
		_ = rc.Close()
		if err != nil {
			return Manifest{}, false
		}
		var man Manifest
		if err := json.Unmarshal(data, &man); err != nil {
			return Manifest{}, false
		}
		if err := validateManifest(&man); err != nil {
			return Manifest{}, false
		}
		return man, true
	}
	return Manifest{}, false
}

func readAtMost(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("backup: manifest too large")
	}
	return data, nil
}

func validateManifest(man *Manifest) error {
	if man.Format != FormatName {
		return fmt.Errorf("%w: 不是 peanuts 备份文件", ErrInvalidArchive)
	}
	if man.Version != FormatVersion {
		return fmt.Errorf("%w: 不支持的备份版本 %d", ErrInvalidArchive, man.Version)
	}
	if man.DatabaseBytes < 0 || man.Files < 0 || man.Bytes < 0 {
		return fmt.Errorf("%w: 备份清单字段无效", ErrInvalidArchive)
	}
	return nil
}

func wrapInvalidName(name string) error {
	return fmt.Errorf("%w: %q", ErrInvalidName, name)
}

func wrapNotFound(name string) error {
	return fmt.Errorf("%w: %s", ErrNotFound, name)
}
