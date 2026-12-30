package app

import (
	"context"
	"errors"
	"io"

	"peanuts/internal/backup"
	"peanuts/internal/server"
)

var _ server.BackupAdmin = (*App)(nil)

func (a *App) requireBackupManager() (*backup.Manager, error) {
	if a.backupMgr == nil {
		return nil, errors.New("backup manager unavailable")
	}
	return a.backupMgr, nil
}

func mapBackupErr(err error) error {
	switch {
	case errors.Is(err, backup.ErrNotFound):
		return server.NewNotFound(err.Error())
	case errors.Is(err, backup.ErrInvalidName),
		errors.Is(err, backup.ErrInvalidArchive),
		errors.Is(err, backup.ErrTooLarge):
		return server.NewBadRequest(err.Error())
	default:
		return err
	}
}

func backupInfoView(it backup.Info) server.BackupInfo {
	return server.BackupInfo{
		Name:          it.Name,
		Size:          it.Size,
		CreatedAt:     it.CreatedAt,
		AppVersion:    it.AppVersion,
		DatabaseBytes: it.DatabaseBytes,
		Files:         it.Files,
	}
}

func backupRestoreView(res backup.RestoreResult) server.BackupRestoreResult {
	return server.BackupRestoreResult{
		RestoredAt:       res.RestoredAt,
		Source:           res.Source,
		PreRestoreBackup: res.PreRestoreBackup,
		Files:            res.Files,
		DatabaseBytes:    res.DatabaseBytes,
		RestartRequired:  res.RestartRequired,
		Message:          res.Message,
	}
}

// ListBackups implements server.BackupAdmin.
func (a *App) ListBackups(ctx context.Context) ([]server.BackupInfo, error) {
	mgr, err := a.requireBackupManager()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	list, err := mgr.List()
	if err != nil {
		return nil, mapBackupErr(err)
	}
	out := make([]server.BackupInfo, 0, len(list))
	for _, it := range list {
		out = append(out, backupInfoView(it))
	}
	return out, nil
}

// CreateBackup implements server.BackupAdmin.
func (a *App) CreateBackup(ctx context.Context) (server.BackupInfo, error) {
	mgr, err := a.requireBackupManager()
	if err != nil {
		return server.BackupInfo{}, err
	}
	info, err := mgr.Create(ctx)
	if err != nil {
		return server.BackupInfo{}, mapBackupErr(err)
	}
	a.log.Info("backup created", "name", info.Name, "size", info.Size, "files", info.Files)
	return backupInfoView(info), nil
}

// OpenBackup implements server.BackupAdmin.
func (a *App) OpenBackup(ctx context.Context, name string) (io.ReadCloser, server.BackupInfo, error) {
	mgr, err := a.requireBackupManager()
	if err != nil {
		return nil, server.BackupInfo{}, err
	}
	if err := ctx.Err(); err != nil {
		return nil, server.BackupInfo{}, err
	}
	rc, info, err := mgr.Open(name)
	if err != nil {
		return nil, server.BackupInfo{}, mapBackupErr(err)
	}
	return rc, backupInfoView(info), nil
}

// DeleteBackup implements server.BackupAdmin.
func (a *App) DeleteBackup(ctx context.Context, name string) error {
	mgr, err := a.requireBackupManager()
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := mgr.Delete(name); err != nil {
		return mapBackupErr(err)
	}
	a.log.Info("backup deleted", "name", name)
	return nil
}

// RestoreBackup implements server.BackupAdmin.
func (a *App) RestoreBackup(ctx context.Context, name string) (server.BackupRestoreResult, error) {
	mgr, err := a.requireBackupManager()
	if err != nil {
		return server.BackupRestoreResult{}, err
	}
	res, err := mgr.Restore(ctx, name)
	if err != nil {
		return server.BackupRestoreResult{}, mapBackupErr(err)
	}
	a.log.Info("backup restore completed", "source", res.Source, "pre_restore_backup", res.PreRestoreBackup, "files", res.Files)
	return backupRestoreView(res), nil
}

// RestoreBackupUpload implements server.BackupAdmin.
func (a *App) RestoreBackupUpload(ctx context.Context, r io.Reader) (server.BackupRestoreResult, error) {
	mgr, err := a.requireBackupManager()
	if err != nil {
		return server.BackupRestoreResult{}, err
	}
	res, err := mgr.RestoreUpload(ctx, r)
	if err != nil {
		return server.BackupRestoreResult{}, mapBackupErr(err)
	}
	a.log.Info("backup restore completed", "source", res.Source, "pre_restore_backup", res.PreRestoreBackup, "files", res.Files)
	return backupRestoreView(res), nil
}
