package backup

import (
	"database/sql"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Options configures a single backup run.
type Options struct {
	DBPath    string
	VideosDir string
	BackupDir string
	Retention int
	Timestamp time.Time
}

// Backup describes a completed backup.
type Backup struct {
	Dir       string
	DBPath    string
	VideosDir string
	CreatedAt time.Time
}

// Run creates a timestamped backup of the database and videos directory,
// then removes older backups so only Retention copies remain.
func Run(opts Options) (Backup, error) {
	if opts.DBPath == "" {
		return Backup{}, fmt.Errorf("database path is required")
	}
	if opts.BackupDir == "" {
		return Backup{}, fmt.Errorf("backup directory is required")
	}
	if opts.Retention <= 0 {
		opts.Retention = 1
	}
	if opts.Timestamp.IsZero() {
		opts.Timestamp = time.Now()
	}

	if _, err := os.Stat(opts.DBPath); err != nil {
		return Backup{}, fmt.Errorf("source database: %w", err)
	}

	tag := opts.Timestamp.UTC().Format("20060102_150405")
	backupDir := filepath.Join(opts.BackupDir, "backup_"+tag)
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return Backup{}, fmt.Errorf("create backup dir: %w", err)
	}

	dbBackupPath := filepath.Join(backupDir, "waffle.db")
	if err := backupDB(opts.DBPath, dbBackupPath); err != nil {
		_ = os.RemoveAll(backupDir)
		return Backup{}, fmt.Errorf("backup database: %w", err)
	}

	videosBackupDir := filepath.Join(backupDir, "videos")
	if err := os.MkdirAll(videosBackupDir, 0o755); err != nil {
		_ = os.RemoveAll(backupDir)
		return Backup{}, fmt.Errorf("create videos backup dir: %w", err)
	}
	if err := copyDir(opts.VideosDir, videosBackupDir); err != nil {
		_ = os.RemoveAll(backupDir)
		return Backup{}, fmt.Errorf("backup videos: %w", err)
	}

	if err := prune(opts.BackupDir, opts.Retention); err != nil {
		slog.Error("failed to prune old backups", "error", err)
	}

	return Backup{
		Dir:       backupDir,
		DBPath:    dbBackupPath,
		VideosDir: videosBackupDir,
		CreatedAt: opts.Timestamp.UTC(),
	}, nil
}

func backupDB(srcPath, dstPath string) error {
	db, err := sql.Open("sqlite", srcPath)
	if err != nil {
		return fmt.Errorf("open source database: %w", err)
	}
	defer db.Close()

	_, err = db.Exec(`VACUUM INTO ?`, dstPath)
	if err != nil {
		return fmt.Errorf("vacuum into backup: %w", err)
	}
	return nil
}

func copyDir(src, dst string) error {
	entries, err := os.ReadDir(src)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}

	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())

		info, err := entry.Info()
		if err != nil {
			return err
		}

		if entry.IsDir() {
			if err := os.MkdirAll(dstPath, info.Mode().Perm()); err != nil {
				return err
			}
			if err := copyDir(srcPath, dstPath); err != nil {
				return err
			}
			continue
		}

		if err := copyFile(srcPath, dstPath, info.Mode().Perm()); err != nil {
			return err
		}
	}
	return nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

func prune(backupDir string, retention int) error {
	entries, err := os.ReadDir(backupDir)
	if err != nil {
		return err
	}

	var backups []os.DirEntry
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "backup_") {
			backups = append(backups, entry)
		}
	}

	if len(backups) <= retention {
		return nil
	}

	sort.Slice(backups, func(i, j int) bool {
		return backups[i].Name() < backups[j].Name()
	})

	for _, old := range backups[:len(backups)-retention] {
		path := filepath.Join(backupDir, old.Name())
		slog.Info("pruning old backup", "path", path)
		if err := os.RemoveAll(path); err != nil {
			return err
		}
	}
	return nil
}
