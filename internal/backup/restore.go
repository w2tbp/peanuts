package backup

import (
	"archive/zip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

// Restore restores the named backup from the backups directory.
func (m *Manager) Restore(ctx context.Context, name string) (RestoreResult, error) {
	if !validName(name) {
		return RestoreResult{}, wrapInvalidName(name)
	}
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	path, _, err := m.resolve(name)
	if err != nil {
		return RestoreResult{}, err
	}
	return m.restoreLocked(ctx, path, name)
}

// RestoreUpload restores a backup archive read from r (for example an uploaded
// zip file). The archive is written to a temporary file first and must pass the
// same validation as a stored backup.
func (m *Manager) RestoreUpload(ctx context.Context, r io.Reader) (RestoreResult, error) {
	if r == nil {
		return RestoreResult{}, fmt.Errorf("%w: 请上传备份文件", ErrInvalidArchive)
	}
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}
	if err := os.MkdirAll(m.opts.BackupDir, 0o755); err != nil {
		return RestoreResult{}, fmt.Errorf("创建备份目录失败: %w", err)
	}
	tmp, err := os.CreateTemp(m.opts.BackupDir, ".upload-*.zip")
	if err != nil {
		return RestoreResult{}, fmt.Errorf("创建上传临时文件失败: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)

	written, err := copyWithLimit(ctx, tmp, r, m.opts.MaxUploadBytes)
	if err != nil {
		_ = tmp.Close()
		if errors.Is(err, ErrTooLarge) {
			return RestoreResult{}, fmt.Errorf("%w: 上传文件超过上限 %d 字节", ErrTooLarge, m.opts.MaxUploadBytes)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return RestoreResult{}, err
		}
		return RestoreResult{}, fmt.Errorf("保存上传文件失败: %w", err)
	}
	if written == 0 {
		_ = tmp.Close()
		return RestoreResult{}, fmt.Errorf("%w: 备份文件为空", ErrInvalidArchive)
	}
	if err := tmp.Close(); err != nil {
		return RestoreResult{}, fmt.Errorf("关闭上传临时文件失败: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	return m.restoreLocked(ctx, tmpPath, "upload")
}

func (m *Manager) restoreLocked(ctx context.Context, zipPath, source string) (RestoreResult, error) {
	if err := ctx.Err(); err != nil {
		return RestoreResult{}, err
	}
	if err := os.MkdirAll(m.opts.DataDir, 0o755); err != nil {
		return RestoreResult{}, fmt.Errorf("创建数据目录失败: %w", err)
	}
	stagingRoot, err := os.MkdirTemp(m.opts.DataDir, ".restore-*")
	if err != nil {
		return RestoreResult{}, fmt.Errorf("创建恢复暂存目录失败: %w", err)
	}
	_ = os.Chmod(stagingRoot, 0o700)
	defer os.RemoveAll(stagingRoot)

	extractDir := filepath.Join(stagingRoot, "extract")
	if err := os.MkdirAll(extractDir, 0o700); err != nil {
		return RestoreResult{}, fmt.Errorf("创建解压目录失败: %w", err)
	}

	ex, err := extractArchive(ctx, zipPath, extractDir, m.opts.MaxExtractBytes, m.opts.MaxExtractFiles)
	if err != nil {
		return RestoreResult{}, err
	}
	if !ex.hasDB {
		return RestoreResult{}, fmt.Errorf("%w: 备份中缺少数据库文件 %s", ErrInvalidArchive, databaseName)
	}
	stagedDB := filepath.Join(extractDir, databaseName)
	dbInfo, err := os.Stat(stagedDB)
	if err != nil || !dbInfo.Mode().IsRegular() {
		return RestoreResult{}, fmt.Errorf("%w: 备份中的数据库文件无效", ErrInvalidArchive)
	}
	if err := m.opts.ValidateDB(stagedDB); err != nil {
		return RestoreResult{}, fmt.Errorf("%w: 数据库校验失败: %w", ErrInvalidArchive, err)
	}

	pre, err := m.createLocked(ctx, "pre-restore")
	if err != nil {
		return RestoreResult{}, fmt.Errorf("创建恢复前自动备份失败: %w", err)
	}
	m.log.Info("已创建恢复前自动备份", "backup", pre.Name)

	var swaps []*swapState
	rollbackSwaps := func() {
		for i := len(swaps) - 1; i >= 0; i-- {
			if err := swaps[i].rollback(); err != nil {
				m.log.Error("回滚恢复文件失败", "target", swaps[i].target, "err", err)
			}
		}
	}

	if ex.hasPersona {
		sw, err := applyDirSwap(ctx, filepath.Join(extractDir, "persona"), m.opts.PersonaDir)
		if err != nil {
			rollbackSwaps()
			return RestoreResult{}, fmt.Errorf("恢复人格文件失败: %w", err)
		}
		swaps = append(swaps, sw)
	}
	if ex.hasStickers {
		sw, err := applyDirSwap(ctx, filepath.Join(extractDir, "stickers"), m.opts.StickersDir)
		if err != nil {
			rollbackSwaps()
			return RestoreResult{}, fmt.Errorf("恢复梗图文件失败: %w", err)
		}
		swaps = append(swaps, sw)
	}
	if ex.hasConfig {
		sw, err := applyFileSwap(ctx, filepath.Join(extractDir, configName), m.opts.ConfigPath)
		if err != nil {
			rollbackSwaps()
			return RestoreResult{}, fmt.Errorf("恢复配置文件失败: %w", err)
		}
		swaps = append(swaps, sw)
	}

	rollbackDB := filepath.Join(stagingRoot, "rollback.db")
	if err := m.opts.Store.SnapshotTo(ctx, rollbackDB); err != nil {
		rollbackSwaps()
		return RestoreResult{}, fmt.Errorf("保存当前数据库回滚快照失败: %w", err)
	}
	if err := m.opts.Store.RestoreFrom(ctx, stagedDB); err != nil {
		m.log.Error("恢复数据库失败，正在回滚", "err", err)
		rollbackSwaps()
		rbCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if rbErr := m.opts.Store.RestoreFrom(rbCtx, rollbackDB); rbErr != nil {
			m.log.Error("回滚数据库失败", "err", rbErr)
		} else {
			m.log.Info("数据库已回滚到恢复前状态")
		}
		return RestoreResult{}, fmt.Errorf("恢复数据库失败: %w", err)
	}

	for _, sw := range swaps {
		if err := sw.commit(); err != nil {
			m.log.Warn("清理恢复旧文件失败", "target", sw.target, "err", err)
		}
	}
	m.log.Info("备份恢复完成", "source", source, "pre_restore_backup", pre.Name, "files", ex.files)
	return RestoreResult{
		RestoredAt:       m.now(),
		Source:           source,
		PreRestoreBackup: pre.Name,
		Files:            ex.files,
		DatabaseBytes:    dbInfo.Size(),
		RestartRequired:  true,
		Message:          "恢复完成。请重启 peanuts 服务，使配置、通道、扩展与人格等状态完全生效。",
	}, nil
}

type extraction struct {
	manifest    Manifest
	hasDB       bool
	hasConfig   bool
	hasPersona  bool
	hasStickers bool
	files       int
}

func extractArchive(ctx context.Context, zipPath, extractDir string, maxBytes int64, maxFiles int) (extraction, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return extraction{}, fmt.Errorf("%w: 无法打开备份压缩包: %v", ErrInvalidArchive, err)
	}
	defer zr.Close()

	remaining := maxBytes
	seen := make(map[string]struct{}, len(zr.File))
	var ex extraction
	hasManifest := false
	entryCount := 0
	for _, f := range zr.File {
		if err := ctx.Err(); err != nil {
			return extraction{}, err
		}
		entryCount++
		if entryCount > maxFiles {
			return extraction{}, fmt.Errorf("%w: 备份内条目数量超过上限 %d", ErrTooLarge, maxFiles)
		}
		name, isDir, ok := cleanArchiveName(f.Name)
		if !ok {
			return extraction{}, fmt.Errorf("%w: 非法条目路径 %q", ErrInvalidArchive, f.Name)
		}
		mode := f.FileInfo().Mode()
		if mode&os.ModeSymlink != 0 {
			return extraction{}, fmt.Errorf("%w: 不允许符号链接条目 %q", ErrInvalidArchive, f.Name)
		}
		if !isDir && mode&(os.ModeDevice|os.ModeNamedPipe|os.ModeSocket|os.ModeCharDevice) != 0 {
			return extraction{}, fmt.Errorf("%w: 不支持的条目类型 %q", ErrInvalidArchive, f.Name)
		}
		key := strings.ToLower(name)
		if _, dup := seen[key]; dup {
			return extraction{}, fmt.Errorf("%w: 重复条目 %q", ErrInvalidArchive, f.Name)
		}
		seen[key] = struct{}{}

		dst, err := safeJoin(extractDir, name)
		if err != nil {
			return extraction{}, err
		}
		if isDir {
			switch {
			case name == "persona" || strings.HasPrefix(name, personaPrefix):
				ex.hasPersona = true
			case name == "stickers" || strings.HasPrefix(name, stickersPrefix):
				ex.hasStickers = true
			default:
				return extraction{}, fmt.Errorf("%w: 不允许的条目 %q", ErrInvalidArchive, f.Name)
			}
			if err := os.MkdirAll(dst, 0o755); err != nil {
				return extraction{}, fmt.Errorf("解压备份目录失败: %w", err)
			}
			continue
		}

		switch {
		case name == manifestName:
			man, n, err := readManifestEntry(ctx, f, remaining)
			if err != nil {
				return extraction{}, err
			}
			remaining -= n
			ex.manifest = man
			hasManifest = true
		case name == databaseName:
			ex.hasDB = true
			n, err := extractZipFile(ctx, f, dst, remaining)
			if err != nil {
				return extraction{}, err
			}
			remaining -= n
			ex.files++
		case name == configName:
			ex.hasConfig = true
			n, err := extractZipFile(ctx, f, dst, remaining)
			if err != nil {
				return extraction{}, err
			}
			remaining -= n
			ex.files++
		case strings.HasPrefix(name, personaPrefix):
			ex.hasPersona = true
			n, err := extractZipFile(ctx, f, dst, remaining)
			if err != nil {
				return extraction{}, err
			}
			remaining -= n
			ex.files++
		case strings.HasPrefix(name, stickersPrefix):
			ex.hasStickers = true
			n, err := extractZipFile(ctx, f, dst, remaining)
			if err != nil {
				return extraction{}, err
			}
			remaining -= n
			ex.files++
		default:
			return extraction{}, fmt.Errorf("%w: 不允许的条目 %q", ErrInvalidArchive, f.Name)
		}
	}
	if !hasManifest {
		return extraction{}, fmt.Errorf("%w: 备份中缺少清单文件 %s", ErrInvalidArchive, manifestName)
	}
	if !ex.hasDB {
		return extraction{}, fmt.Errorf("%w: 备份中缺少数据库文件 %s", ErrInvalidArchive, databaseName)
	}
	return ex, nil
}

func readManifestEntry(ctx context.Context, f *zip.File, remaining int64) (Manifest, int64, error) {
	if f.UncompressedSize64 > uint64(defaultMaxManifestBytes) {
		return Manifest{}, 0, fmt.Errorf("%w: 备份清单过大", ErrInvalidArchive)
	}
	if f.UncompressedSize64 > uint64(remaining) {
		return Manifest{}, 0, fmt.Errorf("%w: 解压后总大小超过上限", ErrTooLarge)
	}
	rc, err := f.Open()
	if err != nil {
		return Manifest{}, 0, fmt.Errorf("%w: 无法读取备份清单: %v", ErrInvalidArchive, err)
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, defaultMaxManifestBytes+1))
	if err != nil {
		return Manifest{}, 0, fmt.Errorf("%w: 读取备份清单失败: %v", ErrInvalidArchive, err)
	}
	if err := ctx.Err(); err != nil {
		return Manifest{}, 0, err
	}
	if len(data) > defaultMaxManifestBytes {
		return Manifest{}, 0, fmt.Errorf("%w: 备份清单过大", ErrInvalidArchive)
	}
	if int64(len(data)) > remaining {
		return Manifest{}, 0, fmt.Errorf("%w: 解压后总大小超过上限", ErrTooLarge)
	}
	var man Manifest
	if err := json.Unmarshal(data, &man); err != nil {
		return Manifest{}, 0, fmt.Errorf("%w: 备份清单格式错误: %v", ErrInvalidArchive, err)
	}
	if err := validateManifest(&man); err != nil {
		return Manifest{}, 0, err
	}
	return man, int64(len(data)), nil
}

func extractZipFile(ctx context.Context, f *zip.File, dst string, remaining int64) (int64, error) {
	if f.UncompressedSize64 > uint64(remaining) {
		return 0, fmt.Errorf("%w: 解压后总大小超过上限", ErrTooLarge)
	}
	rc, err := f.Open()
	if err != nil {
		return 0, fmt.Errorf("%w: 无法读取压缩包条目 %s: %v", ErrInvalidArchive, f.Name, err)
	}
	defer rc.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, fmt.Errorf("创建解压目录失败: %w", err)
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, fmt.Errorf("写入解压文件失败: %w", err)
	}
	buf := make([]byte, 64*1024)
	var written int64
	for {
		if err := ctx.Err(); err != nil {
			_ = out.Close()
			return written, err
		}
		n, rerr := rc.Read(buf)
		if n > 0 {
			if written+int64(n) > remaining {
				_ = out.Close()
				return written, fmt.Errorf("%w: 解压后总大小超过上限", ErrTooLarge)
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				_ = out.Close()
				return written, fmt.Errorf("写入解压文件失败: %w", werr)
			}
			written += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = out.Close()
			return written, fmt.Errorf("%w: 压缩包条目损坏: %v", ErrInvalidArchive, rerr)
		}
	}
	if err := out.Chmod(0o600); err != nil {
		_ = out.Close()
		return written, err
	}
	if err := out.Close(); err != nil {
		return written, err
	}
	return written, nil
}

func cleanArchiveName(raw string) (string, bool, bool) {
	if raw == "" || !utf8.ValidString(raw) {
		return "", false, false
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || r == '\\' || r == ':' {
			return "", false, false
		}
	}
	if strings.HasPrefix(raw, "/") {
		return "", false, false
	}
	isDir := strings.HasSuffix(raw, "/")
	base := raw
	if isDir {
		base = strings.TrimSuffix(raw, "/")
	}
	if base == "" {
		return "", false, false
	}
	cleaned := path.Clean(base)
	if cleaned != base {
		return "", false, false
	}
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false, false
	}
	for _, seg := range strings.Split(cleaned, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false, false
		}
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return "", false, false
		}
		if reservedDeviceName(seg) {
			return "", false, false
		}
	}
	return cleaned, isDir, true
}

func reservedDeviceName(seg string) bool {
	base := seg
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	up := strings.ToUpper(base)
	switch up {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(up) == 4 && (strings.HasPrefix(up, "COM") || strings.HasPrefix(up, "LPT")) && up[3] >= '1' && up[3] <= '9' {
		return true
	}
	return false
}

func safeJoin(root, name string) (string, error) {
	dst := filepath.Join(root, filepath.FromSlash(name))
	rel, err := filepath.Rel(root, dst)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("%w: 非法条目路径 %q", ErrInvalidArchive, name)
	}
	return dst, nil
}

type swapState struct {
	target string
	old    string
	dir    bool
}

func (s *swapState) rollback() error {
	if s.dir {
		if err := os.RemoveAll(s.target); err != nil {
			return err
		}
	} else if err := os.Remove(s.target); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if s.old != "" {
		return os.Rename(s.old, s.target)
	}
	return nil
}

func (s *swapState) commit() error {
	if s.old == "" {
		return nil
	}
	return os.RemoveAll(s.old)
}

func applyDirSwap(ctx context.Context, srcDir, target string) (*swapState, error) {
	fi, err := os.Stat(srcDir)
	if err != nil {
		return nil, err
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("%s 不是目录", srcDir)
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}
	newDir, err := os.MkdirTemp(parent, ".restore-new-*")
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(newDir, 0o755)
	if err := copyTree(ctx, srcDir, newDir); err != nil {
		_ = os.RemoveAll(newDir)
		return nil, err
	}
	oldPath, err := reservePath(parent, ".restore-old-*")
	if err != nil {
		_ = os.RemoveAll(newDir)
		return nil, err
	}
	moved := false
	if _, err := os.Lstat(target); err == nil {
		if err := os.Rename(target, oldPath); err != nil {
			_ = os.RemoveAll(newDir)
			return nil, err
		}
		moved = true
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = os.RemoveAll(newDir)
		return nil, err
	}
	if err := os.Rename(newDir, target); err != nil {
		if moved {
			_ = os.Rename(oldPath, target)
		}
		_ = os.RemoveAll(newDir)
		return nil, err
	}
	s := &swapState{target: target, dir: true}
	if moved {
		s.old = oldPath
	}
	return s, nil
}

func applyFileSwap(ctx context.Context, srcFile, target string) (*swapState, error) {
	fi, err := os.Stat(srcFile)
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s 不是常规文件", srcFile)
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(parent, ".restore-new-*.tmp")
	if err != nil {
		return nil, err
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	in, err := os.Open(srcFile)
	if err != nil {
		cleanupTmp()
		return nil, err
	}
	_, cpErr := copyWithContext(ctx, tmp, in)
	_ = in.Close()
	if cpErr != nil {
		cleanupTmp()
		return nil, cpErr
	}
	if err := tmp.Chmod(0o644); err != nil {
		cleanupTmp()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return nil, err
	}
	oldPath, err := reservePath(parent, ".restore-old-*")
	if err != nil {
		_ = os.Remove(tmpPath)
		return nil, err
	}
	moved := false
	if _, err := os.Lstat(target); err == nil {
		if err := os.Rename(target, oldPath); err != nil {
			_ = os.Remove(tmpPath)
			return nil, err
		}
		moved = true
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(tmpPath)
		return nil, err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		if moved {
			_ = os.Rename(oldPath, target)
		}
		_ = os.Remove(tmpPath)
		return nil, err
	}
	s := &swapState{target: target, dir: false}
	if moved {
		s.old = oldPath
	}
	return s, nil
}

func reservePath(dir, pattern string) (string, error) {
	f, err := os.CreateTemp(dir, pattern)
	if err != nil {
		return "", err
	}
	name := f.Name()
	if err := f.Close(); err != nil {
		_ = os.Remove(name)
		return "", err
	}
	if err := os.Remove(name); err != nil {
		return "", err
	}
	return name, nil
}

func copyTree(ctx context.Context, srcRoot, dstRoot string) error {
	return filepath.WalkDir(srcRoot, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("暂存目录包含符号链接: %s", p)
		}
		rel, err := filepath.Rel(srcRoot, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		dst := filepath.Join(dstRoot, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("暂存目录包含非常规文件: %s", p)
		}
		return copyFile(ctx, p, dst)
	})
}

func copyFile(ctx context.Context, src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := copyWithContext(ctx, out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Chmod(0o644); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}
