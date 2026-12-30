package backup

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

type archiveEntry struct {
	name string
	path string
	size int64
	dir  bool
}

func (m *Manager) createLocked(ctx context.Context, prefix string) (Info, error) {
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	if err := os.MkdirAll(m.opts.BackupDir, 0o755); err != nil {
		return Info{}, fmt.Errorf("创建备份目录失败: %w", err)
	}
	if err := os.MkdirAll(m.opts.DataDir, 0o755); err != nil {
		return Info{}, fmt.Errorf("创建数据目录失败: %w", err)
	}
	now := m.now()
	name, finalPath, err := m.uniqueNameLocked(prefix, now)
	if err != nil {
		return Info{}, err
	}

	tmpDir, err := os.MkdirTemp(m.opts.DataDir, ".backup-*")
	if err != nil {
		return Info{}, fmt.Errorf("创建备份暂存目录失败: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	snapshotPath := filepath.Join(tmpDir, databaseName)
	if err := m.opts.Store.SnapshotTo(ctx, snapshotPath); err != nil {
		return Info{}, fmt.Errorf("生成数据库快照失败: %w", err)
	}
	snapInfo, err := os.Stat(snapshotPath)
	if err != nil {
		return Info{}, fmt.Errorf("读取数据库快照信息失败: %w", err)
	}
	entries := []archiveEntry{{
		name: databaseName,
		path: snapshotPath,
		size: snapInfo.Size(),
	}}
	files := 1
	totalBytes := snapInfo.Size()

	if fi, err := os.Stat(m.opts.ConfigPath); err == nil {
		if !fi.Mode().IsRegular() {
			return Info{}, fmt.Errorf("配置文件 %s 不是常规文件", m.opts.ConfigPath)
		}
		entries = append(entries, archiveEntry{
			name: configName,
			path: m.opts.ConfigPath,
			size: fi.Size(),
		})
		files++
		totalBytes += fi.Size()
	} else if !errors.Is(err, os.ErrNotExist) {
		return Info{}, fmt.Errorf("读取配置文件失败: %w", err)
	}

	for _, tree := range []struct{ dir, prefix string }{
		{m.opts.PersonaDir, personaPrefix},
		{m.opts.StickersDir, stickersPrefix},
	} {
		list, n, sz, err := collectTree(ctx, tree.dir, tree.prefix)
		if err != nil {
			return Info{}, fmt.Errorf("收集备份文件失败: %w", err)
		}
		entries = append(entries, list...)
		files += n
		totalBytes += sz
	}

	manifest := Manifest{
		Format:        FormatName,
		Version:       FormatVersion,
		CreatedAt:     now,
		AppVersion:    m.opts.Version,
		DatabaseBytes: snapInfo.Size(),
		Files:         files,
		Bytes:         totalBytes,
	}

	tmp, err := os.CreateTemp(m.opts.BackupDir, ".creating-*.tmp")
	if err != nil {
		return Info{}, fmt.Errorf("创建备份临时文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	success := false
	defer func() {
		if !success {
			_ = tmp.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	zw := zip.NewWriter(tmp)
	if err := writeManifestEntry(zw, manifest, now); err != nil {
		return Info{}, err
	}
	for _, e := range entries {
		if err := writeArchiveEntry(ctx, zw, e, now); err != nil {
			return Info{}, err
		}
	}
	if err := zw.Close(); err != nil {
		return Info{}, fmt.Errorf("写入备份压缩包失败: %w", err)
	}
	if err := tmp.Chmod(0o600); err != nil {
		return Info{}, fmt.Errorf("设置备份文件权限失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Info{}, fmt.Errorf("关闭备份临时文件失败: %w", err)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		return Info{}, fmt.Errorf("保存备份文件失败: %w", err)
	}
	success = true

	stat, err := os.Stat(finalPath)
	if err != nil {
		return Info{}, fmt.Errorf("读取备份文件信息失败: %w", err)
	}
	return Info{
		Name:          name,
		Size:          stat.Size(),
		CreatedAt:     now,
		AppVersion:    m.opts.Version,
		DatabaseBytes: snapInfo.Size(),
		Files:         files,
	}, nil
}

func (m *Manager) uniqueNameLocked(prefix string, now time.Time) (string, string, error) {
	if prefix == "" {
		prefix = "backup"
	}
	stamp := now.Format("20060102-150405")
	for i := 1; i <= 9999; i++ {
		suffix := ""
		if i > 1 {
			suffix = fmt.Sprintf("-%d", i)
		}
		name := fmt.Sprintf("%s-%s%s.zip", prefix, stamp, suffix)
		path := filepath.Join(m.opts.BackupDir, name)
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			return name, path, nil
		} else if err != nil {
			return "", "", err
		}
	}
	return "", "", errors.New("backup: too many backups with the same timestamp")
}

func collectTree(ctx context.Context, root, prefix string) ([]archiveEntry, int, int64, error) {
	out := []archiveEntry{{name: prefix, path: root, dir: true}}
	fi, err := os.Stat(root)
	if errors.Is(err, os.ErrNotExist) {
		return out, 0, 0, nil
	}
	if err != nil {
		return nil, 0, 0, err
	}
	if !fi.IsDir() {
		return nil, 0, 0, fmt.Errorf("%s 不是目录", root)
	}
	files := 0
	var total int64
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if p == root {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := prefix + filepath.ToSlash(rel)
		if d.IsDir() {
			out = append(out, archiveEntry{name: name + "/", path: p, dir: true})
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		out = append(out, archiveEntry{name: name, path: p, size: info.Size()})
		files++
		total += info.Size()
		return nil
	})
	if err != nil {
		return nil, 0, 0, err
	}
	return out, files, total, nil
}

func writeManifestEntry(zw *zip.Writer, man Manifest, mod time.Time) error {
	data, err := json.MarshalIndent(man, "", "  ")
	if err != nil {
		return fmt.Errorf("编码备份清单失败: %w", err)
	}
	hdr := &zip.FileHeader{Name: manifestName, Method: zip.Deflate, Modified: mod.UTC()}
	hdr.SetMode(0o644)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return fmt.Errorf("写入备份清单失败: %w", err)
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("写入备份清单失败: %w", err)
	}
	return nil
}

func writeArchiveEntry(ctx context.Context, zw *zip.Writer, e archiveEntry, mod time.Time) error {
	hdr := &zip.FileHeader{Name: e.name, Modified: mod.UTC()}
	if e.dir {
		hdr.Method = zip.Store
		hdr.SetMode(os.ModeDir | 0o755)
		if _, err := zw.CreateHeader(hdr); err != nil {
			return fmt.Errorf("写入备份目录 %s 失败: %w", e.name, err)
		}
		return nil
	}
	hdr.Method = zip.Deflate
	hdr.SetMode(0o644)
	w, err := zw.CreateHeader(hdr)
	if err != nil {
		return fmt.Errorf("写入备份文件 %s 失败: %w", e.name, err)
	}
	src, err := os.Open(e.path)
	if err != nil {
		return fmt.Errorf("读取 %s 失败: %w", e.path, err)
	}
	defer src.Close()
	if _, err := copyWithContext(ctx, w, src); err != nil {
		return fmt.Errorf("写入备份文件 %s 失败: %w", e.name, err)
	}
	return nil
}
