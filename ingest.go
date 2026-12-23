package main

import (
	"archive/zip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

var DB *sql.DB // opened once in main()

func nowStr() string { return time.Now().UTC().Format("2006-01-02T15:04:05") }

func logEvent(q Q, docID *int64, title, action, detail string) {
	var id any
	if docID != nil {
		id = *docID
	}
	_, _ = q.Exec(`insert into events(ts,document_id,title,action,detail,owner_id)
		values(?,?,?,?,?,(select owner_id from documents where id=?))`, nowStr(), id, title, action, detail, id)
}

// logEventBy records something that is not about one document, so only the person who did it sees it.
func logEventBy(q Q, uid int64, title, action, detail string) {
	_, _ = q.Exec("insert into events(ts,title,action,detail,owner_id) values(?,?,?,?,?)", nowStr(), title, action, detail, uid)
}

type IngestError struct{ Msg string }

func (e IngestError) Error() string { return e.Msg }

type IngestResult struct {
	ID        int64 `json:"id"`
	Duplicate bool  `json:"duplicate"`
}

func fileSHA(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil { // streamed: constant memory
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// docIDBySHA finds a stored copy of the file that owner is allowed to see.
func docIDBySHA(sha string, owner int64) (int64, bool) {
	var id int64
	if DB.QueryRow("select d.id from documents d where (d.sha256=? or d.sha256 like ?) and "+visibleSQL("d", owner)+" order by d.id limit 1",
		sha, sha+"-u%").Scan(&id) == nil {
		return id, true
	}
	return 0, false
}

// storeKey names this owner's copy. If someone else already holds the same file privately, the new
// copy gets its own name, so neither person can tell and deleting one leaves the other.
func storeKey(sha string, owner int64) string {
	var n int
	if owner != 0 && DB.QueryRow("select count(*) from documents where sha256=?", sha).Scan(&n) == nil && n > 0 {
		return fmt.Sprintf("%s-u%d", sha, owner)
	}
	return sha
}

// ingestFile stores, OCRs, classifies and indexes one file.
func ingestFile(src, originalName, source string) (IngestResult, error) {
	return ingestFileStage(src, originalName, source, 0, nil)
}

// ingestFileStage is ingestFile that reports where it is ("reading", "filing") so uploads can show progress.
// owner 0 means nobody in particular: it goes to the first administrator, if there are accounts.
func ingestFileStage(src, originalName, source string, owner int64, stage func(string)) (IngestResult, error) {
	if owner == 0 {
		owner = defaultOwner(DB)
	}
	at := func(s string) {
		if stage != nil {
			stage(s)
		}
	}
	if originalName == "" {
		originalName = filepath.Base(src)
	}
	ext := strings.ToLower(filepath.Ext(originalName))
	if !supported(ext) {
		return IngestResult{}, IngestError{fmt.Sprintf("Unsupported file type '%s'. Supported: PDF, images (JPG/PNG/TIFF), TXT.", ext)}
	}
	if heicExt[ext] {
		at("preparing")
		tmp, err := os.MkdirTemp(sub("tmp"), "heic")
		if err != nil {
			return IngestResult{}, err
		}
		defer os.RemoveAll(tmp)
		jpg, err := heicToJPEG(src, tmp)
		if err != nil {
			return IngestResult{}, IngestError{"Could not read this HEIC photo: " + err.Error()}
		}
		src, ext = jpg, ".jpg"
		originalName = strings.TrimSuffix(originalName, filepath.Ext(originalName)) + ".jpg"
	}
	st, err := os.Stat(src)
	if err != nil {
		return IngestResult{}, err
	}
	if st.Size() == 0 {
		return IngestResult{}, IngestError{"File is empty."}
	}
	if f, err := openStored(src); err != nil || f.sealed { // could never be opened again, and would stop every backup
		if f != nil {
			f.Close()
		}
		return IngestResult{}, IngestError{"This is an encrypted Letterbox file, not a document."}
	} else {
		f.Close()
	}
	sha, err := fileSHA(src)
	if err != nil {
		return IngestResult{}, err
	}
	if id, ok := docIDBySHA(sha, owner); ok {
		return IngestResult{id, true}, nil
	}
	sha = storeKey(sha, owner)
	rel := filepath.Join("originals", sha[:2], sha+ext)
	dest := filepath.Join(dataDir(), rel)
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return IngestResult{}, err
	}
	if err := copyFile(src, dest); err != nil {
		return IngestResult{}, err
	}
	at("reading")
	thumbRel := filepath.Join("thumbs", sha+".png")
	sub("thumbs")
	thumbDone := make(chan bool, 1) // the thumbnail renders while the text is extracted
	go func() { thumbDone <- makeThumbnail(dest, filepath.Join(dataDir(), thumbRel)) }()
	ex, err := extractQuick(dest) // skim now; the deep-read worker finishes scanned pages later
	okThumb := <-thumbDone
	if err != nil {
		os.Remove(dest)
		os.Remove(filepath.Join(dataDir(), thumbRel))
		return IngestResult{}, IngestError{"Could not read file: " + err.Error()}
	}
	thumb := ""
	if okThumb {
		thumb = thumbRel
	}
	if err := seal(dest); err != nil { // tools have finished with the readable copy
		os.Remove(dest)
		os.Remove(filepath.Join(dataDir(), thumbRel))
		return IngestResult{}, err
	}
	if okThumb {
		if err := seal(filepath.Join(dataDir(), thumbRel)); err != nil {
			os.Remove(filepath.Join(dataDir(), thumbRel))
			thumb = ""
		}
	}
	at("filing")
	a := analyse(ex.Text, originalName, time.Now())
	res, err := insertDoc(a, ex, sha, originalName, ext, rel, thumb, source, owner)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") { // same file ingested concurrently
			if id, ok := docIDBySHA(sha, owner); ok {
				return IngestResult{id, true}, nil
			}
			os.Remove(dest)
		}
		return IngestResult{}, err
	}
	mirrorSafely(res.ID)
	if ex.Partial {
		kickDeep()
	}
	return res, nil
}

func insertDoc(a Analysis, ex Extracted, sha, originalName, ext, rel, thumb, source string, owner int64) (IngestResult, error) {
	var res IngestResult
	err := tx(DB, func(t *sql.Tx) error {
		ev := evaluate(loadRules(t, 0), haystack(a.Title, originalName, ex.Text))
		if a.Correspondent == "" && ev.Correspondent == "" { // a sender you have saved before
			ev.Correspondent = knownSender(t, ex.Text)
		}
		if ev.Correspondent != "" || ev.DocType != "" {
			if ev.Correspondent != "" {
				a.Correspondent = ev.Correspondent
			}
			if ev.DocType != "" {
				a.DocType = ev.DocType
			}
			var d time.Time
			has := false
			if a.DocDate != "" {
				d, has = parseDay(a.DocDate)
			}
			a.Title = buildTitle(a.Correspondent, a.DocType, d, has, a.TaxYear, originalName)
		}
		var corr any
		if a.Correspondent != "" {
			id, err := getOrCreate(t, "correspondents", a.Correspondent)
			if err != nil {
				return err
			}
			corr = id
		}
		meta, _ := json.Marshal(a.Meta)
		var thumbV, docDate, due, ty, ref, amount any
		if thumb != "" {
			thumbV = thumb
		}
		if a.DocDate != "" {
			docDate = a.DocDate
		}
		if a.DueDate != "" {
			due = a.DueDate
		}
		if a.TaxYear != "" {
			ty = a.TaxYear
		}
		if a.Reference != "" {
			ref = a.Reference
		}
		if a.Amount != nil {
			amount = *a.Amount
		}
		r, err := t.Exec(`insert into documents(title,content,sha256,original_name,mime,stored_path,thumb_path,pages,added,
			doc_date,due_date,tax_year,correspondent_id,doc_type,amount,reference,ocr_method,uk_meta,source,deep,owner_id)
			values(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,nullif(?,0))`,
			a.Title, ex.Text, sha, originalName, mimeFor(ext), rel, thumbV, ex.Pages, nowStr(), docDate, due, ty,
			corr, a.DocType, amount, ref, ex.Method, string(meta), source, b2i(ex.Partial), owner)
		if err != nil {
			return err
		}
		id, _ := r.LastInsertId()
		if ex.Method == "none" {
			_ = addTag(t, id, "Needs OCR")
		}
		if _, ok := a.Meta["sensitive"]; ok {
			_ = addTag(t, id, "Sensitive")
		}
		for _, tg := range ev.Tags {
			_ = addTag(t, id, tg)
		}
		for _, c := range ev.Collections {
			fileInCollection(t, id, c)
		}
		if err := reindex(t, id); err != nil {
			return err
		}
		detail := fmt.Sprintf("%s; text via %s", source, ex.Method)
		if len(ev.Matched) > 0 {
			detail += "; rules: " + strings.Join(ev.Matched, ", ")
		}
		if len(ev.Collections) > 0 {
			detail += "; filed in: " + strings.Join(ev.Collections, ", ")
		}
		logEvent(t, &id, a.Title, "ingested", detail)
		if err := indexKeys(t, id); err != nil {
			return err
		}
		res = IngestResult{ID: id}
		return nil
	})
	return res, err
}

// ---------------------------------------------------------------- shred assessment
type Shred struct {
	Verdict string          `json:"verdict"`
	Steps   map[string]bool `json:"steps"`
	Reasons []string        `json:"reasons"`
}

var (
	cloudMu    sync.Mutex
	cloudCache struct {
		path string
		mod  time.Time
		val  string
	}
)

// cloudLastOK: UTC time (ISO seconds) at which the latest successful cloud upload run started.
func cloudLastOK() string {
	f := cloudStatusFile()
	if f == "" {
		return ""
	}
	st, err := os.Stat(f)
	if err != nil {
		return ""
	}
	cloudMu.Lock()
	defer cloudMu.Unlock()
	if cloudCache.path != f || !cloudCache.mod.Equal(st.ModTime()) {
		b, _ := os.ReadFile(f)
		s := strings.TrimSpace(string(b))
		if len(s) > 19 {
			s = s[:19]
		}
		cloudCache.path, cloudCache.mod, cloudCache.val = f, st.ModTime(), s
	}
	return cloudCache.val
}

type shredIn struct {
	DocType, Physical, Added, VerifiedAt, MirrorPath string
}

func assessShred(d shredIn, backupTS string) Shred {
	ret := retentionFor(d.DocType)
	steps := map[string]bool{
		"scanned":             true,
		"verified":            d.VerifiedAt != "",
		"backed_up":           backupTS != "" && backupTS >= d.Added,
		"original_not_needed": ret.Original == "ok",
	}
	if cloudStatusFile() != "" { // real off-site upload, confirmed by the rclone sidecar
		ok := cloudLastOK()
		steps["cloud_copy"] = d.MirrorPath != "" && ok != "" && ok >= d.Added
	} else if mirrorDir() != "" {
		steps["cloud_copy"] = d.MirrorPath != ""
	}
	if d.Physical == "shredded" {
		return Shred{"shredded", steps, []string{}}
	}
	reasons := []string{}
	switch ret.Original {
	case "keep":
		reasons = append(reasons, "Keep the paper original. "+ret.Basis)
	case "check":
		reasons = append(reasons, "Unrecognised type — confirm the paper original has no legal value.")
	}
	if !steps["verified"] {
		reasons = append(reasons, "Check every page of the scan is complete and readable, then mark it verified.")
	}
	if !steps["backed_up"] {
		reasons = append(reasons, "Back up, and keep the copy somewhere other than this server's disk.")
	}
	if v, has := steps["cloud_copy"]; has && !v {
		if cloudStatusFile() != "" {
			reasons = append(reasons, "Waiting for the upload to your cloud storage (runs every few minutes).")
		} else {
			reasons = append(reasons, "Not yet copied to your cloud folder — use “Sync now”.")
		}
	}
	verdict := "pending"
	if ret.Original == "keep" {
		verdict = "keep"
	} else if len(reasons) == 0 {
		verdict = "ready"
	}
	return Shred{verdict, steps, reasons}
}

// ---------------------------------------------------------------- cloud mirror
var badChars = regexp.MustCompile(`[^\p{L}\p{N}_ .,&()'+-]`)

func safeName(name string, limit int) string {
	s := strings.Trim(badChars.ReplaceAllString(name, "_"), " .")
	if s == "" {
		s = "x"
	}
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit])
	}
	return s
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

// mirrorDoc copies a document's original into the mirror folder (OneDrive/iCloud) as
// <tax year or year>/<type>/<date> - <title>.<ext>. Never deletes anything there.
func mirrorDoc(q Q, docID int64) (string, error) {
	root := mirrorDir()
	if root == "" {
		return "", nil
	}
	var title, storedPath string
	var docType, docDate, taxYear, old sql.NullString
	err := q.QueryRow("select title,stored_path,doc_type,doc_date,tax_year,mirror_path from documents where id=?", docID).
		Scan(&title, &storedPath, &docType, &docDate, &taxYear, &old)
	if err != nil {
		return "", nil
	}
	src := filepath.Join(dataDir(), storedPath)
	sst, err := os.Stat(src)
	if err != nil {
		return "", nil
	}
	folder := "Undated"
	if taxyTypes[docType.String] && taxYear.String != "" {
		folder = strings.ReplaceAll(taxYear.String, "/", "-")
	} else if len(docDate.String) >= 4 {
		folder = docDate.String[:4]
	}
	ext := filepath.Ext(storedPath)
	dt := docType.String
	if dt == "" {
		dt = "Other"
	}
	dd := docDate.String
	if dd == "" {
		dd = "undated"
	}
	rel := filepath.Join(safeName(folder, 90), safeName(dt, 90), safeName(dd+" - "+title, 90)+ext)
	withID := func(r string) string {
		return strings.TrimSuffix(r, ext) + fmt.Sprintf(" (#%d)", docID) + ext
	}
	if old.String != "" && old.String != rel && fileExists(filepath.Join(root, old.String)) { // metadata changed: rename
		dest := filepath.Join(root, rel)
		if fileExists(dest) {
			rel = withID(rel)
			dest = filepath.Join(root, rel)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return "", err
		}
		if err := os.Rename(filepath.Join(root, old.String), dest); err != nil {
			return "", err
		}
	} else {
		dest := filepath.Join(root, rel)
		if fileExists(dest) && old.String != rel { // name clash with a different document
			rel = withID(rel)
			dest = filepath.Join(root, rel)
		}
		if dst, err := os.Stat(dest); err != nil || dst.Size() != plainSize(src, sst.Size()) {
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return "", err
			}
			tmp := filepath.Join(filepath.Dir(dest), "."+filepath.Base(dest)+".part") // hidden: sync clients skip half-written files
			if err := copyStored(src, tmp); err != nil {
				return "", err
			}
			if err := os.Rename(tmp, dest); err != nil {
				return "", err
			}
		}
	}
	_, _ = q.Exec("update documents set mirror_path=? where id=?", rel, docID)
	return rel, nil
}

// copyStored writes a readable copy: the cloud folder is there to be opened with other apps.
func copyStored(src, dst string) error {
	in, err := openStored(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

// plainSize is a stored file's size once decrypted.
func plainSize(path string, size int64) int64 {
	f, err := openStored(path)
	if err != nil {
		return size
	}
	defer f.Close()
	if !f.sealed {
		return size
	}
	body := size - cryptHeader
	chunks := (body + cryptChunk + 15) / (cryptChunk + 16)
	return body - 16*chunks
}

// mirrorSafely is best effort: a full or offline cloud folder must never break scanning.
func mirrorSafely(docID int64) {
	if mirrorDir() == "" {
		return
	}
	if _, err := mirrorDoc(DB, docID); err != nil {
		_ = setSetting(DB, "mirror_error", nowStr()+" "+err.Error())
	}
}

type SyncResult struct {
	Synced int `json:"synced"`
	Failed int `json:"failed"`
	Error  any `json:"error"`
}

func mirrorSyncAll() SyncResult {
	var ids []int64
	if rows, err := DB.Query("select id from documents"); err == nil {
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		rows.Close()
	}
	done, failed, last := 0, 0, ""
	for _, id := range ids {
		if _, err := mirrorDoc(DB, id); err != nil {
			failed++
			last = err.Error()
		} else {
			done++
		}
	}
	msg := ""
	if last != "" {
		msg = nowStr() + " " + last
	}
	_ = setSetting(DB, "mirror_error", msg)
	var e any
	if last != "" {
		e = last
	}
	return SyncResult{done, failed, e}
}

// ---------------------------------------------------------------- backup
type BackupInfo struct {
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Created  string `json:"created"`
	CopiedTo any    `json:"copied_to"`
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
	copyDir, mirror := backupCopyDir(), mirrorDir()
	if copyDir != "" && mirror != "" && cloudStatusFile() != "" && done != "" && cloudLastOK() > done && last > safe {
		if rel, err := filepath.Rel(mirror, copyDir); err == nil && !strings.HasPrefix(rel, "..") {
			safe = last // the backup folder is inside what the rclone sidecar uploads
		}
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

func makeBackup() (BackupInfo, error) {
	started := nowStr()
	outDir := sub("backups")
	name := fmt.Sprintf("letterbox-backup-%s.zip", time.Now().UTC().Format("20060102-150405"))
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
		w, err := zw.CreateHeader(&zip.FileHeader{Name: nameInZip, Method: m})
		if err != nil {
			return err
		}
		f, err := openStored(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(w, f)
		return err
	}
	if err := add(snap, "ukdocs.sqlite3", true); err != nil {
		return BackupInfo{}, err
	}
	root := dataDir()
	if err := filepath.Walk(filepath.Join(root, "originals"), func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() || strings.HasSuffix(p, ".sealing") {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		ext := strings.ToLower(filepath.Ext(p)) // PDFs/JPEGs are already compressed: store, don't burn CPU
		return add(p, filepath.ToSlash(rel), ext == ".txt" || ext == ".tif" || ext == ".tiff" || ext == ".bmp")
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
	old := backupFiles()
	sort.Sort(sort.Reverse(sort.StringSlice(old)))
	if keep := backupKeep(); len(old) > keep {
		for _, o := range old[keep:] {
			os.Remove(o)
		}
	}
	var copied any
	if cd := backupCopyDir(); cd != "" {
		if err := os.MkdirAll(cd, 0o755); err != nil {
			return BackupInfo{}, err
		}
		dst := filepath.Join(cd, name)
		if err := copyFile(target, dst); err != nil {
			return BackupInfo{}, err
		}
		copied = dst
	}
	st, _ := os.Stat(target)
	_ = setSetting(DB, "last_backup", started)
	_ = setSetting(DB, "last_backup_done", nowStr())
	if copied != nil && otherDisk(dataDir(), backupCopyDir()) {
		markSafeBackup(started)
	}
	detail := fmt.Sprintf("%d bytes", st.Size())
	if copied != nil {
		detail += fmt.Sprintf("; copied to %v", copied)
	}
	logEventBy(DB, defaultOwner(DB), name, "backup", detail)
	return BackupInfo{name, st.Size(), started, copied}, nil
}

// ---------------------------------------------------------------- consume watcher
func scanConsumeOnce(minAge time.Duration) int {
	folder := sub("consume")
	ents, err := os.ReadDir(folder)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range ents {
		if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		p := filepath.Join(folder, e.Name())
		st, err := os.Stat(p)
		if err != nil || time.Since(st.ModTime()) < minAge {
			continue
		}
		if _, err := ingestFile(p, e.Name(), "consume folder"); err != nil {
			failed := filepath.Join(folder, "failed")
			_ = os.MkdirAll(failed, 0o755)
			_ = os.Rename(p, filepath.Join(failed, e.Name()))
			continue
		}
		os.Remove(p)
		n++
	}
	return n
}

func startWatcher(stop <-chan struct{}) {
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				scanConsumeOnce(2 * time.Second)
			}
		}
	}()
}

var errNotFound = errors.New("not found")

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// remakeThumbs redraws missing previews. Backups leave them out, so a restored library has none.
func remakeThumbs() {
	for _, r := range queryMaps(DB, "select stored_path,thumb_path from documents where coalesce(thumb_path,'')!=''") {
		out := filepath.Join(dataDir(), str(r["thumb_path"]))
		if fileExists(out) {
			continue
		}
		p, cleanup, err := plainPath(filepath.Join(dataDir(), str(r["stored_path"])))
		if err != nil {
			continue
		}
		sub("thumbs")
		if makeThumbnail(p, out) {
			if err := seal(out); err != nil {
				os.Remove(out)
			}
		}
		cleanup()
	}
}
