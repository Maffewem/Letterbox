package main

// Backups: making one, copying it to another disk, tidying old ones, and doing it all on a schedule.

import (
	"archive/zip"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata" // the container has no time zone files
)

// ---------------------------------------------------------------- backup
type BackupInfo struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Created  string `json:"created"`
	CopiedTo any    `json:"copied_to"`
	CopyErr  string `json:"copy_error,omitempty"` // the backup itself is fine, the second copy is not
}

// A backup on the same disk as the originals is lost with them, so it does not make paper safe to
// shred. These track the newest backup that is known to be somewhere else: copied to another disk,
// downloaded in full, or uploaded to the cloud.
func markSafeBackup(created string) {
	if created > getSetting(DB, "last_safe_backup") {
		_ = setSetting(DB, "last_safe_backup", created)
	}
}

func safeBackup(q Q) string {
	safe := getSetting(q, "last_safe_backup")
	last, done := lastBackup(q), getSetting(q, "last_backup_done")
	if copyInCloud() && done != "" && cloudLastOK() > done && last > safe {
		safe = last
	}
	return safe
}

// backupTime is when the backup with this file name was started.
func backupTime(name string) string {
	m := backupNameRe.FindStringSubmatch(name)
	if m == nil {
		return ""
	}
	t, err := time.Parse("20060102-150405", m[1])
	if err != nil {
		return ""
	}
	return t.Format("2006-01-02T15:04:05")
}

var backupNameRe = regexp.MustCompile(`-backup-(\d{8}-\d{6})\.zip`)

func otherDisk(a, b string) bool {
	sa, e1 := os.Stat(a)
	sb, e2 := os.Stat(b)
	if e1 != nil || e2 != nil {
		return false
	}
	x, ok1 := sa.Sys().(*syscall.Stat_t)
	y, ok2 := sb.Sys().(*syscall.Stat_t)
	return ok1 && ok2 && x.Dev != y.Dev
}

func backupFiles() []string {
	plain, _ := filepath.Glob(filepath.Join(sub("backups"), "*.zip"))
	sealed, _ := filepath.Glob(filepath.Join(sub("backups"), "*.zip"+encSuffix))
	return append(plain, sealed...)
}

var backupMu sync.Mutex // one at a time: pressing the button during a scheduled backup waits for it

func makeBackup() (BackupInfo, error) {
	backupMu.Lock()
	defer backupMu.Unlock()
	return makeBackupLocked()
}

func makeBackupLocked() (BackupInfo, error) {
	started, mark := nowStr(), libraryPrint() // taken first: a change made during the backup shows up next time
	outDir := sub("backups")
	if err := roomFor(outDir, librarySize()); err != nil {
		return BackupInfo{}, err
	}
	// Times are kept to the second, and a document counts as backed up if it was added by the backup's time.
	// So let that second finish first: nothing can be added within it and be missed by the snapshot below.
	at := time.Now()
	time.Sleep(time.Until(at.Truncate(time.Second).Add(time.Second)))
	name := fmt.Sprintf("letterbox-backup-%s.zip", at.UTC().Format("20060102-150405"))
	if encOn() {
		name += encSuffix
	}
	target := filepath.Join(outDir, name)

	snapDir, err := os.MkdirTemp("", "snap")
	if err != nil {
		return BackupInfo{}, err
	}
	defer os.RemoveAll(snapDir)
	snap := filepath.Join(snapDir, "ukdocs.sqlite3")
	if _, err := DB.Exec("vacuum into ?", snap); err != nil { // consistent snapshot, safe while the app runs
		return BackupInfo{}, err
	}
	part := strings.TrimSuffix(strings.TrimSuffix(target, encSuffix), ".zip") + ".part"
	zf, err := os.Create(part)
	if err != nil {
		return BackupInfo{}, err
	}
	defer os.Remove(part)
	defer zf.Close()
	var sink io.WriteCloser = zf
	if encOn() { // the whole zip is encrypted, database included
		if sink, err = newEncWriter(zf); err != nil {
			return BackupInfo{}, err
		}
	}
	zw := zip.NewWriter(sink)
	add := func(path, nameInZip string, deflate bool) error {
		m := zip.Store
		if deflate {
			m = zip.Deflate
		}
		f, err := openStored(path)
		if err != nil {
			return err
		}
		defer f.Close()
		w, err := zw.CreateHeader(&zip.FileHeader{Name: nameInZip, Method: m})
		if err != nil {
			return err
		}
		_, err = io.Copy(w, f)
		return err
	}
	if err := add(snap, "ukdocs.sqlite3", true); err != nil {
		return BackupInfo{}, err
	}
	root := dataDir()
	if err := filepath.Walk(filepath.Join(root, "originals"), func(p string, info os.FileInfo, err error) error {
		if os.IsNotExist(err) { // deleted while we were working
			return nil
		}
		if err != nil {
			return err
		}
		if info.IsDir() || strings.HasSuffix(p, ".sealing") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		ext := strings.ToLower(filepath.Ext(p)) // PDFs/JPEGs are already compressed: store, don't burn CPU
		err = add(p, filepath.ToSlash(rel), ext == ".txt" || ext == ".tif" || ext == ".tiff" || ext == ".bmp")
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}); err != nil { // paper is shredded on the strength of this: an incomplete backup is not a backup
		return BackupInfo{}, err
	}
	if err := zw.Close(); err != nil {
		return BackupInfo{}, err
	}
	if encOn() {
		if err := sink.Close(); err != nil {
			return BackupInfo{}, err
		}
	}
	if err := zf.Close(); err != nil {
		return BackupInfo{}, err
	}
	if encOn() { // prove it opens again before relying on it
		f, err := openStored(part)
		if err != nil {
			return BackupInfo{}, err
		}
		_, err = io.Copy(io.Discard, f)
		f.Close()
		if err != nil {
			return BackupInfo{}, err
		}
	}
	if err := os.Rename(part, target); err != nil { // atomic: never leave a half-written .zip that looks valid
		return BackupInfo{}, err
	}
	pruneBackups(outDir, backupKeep())
	st, err := os.Stat(target)
	if err != nil {
		return BackupInfo{}, err
	}
	for k, v := range map[string]string{"last_backup": started, "last_backup_done": nowStr(), "backup_name": name, "backup_print": mark} {
		if err := setSetting(DB, k, v); err != nil {
			return BackupInfo{}, err
		}
	}
	info := BackupInfo{Name: name, Size: st.Size(), Created: started}
	detail := fmt.Sprintf("%d bytes", st.Size())
	dst, err := copyBackup(name)
	if err != nil {
		info.CopyErr = "The backup was made on the server, but not copied elsewhere: " + err.Error()
		detail += "; second copy failed: " + err.Error()
	} else if dst != "" {
		info.CopiedTo = dst
		detail += "; copied to " + dst
	}
	_ = setSetting(DB, "backup_error", info.CopyErr)
	logEventBy(DB, defaultOwner(DB), name, "backup", detail)
	kickCloud()
	return info, nil
}

// ownBackupRe matches only names this program gives its backups, so tidying never removes anything else.
var ownBackupRe = regexp.MustCompile(`^(letterbox|ukdocs)-backup-\d{8}-\d{6}\.zip(` + regexp.QuoteMeta(encSuffix) + `)?$`)

// pruneBackups keeps the newest few. It runs only after a new one is safely written.
func pruneBackups(dir string, keep int) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var names []string
	for _, e := range ents {
		if e.Type().IsRegular() && ownBackupRe.MatchString(e.Name()) {
			names = append(names, e.Name())
		}
	}
	sort.Slice(names, func(i, j int) bool { return backupTime(names[i]) > backupTime(names[j]) })
	for _, n := range names[min(keep, len(names)):] {
		_ = os.Remove(filepath.Join(dir, n))
	}
}

// ---------------------------------------------------------------- the second copy

// onOtherDisk reports whether dir is, or would be created, on a different disk from the documents.
func onOtherDisk(dir string) bool {
	for !fileExists(dir) && filepath.Dir(dir) != dir {
		dir = filepath.Dir(dir)
	}
	return otherDisk(dataDir(), dir)
}

// copyBackup puts the named backup in UKDOCS_BACKUP_COPY_DIR and reads it back. "" means none is set up.
func copyBackup(name string) (string, error) {
	cd := backupCopyDir()
	if cd == "" {
		return "", nil
	}
	elsewhere := onOtherDisk(cd)
	if !elsewhere && getSetting(DB, "backup_copy_disk") == cd { // unplugged: writing here would only fill the server's own disk
		return "", fmt.Errorf("the drive at %s is not connected", cd)
	}
	if err := os.MkdirAll(cd, 0o755); err != nil {
		return "", err
	}
	src := filepath.Join(sub("backups"), name)
	st, err := os.Stat(src)
	if err != nil {
		return "", err
	}
	if err := roomFor(cd, st.Size()); err != nil {
		return "", err
	}
	dst, part := filepath.Join(cd, name), filepath.Join(cd, "."+name+".part")
	defer os.Remove(part)
	if err := copyFile(src, part); err != nil {
		return "", err
	}
	a, err := fileSum(src)
	if err != nil {
		return "", err
	}
	if b, err := fileSum(part); err != nil || a != b {
		return "", fmt.Errorf("the copy in %s does not match the original", cd)
	}
	if err := os.Rename(part, dst); err != nil {
		return "", err
	}
	pruneBackups(cd, backupCopyKeep())
	if elsewhere {
		_ = setSetting(DB, "backup_copy_disk", cd)
		markSafeBackup(backupTime(name))
	}
	return dst, nil
}

func fileSum(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return string(h.Sum(nil)), err
}

// copyState says where backups go without anyone doing anything: "disk" or "cloud" are away from the
// server's disk; "same", "missing" and "" are not.
func copyState() string {
	cd := backupCopyDir()
	switch {
	case cd == "":
		return ""
	case copyInCloud():
		return "cloud"
	case onOtherDisk(cd):
		return "disk"
	case getSetting(DB, "backup_copy_disk") == cd:
		return "missing"
	}
	return "same"
}

// copyInCloud: the backup folder is inside what the rclone sidecar uploads.
func copyInCloud() bool {
	cd, m := backupCopyDir(), mirrorDir()
	if cd == "" || m == "" || cloudStatusFile() == "" {
		return false
	}
	rel, err := filepath.Rel(m, cd)
	return err == nil && !strings.HasPrefix(rel, "..")
}

// ---------------------------------------------------------------- room and changes

var freeSpace = func(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(uint64(st.Bavail) * uint64(st.Bsize)), nil
}

// roomFor refuses a backup that would fill the disk, which would stop the library itself from saving.
func roomFor(dir string, need int64) error {
	free, err := freeSpace(dir)
	if err != nil { // cannot tell: try, and let the write fail if it must
		return nil
	}
	if need += 100 << 20; free < need {
		return fmt.Errorf("not enough free space in %s: needs about %d MB, has %d MB", dir, need>>20, free>>20)
	}
	return nil
}

func dirSize(dir string) (n int64) {
	_ = filepath.Walk(dir, func(_ string, i os.FileInfo, err error) error {
		if err == nil && !i.IsDir() {
			n += i.Size()
		}
		return nil
	})
	return n
}

func librarySize() int64 { // the database counts twice: a snapshot of it is made first
	n := dirSize(filepath.Join(dataDir(), "originals"))
	for _, s := range []string{"", "-wal"} {
		if st, err := os.Stat(dbPath() + s); err == nil {
			n += 2 * st.Size()
		}
	}
	return n
}

// libraryPrint changes whenever anything worth backing up does. Logs, sign-ins and this file's own
// bookkeeping are left out, or every day would look different. "" means it could not be worked out.
func libraryPrint() string {
	h := sha256.New()
	fmt.Fprintln(h, encOn())
	var tables []string
	rows, err := DB.Query("select name from sqlite_master where type='table' and name not like 'docs_fts%' and name not like 'sqlite_%' and name not in ('settings','events','sessions','signins') order by name")
	if err != nil {
		return ""
	}
	for rows.Next() {
		var n string
		if rows.Scan(&n) == nil {
			tables = append(tables, n)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return ""
	}
	for _, t := range tables {
		rows, err := DB.Query(`select * from "` + t + `" order by rowid`)
		if err != nil {
			return ""
		}
		cols, _ := rows.Columns()
		vals, ptrs := make([]any, len(cols)), make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err = rows.Scan(ptrs...); err != nil {
				break
			}
			for i, c := range cols {
				if c != "totp_last" && c != "totp_pending" { // change on sign-in
					fmt.Fprintf(h, "%s.%s=%T:%q;", t, c, vals[i], fmt.Sprint(vals[i]))
				}
			}
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return ""
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

// ---------------------------------------------------------------- schedule

var ukTime = func() *time.Location {
	l, err := time.LoadLocation("Europe/London")
	if err != nil {
		return time.UTC
	}
	return l
}()

const stamp = "2006-01-02T15:04:05"

func backupSchedule() (every string, hour int) {
	if every = getSetting(DB, "backup_every"); every == "" {
		every = "daily"
	}
	hour, err := strconv.Atoi(getSetting(DB, "backup_hour"))
	if err != nil {
		hour = 3
	}
	return every, hour
}

// lastSlot is the most recent time a backup was due; weekly ones are due on Sunday. step 1 gives the next.
func lastSlot(now time.Time, every string, hour, step int) time.Time {
	n := now.In(ukTime)
	days := 1
	d := time.Date(n.Year(), n.Month(), n.Day(), hour, 0, 0, 0, ukTime)
	if every == "weekly" {
		days = 7
		d = time.Date(n.Year(), n.Month(), n.Day()-int(n.Weekday()), hour, 0, 0, 0, ukTime)
	}
	if d.After(n) {
		step--
	}
	return time.Date(d.Year(), d.Month(), d.Day()+step*days, hour, 0, 0, 0, ukTime)
}

// scheduledBackup makes the backup that is due, if any. One missed while the server was off is made when
// it is back. After a failure it tries again every hour.
func scheduledBackup(now time.Time) {
	every, hour := backupSchedule()
	if every == "off" {
		return
	}
	at := now.UTC().Format(stamp)
	slot := lastSlot(now, every, hour, 0).UTC().Format(stamp)
	if done := getSetting(DB, "backup_slot"); done >= slot && done <= at { // later than now: the clock was wrong
		return
	}
	if retry := getSetting(DB, "backup_retry"); at < retry && retry <= now.Add(time.Hour).UTC().Format(stamp) {
		return
	}
	if err := autoBackup(); err != nil {
		if msg := err.Error(); msg != getSetting(DB, "backup_error") || getSetting(DB, "backup_failed_slot") != slot { // once, not every hour
			logEventBy(DB, defaultOwner(DB), "Scheduled backup", "backup failed", msg)
			_ = setSetting(DB, "backup_error", msg)
			_ = setSetting(DB, "backup_failed_slot", slot)
		}
		log.Printf("scheduled backup failed, will try again in an hour: %v", err)
		_ = setSetting(DB, "backup_retry", now.Add(time.Hour).UTC().Format(stamp))
		return
	}
	_ = setSetting(DB, "backup_error", "")
	_ = setSetting(DB, "backup_retry", "")
	_ = setSetting(DB, "backup_slot", slot)
}

// autoBackup skips the work when nothing has changed, so identical backups don't push out older ones.
func autoBackup() error {
	backupMu.Lock()
	defer backupMu.Unlock()
	var docs int
	if err := DB.QueryRow("select count(*) from documents").Scan(&docs); err != nil {
		return err
	}
	if docs == 0 { // nor should an emptied library push out the ones that still have something in
		return nil
	}
	name := getSetting(DB, "backup_name")
	st, err := os.Stat(filepath.Join(sub("backups"), name))
	if p := libraryPrint(); p == "" || p != getSetting(DB, "backup_print") || name == "" || err != nil {
		b, err := makeBackupLocked()
		if err == nil && b.CopyErr != "" {
			err = errors.New(b.CopyErr)
		}
		return err
	}
	if cd := backupCopyDir(); cd != "" {
		if c, err := os.Stat(filepath.Join(cd, name)); err != nil || c.Size() != st.Size() || copyState() == "missing" {
			if _, err := copyBackup(name); err != nil {
				return errors.New("The backup was made on the server, but not copied elsewhere: " + err.Error())
			}
			_ = setSetting(DB, "last_backup_done", nowStr()) // the cloud upload has to happen after this
		}
	}
	_ = setSetting(DB, "backup_checked", nowStr())
	return nil
}

func startBackupSchedule(stop <-chan struct{}) {
	for _, pat := range []string{"letterbox-backup-*.part"} { // cut off by a restart
		old, _ := filepath.Glob(filepath.Join(sub("backups"), pat))
		for _, p := range old {
			_ = os.Remove(p)
		}
	}
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case now := <-t.C:
				scheduledBackup(now)
			}
		}
	}()
}

// ---------------------------------------------------------------- what the app shows

const remindAfter = 14 * 24 * time.Hour

// backupStatus is asked for by every page, so it never touches the backup drive: a sleeping NAS would hang the app.
func backupStatus() map[string]any {
	every, hour := backupSchedule()
	safe := safeBackup(DB)
	var unsafe int
	_ = DB.QueryRow("select count(*) from documents where added>?", safe).Scan(&unsafe)
	auto := cloudOn() || copyInCloud() || (backupCopyDir() != "" && getSetting(DB, "backup_copy_disk") == backupCopyDir())
	old := safe < time.Now().UTC().Add(-remindAfter).Format(stamp)
	out := map[string]any{"every": every, "hour": hour, "next": nil, "unsafe": unsafe, "cloud": cloudStatus(),
		"error": getSetting(DB, "backup_error"), "remind": !auto && unsafe > 0 && old, "checked": getSetting(DB, "backup_checked")}
	if every != "off" {
		out["next"] = lastSlot(time.Now(), every, hour, 1).UTC().Format(stamp)
	}
	return out
}

func setBackupSchedule(every string, hour int) error {
	if (every != "daily" && every != "weekly" && every != "off") || hour < 0 || hour > 23 {
		return errors.New("Choose daily, weekly or off, and an hour from 0 to 23")
	}
	for k, v := range map[string]string{"backup_every": every, "backup_hour": strconv.Itoa(hour)} {
		if err := setSetting(DB, k, v); err != nil {
			return err
		}
	}
	if getSetting(DB, "backup_error") == "" { // start from the next one, not one already past
		return setSetting(DB, "backup_slot", lastSlot(time.Now(), every, hour, 0).UTC().Format(stamp))
	}
	return nil
}
