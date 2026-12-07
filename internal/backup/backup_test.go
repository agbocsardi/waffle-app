package backup

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func TestRunCreatesBackupWithDBAndVideos(t *testing.T) {
	srcDir := t.TempDir()
	backupDir := t.TempDir()

	dbPath := filepath.Join(srcDir, "waffle.db")
	videosDir := filepath.Join(srcDir, "videos")
	if err := os.MkdirAll(videosDir, 0o755); err != nil {
		t.Fatalf("create videos dir: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open source db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE test (id TEXT PRIMARY KEY); INSERT INTO test VALUES ('hello')`); err != nil {
		t.Fatalf("seed source db: %v", err)
	}
	db.Close()

	videoPath := filepath.Join(videosDir, "clip.mp4")
	if err := os.WriteFile(videoPath, []byte("fake video"), 0o644); err != nil {
		t.Fatalf("write video: %v", err)
	}

	now := time.Date(2026, 6, 13, 10, 0, 0, 0, time.UTC)
	backup, err := Run(Options{
		DBPath:    dbPath,
		VideosDir: videosDir,
		BackupDir: backupDir,
		Retention: 3,
		Timestamp: now,
	})
	if err != nil {
		t.Fatalf("run backup: %v", err)
	}

	if backup.Dir == "" {
		t.Fatal("expected backup dir")
	}
	if backup.CreatedAt != now {
		t.Fatalf("backup time = %v, want %v", backup.CreatedAt, now)
	}

	if _, err := os.Stat(backup.DBPath); err != nil {
		t.Fatalf("backup db missing: %v", err)
	}
	if _, err := os.Stat(backup.VideosDir); err != nil {
		t.Fatalf("backup videos dir missing: %v", err)
	}

	backupVideoPath := filepath.Join(backup.VideosDir, "clip.mp4")
	body, err := os.ReadFile(backupVideoPath)
	if err != nil {
		t.Fatalf("read backup video: %v", err)
	}
	if string(body) != "fake video" {
		t.Fatalf("backup video content = %q, want %q", string(body), "fake video")
	}

	backupDB, err := sql.Open("sqlite", backup.DBPath)
	if err != nil {
		t.Fatalf("open backup db: %v", err)
	}
	defer backupDB.Close()

	var id string
	if err := backupDB.QueryRow(`SELECT id FROM test`).Scan(&id); err != nil {
		t.Fatalf("query backup db: %v", err)
	}
	if id != "hello" {
		t.Fatalf("backup db value = %q, want %q", id, "hello")
	}
}

func TestRunEnforcesRetention(t *testing.T) {
	srcDir := t.TempDir()
	backupDir := t.TempDir()

	dbPath := filepath.Join(srcDir, "waffle.db")
	videosDir := filepath.Join(srcDir, "videos")
	if err := os.MkdirAll(videosDir, 0o755); err != nil {
		t.Fatalf("create videos dir: %v", err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open source db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE test (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatalf("create source db table: %v", err)
	}
	db.Close()

	base := time.Date(2026, 6, 13, 10, 0, 0, 0, time.UTC)
	retention := 2

	for i := 0; i < retention+2; i++ {
		_, err := Run(Options{
			DBPath:    dbPath,
			VideosDir: videosDir,
			BackupDir: backupDir,
			Retention: retention,
			Timestamp: base.Add(time.Duration(i) * time.Hour),
		})
		if err != nil {
			t.Fatalf("run backup %d: %v", i, err)
		}
	}

	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatalf("read backup dir: %v", err)
	}
	if len(entries) != retention {
		t.Fatalf("backup count = %d, want %d", len(entries), retention)
	}
}

func TestRunMissingDB(t *testing.T) {
	backupDir := t.TempDir()
	_, err := Run(Options{
		DBPath:    filepath.Join(t.TempDir(), "missing.db"),
		VideosDir: t.TempDir(),
		BackupDir: backupDir,
		Retention: 3,
		Timestamp: time.Now(),
	})
	if err == nil {
		t.Fatal("expected error for missing db")
	}
}

func TestRunKeepsTwoBackupsFromTheSameSecond(t *testing.T) {
	srcDir := t.TempDir()
	backupDir := t.TempDir()
	dbPath := newSourceDB(t, srcDir)
	videosDir := filepath.Join(srcDir, "videos")
	if err := os.MkdirAll(videosDir, 0o755); err != nil {
		t.Fatalf("create videos dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(videosDir, "clip.mp4"), []byte("fake video"), 0o644); err != nil {
		t.Fatalf("write video: %v", err)
	}

	sameSecond := time.Date(2026, 6, 13, 10, 0, 0, 0, time.UTC)
	first, err := Run(Options{DBPath: dbPath, VideosDir: videosDir, BackupDir: backupDir, Retention: 5, Timestamp: sameSecond})
	if err != nil {
		t.Fatalf("first backup: %v", err)
	}
	second, err := Run(Options{DBPath: dbPath, VideosDir: videosDir, BackupDir: backupDir, Retention: 5, Timestamp: sameSecond})
	if err != nil {
		t.Fatalf("second backup: %v", err)
	}
	if first.Dir == second.Dir {
		t.Fatalf("both runs published to %q", first.Dir)
	}

	for _, backup := range []Backup{first, second} {
		body, err := os.ReadFile(filepath.Join(backup.VideosDir, "clip.mp4"))
		if err != nil {
			t.Fatalf("read %s: %v", backup.VideosDir, err)
		}
		if string(body) != "fake video" {
			t.Fatalf("video in %s = %q", backup.Dir, body)
		}
		if _, err := os.Stat(backup.DBPath); err != nil {
			t.Fatalf("database in %s: %v", backup.Dir, err)
		}
	}

	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatalf("read backup dir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("backup dir holds %d entries, want 2: %v", len(entries), entries)
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "backup_") {
			t.Fatalf("leftover non-backup entry %q", entry.Name())
		}
	}
}

func TestRunSkipsUploadScratchDirectory(t *testing.T) {
	srcDir := t.TempDir()
	backupDir := t.TempDir()
	dbPath := newSourceDB(t, srcDir)

	videosDir := filepath.Join(srcDir, "videos")
	scratch := filepath.Join(videosDir, "atproto-uploads")
	if err := os.MkdirAll(scratch, 0o700); err != nil {
		t.Fatalf("create scratch dir: %v", err)
	}
	for path, body := range map[string]string{
		filepath.Join(videosDir, "clip.mp4"):   "fake video",
		filepath.Join(scratch, "partial.part"): "half an upload",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	backup, err := Run(Options{DBPath: dbPath, VideosDir: videosDir, BackupDir: backupDir, Retention: 1, Timestamp: time.Now()})
	if err != nil {
		t.Fatalf("run backup: %v", err)
	}

	if _, err := os.Stat(filepath.Join(backup.VideosDir, "clip.mp4")); err != nil {
		t.Fatalf("published video missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backup.VideosDir, "atproto-uploads")); !os.IsNotExist(err) {
		t.Fatalf("upload scratch dir was copied (stat err = %v)", err)
	}
}

func TestRunRemovesStagingDirWhenTheBackupFails(t *testing.T) {
	srcDir := t.TempDir()
	backupDir := t.TempDir()
	// A file that is not a database makes the SQLite snapshot fail.
	dbPath := filepath.Join(srcDir, "waffle.db")
	if err := os.WriteFile(dbPath, []byte("not a database"), 0o644); err != nil {
		t.Fatalf("write bogus database: %v", err)
	}

	if _, err := Run(Options{DBPath: dbPath, VideosDir: filepath.Join(srcDir, "videos"), BackupDir: backupDir, Retention: 1, Timestamp: time.Now()}); err == nil {
		t.Fatal("expected the backup to fail")
	}

	entries, err := os.ReadDir(backupDir)
	if err != nil {
		t.Fatalf("read backup dir: %v", err)
	}
	if len(entries) != 0 {
		t.Fatalf("failed backup left %v behind", entries)
	}
}

// newSourceDB creates a source database with one row and returns its path.
func newSourceDB(t *testing.T, dir string) string {
	t.Helper()
	dbPath := filepath.Join(dir, "waffle.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open source db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE test (id TEXT PRIMARY KEY); INSERT INTO test VALUES ('hello')`); err != nil {
		t.Fatalf("seed source db: %v", err)
	}
	db.Close()
	return dbPath
}

func TestRunMissingVideosDir(t *testing.T) {
	srcDir := t.TempDir()
	backupDir := t.TempDir()

	dbPath := filepath.Join(srcDir, "waffle.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open source db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE test (id TEXT PRIMARY KEY)`); err != nil {
		t.Fatalf("create source db table: %v", err)
	}
	db.Close()

	backup, err := Run(Options{
		DBPath:    dbPath,
		VideosDir: filepath.Join(srcDir, "videos"),
		BackupDir: backupDir,
		Retention: 3,
		Timestamp: time.Now(),
	})
	if err != nil {
		t.Fatalf("run backup: %v", err)
	}

	if _, err := os.Stat(backup.VideosDir); err != nil {
		t.Fatalf("backup videos dir missing: %v", err)
	}
}
