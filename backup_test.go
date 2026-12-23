package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func uk(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, ukTime)
	if err != nil {
		panic(err)
	}
	return t
}

func TestBackupTimes(t *testing.T) {
	for _, c := range []struct {
		now, every string
		step       int
		want       string // UTC
	}{
		{"2026-12-23 02:59", "daily", 0, "2026-12-22T03:00:00"},
		{"2026-12-23 03:00", "daily", 0, "2026-12-23T03:00:00"},
		{"2026-12-23 03:00", "daily", 1, "2026-12-24T03:00:00"},
		{"2026-07-01 12:00", "daily", 0, "2026-07-01T02:00:00"}, // summer time
		{"2026-03-28 12:00", "daily", 1, "2026-03-29T02:00:00"}, // the night the clocks change
		{"2026-12-23 12:00", "weekly", 0, "2026-12-20T03:00:00"},
		{"2026-12-20 02:00", "weekly", 0, "2026-12-13T03:00:00"},
		{"2026-12-20 02:00", "weekly", 1, "2026-12-20T03:00:00"},
		{"2027-01-01 09:00", "weekly", 1, "2027-01-03T03:00:00"},
	} {
		if got := lastSlot(uk(c.now), c.every, 3, c.step).UTC().Format(stamp); got != c.want {
			t.Errorf("%s %s step %d: got %s, want %s", c.now, c.every, c.step, got, c.want)
		}
	}
}

func fakeBackups(t *testing.T, dir string, n int) {
	t.Helper()
	for i := range n {
		name := time.Date(2025, 1, 1+i, 3, 0, 0, 0, time.UTC).Format("letterbox-backup-20060102-150405.zip")
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestScheduledBackup(t *testing.T) {
	h := setup(t)
	t.Setenv("UKDOCS_BACKUP_COPY_DIR", "")
	day := time.Now()
	next := func() { day = day.Add(24 * time.Hour) }

	scheduledBackup(day)
	if len(backupFiles()) != 0 {
		t.Fatal("backed up an empty library")
	}
	upload(h, "a.txt", "A letter worth keeping")
	scheduledBackup(day)
	if len(backupFiles()) != 0 {
		t.Fatal("made a second backup in the same slot")
	}
	next()
	scheduledBackup(day)
	first := backupFiles()
	if len(first) != 1 || safeBackup(DB) != "" {
		t.Fatal("no backup, or one on the same disk counted as safe", first)
	}
	fakeBackups(t, sub("backups"), 6)
	next()
	if err := setSetting(DB, "some_setting", "x"); err != nil {
		t.Fatal(err)
	}
	send(h, "GET", "/api/meta", nil)
	scheduledBackup(day)
	if len(backupFiles()) != 7 {
		t.Fatal("backed up again though nothing changed", backupFiles())
	}
	time.Sleep(1100 * time.Millisecond) // names go by the second
	mine := filepath.Join(sub("backups"), "holiday-photos.zip")
	if err := os.WriteFile(mine, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	send(h, "PATCH", "/api/documents/1", map[string]any{"notes": "changed"})
	next()
	scheduledBackup(day)
	if n := len(backupFiles()); n != 8 || !fileExists(first[0]) || !fileExists(mine) {
		t.Fatal("wrong backups kept", backupFiles())
	}
	if fileExists(filepath.Join(sub("backups"), "letterbox-backup-20250101-030000.zip")) {
		t.Fatal("oldest backup not removed")
	}

	send(h, "PUT", "/api/backup/schedule", map[string]any{"every": "off"})
	send(h, "PATCH", "/api/documents/1", map[string]any{"notes": "changed again"})
	was := getSetting(DB, "last_backup")
	next()
	scheduledBackup(day)
	if getSetting(DB, "last_backup") != was {
		t.Fatal("ran while switched off")
	}
}

func TestBackupFailureIsShownAndRetried(t *testing.T) {
	h := setup(t)
	t.Setenv("UKDOCS_BACKUP_COPY_DIR", "")
	upload(h, "a.txt", "A letter worth keeping")
	real := freeSpace
	defer func() { freeSpace = real }()
	freeSpace = func(string) (int64, error) { return 1 << 20, nil }
	now := time.Now()
	scheduledBackup(now)
	_, m := call(h, "GET", "/api/meta", nil)
	if e, _ := m["backup"].(map[string]any)["error"].(string); !strings.Contains(e, "not enough free space") {
		t.Fatal("failure not shown", m["backup"])
	}
	scheduledBackup(now.Add(61 * time.Minute))
	var logged int
	_ = DB.QueryRow("select count(*) from events where action='backup failed'").Scan(&logged)
	if logged != 1 {
		t.Fatalf("logged %d times", logged)
	}
	freeSpace = real
	scheduledBackup(now.Add(90 * time.Minute))
	if len(backupFiles()) != 0 {
		t.Fatal("did not wait an hour")
	}
	scheduledBackup(now.Add(130 * time.Minute))
	if len(backupFiles()) != 1 || getSetting(DB, "backup_error") != "" {
		t.Fatal("did not recover", getSetting(DB, "backup_error"))
	}
}

func TestSecondCopy(t *testing.T) {
	h := setup(t)
	cd := filepath.Join(t.TempDir(), "nas")
	t.Setenv("UKDOCS_BACKUP_COPY_DIR", cd)
	t.Setenv("UKDOCS_BACKUP_COPY_KEEP", "3")
	upload(h, "a.txt", "A letter worth keeping")
	if err := os.MkdirAll(cd, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeBackups(t, cd, 5)
	now := time.Now()
	scheduledBackup(now)
	name := getSetting(DB, "backup_name")
	ents, _ := os.ReadDir(cd)
	if len(ents) != 3 || !fileExists(filepath.Join(cd, name)) {
		t.Fatal("copy missing or old ones not tidied", ents)
	}
	if safeBackup(DB) != "" || copyState() != "same" {
		t.Fatal("a copy on the same disk counted as safe")
	}
	// a lost copy is replaced without making another backup
	if err := os.Remove(filepath.Join(cd, name)); err != nil {
		t.Fatal(err)
	}
	now = now.Add(24 * time.Hour)
	scheduledBackup(now)
	if !fileExists(filepath.Join(cd, name)) || len(backupFiles()) != 1 {
		t.Fatal("copy not replaced")
	}
	// the drive used to be a different disk and now is not: it has been unplugged
	_ = setSetting(DB, "backup_copy_disk", cd)
	if err := os.RemoveAll(cd); err != nil {
		t.Fatal(err)
	}
	b, err := makeBackup()
	if err != nil || !strings.Contains(b.CopyErr, "not connected") || fileExists(cd) || copyState() != "missing" {
		t.Fatal("missing drive not noticed", b, err)
	}
}

func TestScheduleSettings(t *testing.T) {
	anon, alex, sam := household(t)
	for who, h := range map[int]func() int{
		403: func() int {
			return send(sam, "PUT", "/api/backup/schedule", map[string]any{"every": "off", "hour": 1}).Code
		},
		401: func() int { return send(anon, "GET", "/api/backup", nil).Code },
		200: func() int {
			return send(alex, "PUT", "/api/backup/schedule", map[string]any{"every": "weekly", "hour": 22}).Code
		},
	} {
		if got := h(); got != who {
			t.Errorf("got %d, want %d", got, who)
		}
	}
	for _, bad := range []map[string]any{{"every": "hourly", "hour": 1}, {"every": "daily", "hour": 24}, {"every": "daily", "hour": -1}, {}} {
		if c := send(alex, "PUT", "/api/backup/schedule", bad).Code; c != 422 {
			t.Errorf("%v: %d", bad, c)
		}
	}
	if e, hr := backupSchedule(); e != "weekly" || hr != 22 {
		t.Error(e, hr)
	}
	if b := send(sam, "GET", "/api/meta", nil).Body.String(); !strings.Contains(b, `"backup":null`) {
		t.Error("a member can see backup details")
	}
}
