package main

import (
	"crypto/subtle"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ---------------------------------------------------------------- helpers
func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func httpErr(w http.ResponseWriter, code int, detail any) {
	writeJSON(w, code, map[string]any{"detail": detail})
}

// queryMaps runs a query and returns each row as a map (bytes become strings).
func queryMaps(q Q, query string, args ...any) []map[string]any {
	rows, err := q.Query(query, args...)
	if err != nil {
		return []map[string]any{}
	}
	defer rows.Close()
	cols, _ := rows.Columns()
	out := []map[string]any{}
	for rows.Next() {
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if rows.Scan(ptrs...) != nil {
			continue
		}
		m := make(map[string]any, len(cols))
		for i, c := range cols {
			if b, ok := vals[i].([]byte); ok {
				m[c] = string(b)
			} else {
				m[c] = vals[i]
			}
		}
		out = append(out, m)
	}
	return out
}

func str(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case nil:
		return ""
	}
	return fmt.Sprint(v)
}

func qInt(r *http.Request, key string, def int) int {
	if v := r.URL.Query().Get(key); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return def
}

func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "1", "true", "on", "yes":
		return true
	}
	return false
}

func lastBackup(q Q) string { return getSetting(q, "last_backup") }

func retentionMap(docType, docDate, taxYear, added string) map[string]any {
	r := retentionFor(docType)
	var years any
	if r.Years != nil {
		years = *r.Years
	}
	var ku any
	if k := keepUntil(docType, docDate, taxYear, added); k != "" {
		ku = k
	}
	return map[string]any{"years": years, "original": r.Original, "basis": r.Basis, "keep_until": ku}
}

func shredOf(m map[string]any, backup string) Shred {
	return assessShred(shredIn{DocType: str(m["doc_type"]), Physical: str(m["physical"]), Added: str(m["added"]),
		VerifiedAt: str(m["verified_at"]), MirrorPath: str(m["mirror_path"])}, backup)
}

// docDict is the full JSON view of a document.
func docDict(q Q, id int64, full bool) (map[string]any, bool) {
	rows := queryMaps(q, "select * from documents where id=?", id)
	if len(rows) == 0 {
		return nil, false
	}
	row := rows[0]
	d := map[string]any{}
	for k, v := range row {
		switch k {
		case "content", "stored_path", "thumb_path", "sha256":
		default:
			d[k] = v
		}
	}
	meta := map[string]any{}
	_ = json.Unmarshal([]byte(str(row["uk_meta"])), &meta)
	d["uk_meta"] = meta
	d["correspondent"] = nil
	if row["correspondent_id"] != nil {
		for _, r := range queryMaps(q, "select name from correspondents where id=?", row["correspondent_id"]) {
			d["correspondent"] = r["name"]
		}
	}
	tags := []string{}
	for _, r := range queryMaps(q, "select t.name from tags t join document_tags dt on dt.tag_id=t.id where dt.document_id=? order by t.name", id) {
		tags = append(tags, str(r["name"]))
	}
	d["tags"] = tags
	d["collections"] = collectionsOf(q, id)
	d["has_thumb"] = str(row["thumb_path"]) != ""
	d["retention"] = retentionMap(str(row["doc_type"]), str(row["doc_date"]), str(row["tax_year"]), str(row["added"]))
	d["shred"] = shredOf(d, lastBackup(q))
	if full {
		d["content"] = row["content"]
	}
	return d, true
}

// ---------------------------------------------------------------- server
type Server struct{ mux *http.ServeMux }

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pw := password()
		if pw != "" && r.URL.Path != "/healthz" {
			_, given, ok := r.BasicAuth()
			if !ok || subtle.ConstantTimeCompare([]byte(given), []byte(pw)) != 1 {
				w.Header().Set("WWW-Authenticate", `Basic realm="Letterbox"`)
				httpErr(w, 401, "Login required")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func newServer(index []byte) http.Handler {
	s := &Server{mux: http.NewServeMux()}
	m := s.mux
	m.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		if _, err := DB.Exec("select 1"); err != nil {
			httpErr(w, 500, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true})
	})
	m.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(index)
	})
	m.HandleFunc("POST /api/documents", s.upload)
	m.HandleFunc("GET /api/documents", s.listDocs)
	m.HandleFunc("POST /api/documents/bulk", s.bulk)
	m.HandleFunc("GET /api/documents/{id}", s.getDoc)
	m.HandleFunc("PATCH /api/documents/{id}", s.patchDoc)
	m.HandleFunc("DELETE /api/documents/{id}", s.deleteDoc)
	m.HandleFunc("POST /api/documents/{id}/reanalyse", s.reanalyse)
	m.HandleFunc("GET /api/documents/{id}/file", s.getFile)
	m.HandleFunc("GET /api/documents/{id}/thumb", s.getThumb)
	m.HandleFunc("GET /api/documents/{id}/suggest-rule", s.suggestRule)
	m.HandleFunc("GET /api/collections", s.listCollections)
	m.HandleFunc("POST /api/collections", s.createCollectionAPI)
	m.HandleFunc("GET /api/collections/{id}", s.getCollection)
	m.HandleFunc("PATCH /api/collections/{id}", s.patchCollection)
	m.HandleFunc("DELETE /api/collections/{id}", s.deleteCollection)
	m.HandleFunc("POST /api/collections/{id}/documents", s.collectionDocs)
	m.HandleFunc("GET /api/collections/{id}/export.zip", s.collectionZip)
	m.HandleFunc("GET /api/meta", s.meta)
	m.HandleFunc("GET /api/reminders", s.reminders)
	m.HandleFunc("GET /api/shred", s.shredList)
	m.HandleFunc("GET /api/events", s.events)
	m.HandleFunc("POST /api/mirror/sync", s.mirrorSync)
	m.HandleFunc("POST /api/backup", s.backup)
	m.HandleFunc("GET /api/backups", s.backups)
	m.HandleFunc("GET /api/backups/{name}", s.getBackup)
	m.HandleFunc("GET /api/export.csv", s.exportCSV)
	m.HandleFunc("GET /api/rules", s.listRules)
	m.HandleFunc("POST /api/rules", s.createRule)
	m.HandleFunc("POST /api/rules/apply", s.applyRules)
	m.HandleFunc("PUT /api/rules/{id}", s.updateRule)
	m.HandleFunc("DELETE /api/rules/{id}", s.deleteRule)
	m.HandleFunc("GET /api/suggest", s.suggest)
	return s.auth(m)
}

func pathID(r *http.Request) (int64, bool) {
	n, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	return n, err == nil
}

// ---------------------------------------------------------------- upload
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(16 << 20); err != nil { // beyond 16MB parts spill to disk
		httpErr(w, 422, "bad upload: "+err.Error())
		return
	}
	defer r.MultipartForm.RemoveAll()
	headers := r.MultipartForm.File["files"]
	if len(headers) == 0 {
		httpErr(w, 422, "no files")
		return
	}
	combine := truthy(r.FormValue("combine"))
	enhance := truthy(r.FormValue("enhance"))
	tmp, err := os.MkdirTemp(sub("tmp"), "up")
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	defer os.RemoveAll(tmp)
	type saved struct {
		path, name string
		batch      int // 1-based index into batches; 0 = a normal upload
	}
	var files, zips []saved
	for i, h := range headers {
		name := h.Filename
		if name == "" {
			name = "file"
		}
		p := filepath.Join(tmp, fmt.Sprintf("%d-%s", i, filepath.Base(name)))
		in, err := h.Open()
		if err != nil {
			httpErr(w, 500, err.Error())
			return
		}
		out, err := os.Create(p)
		if err != nil {
			in.Close()
			httpErr(w, 500, err.Error())
			return
		}
		_, err = io.Copy(out, in)
		in.Close()
		out.Close()
		if err != nil {
			httpErr(w, 500, err.Error())
			return
		}
		if strings.EqualFold(filepath.Ext(name), ".zip") {
			zips = append(zips, saved{p, name, 0})
		} else {
			files = append(files, saved{p, name, 0})
		}
	}
	if enhance { // camera scans: straighten, crop to the page, even out the light
		for i, f := range files {
			if imageExt[strings.ToLower(filepath.Ext(f.name))] {
				q := strings.TrimSuffix(f.path, filepath.Ext(f.path)) + "-clean.jpg"
				if cleanPhoto(f.path, q) == nil { // never lose a scan because tidying failed
					files[i] = saved{q, strings.TrimSuffix(f.name, filepath.Ext(f.name)) + ".jpg", 0}
				}
			}
		}
	}
	allImg := len(files) > 0
	for _, f := range files {
		if !imageExt[strings.ToLower(filepath.Ext(f.name))] {
			allImg = false
		}
	}
	if combine && allImg {
		merged := filepath.Join(tmp, "combined.pdf")
		var ps []string
		for _, f := range files {
			ps = append(ps, f.path)
		}
		if err := imagesToPDF(ps, merged); err != nil {
			httpErr(w, 500, err.Error())
			return
		}
		files = []saved{{merged, "Scan " + time.Now().Format("2006-01-02 1504") + ".pdf", 0}}
	}
	// zips: each becomes an import batch, held apart until you have sorted it
	type batchInfo struct {
		Name    string    `json:"name"`
		ID      int64     `json:"id"`
		Added   int       `json:"added"`
		Dup     int       `json:"duplicates"`
		Failed  int       `json:"failed"`
		Skipped []zipSkip `json:"skipped"`
		Error   string    `json:"error,omitempty"`
	}
	var batches []*batchInfo
	for zi, z := range zips {
		bi := &batchInfo{Name: z.name, Skipped: []zipSkip{}}
		batches = append(batches, bi)
		dir := filepath.Join(tmp, fmt.Sprintf("zip%d", zi))
		_ = os.MkdirAll(dir, 0o755)
		paths, names, sk, err := expandZip(z.path, dir)
		if err != nil {
			bi.Error = err.Error()
			continue
		}
		if sk != nil {
			bi.Skipped = sk
		}
		if len(paths) == 0 {
			bi.Error = "no documents found in this zip"
			continue
		}
		for i := range paths {
			files = append(files, saved{paths[i], names[i], len(batches)})
		}
	}
	// ingest up to 4 files at once (poppler/tesseract are separate processes); results keep upload order
	results := make([]map[string]any, len(files))
	errs := make([]error, len(files))
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup
	for i, f := range files {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, f saved) {
			defer wg.Done()
			defer func() { <-sem }()
			res, err := ingestFile(f.path, f.name, "upload")
			var ie IngestError
			switch {
			case err == nil:
				results[i] = map[string]any{"name": f.name, "id": res.ID, "duplicate": res.Duplicate}
			case asIngestErr(err, &ie):
				results[i] = map[string]any{"name": f.name, "error": ie.Msg}
			default:
				errs[i] = err
			}
		}(i, f)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			httpErr(w, 500, err.Error())
			return
		}
	}
	// create the batches and put the new documents in them
	for bn, bi := range batches {
		if bi.Error != "" {
			continue
		}
		var ids []int64
		for i, f := range files {
			if f.batch != bn+1 {
				continue
			}
			switch {
			case results[i]["error"] != nil:
				bi.Failed++
				bi.Skipped = append(bi.Skipped, zipSkip{f.name, str(results[i]["error"])})
			case results[i]["duplicate"] == true:
				bi.Dup++
			default:
				ids = append(ids, results[i]["id"].(int64))
			}
		}
		bi.Added = len(ids)
		if len(ids) == 0 {
			bi.Error = "everything in this zip was already in Letterbox"
			continue
		}
		label := strings.TrimSuffix(bi.Name, filepath.Ext(bi.Name))
		err := tx(DB, func(t *sql.Tx) error {
			name := uniqueCollectionName(t, "Import: "+label+" · "+time.Now().Format("2 Jan 2006"))
			cid, err := createCollection(t, name, "batch", fmt.Sprintf("From %s, %s", bi.Name, time.Now().Format("2 Jan 2006 15:04")))
			if err != nil {
				return err
			}
			bi.ID, bi.Name = cid, name
			for _, id := range ids {
				addToCollection(t, cid, id)
			}
			logEvent(t, nil, name, "zip imported", fmt.Sprintf("%d added, %d already stored, %d left out", len(ids), bi.Dup, len(bi.Skipped)))
			return nil
		})
		if err != nil {
			httpErr(w, 500, err.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"results": results, "batches": batches})
}

func asIngestErr(err error, out *IngestError) bool {
	if e, ok := err.(IngestError); ok {
		*out = e
		return true
	}
	return false
}

// ---------------------------------------------------------------- list
var wordTok = regexp.MustCompile(`[\p{L}\p{N}_]+`)

func ftsQuery(q string) string {
	toks := wordTok.FindAllString(q, -1)
	for i, t := range toks {
		toks[i] = `"` + t + `"*`
	}
	return strings.Join(toks, " ")
}

type filter struct {
	typ, corr, tag, taxYear, physical string
	reviewed                          *bool
	archived                          bool
	revisit                           string
	collection                        int64
	searching                         bool
}

func (f filter) where() ([]string, []any) {
	var cl []string
	var args []any
	add := func(c string, a any) { cl = append(cl, c); args = append(args, a) }
	if f.typ != "" {
		add("d.doc_type=?", f.typ)
	}
	if f.corr != "" {
		add("c.name=? collate nocase", f.corr)
	}
	if f.taxYear != "" {
		add("d.tax_year=?", f.taxYear)
	}
	if f.physical != "" {
		add("d.physical=?", f.physical)
	}
	if f.reviewed != nil {
		v := 0
		if *f.reviewed {
			v = 1
		}
		add("d.reviewed=?", v)
	}
	if f.archived {
		cl = append(cl, "d.archived=1")
	} else {
		cl = append(cl, "d.archived=0")
	}
	switch f.revisit {
	case "due":
		add("d.review_on is not null and d.review_on<=?", time.Now().Format("2006-01-02"))
	case "set":
		cl = append(cl, "d.review_on is not null")
	}
	if f.collection != 0 {
		add("exists(select 1 from collection_documents x where x.document_id=d.id and x.collection_id=?)", f.collection)
	} else if !f.searching {
		cl = append(cl, "not "+held("d")) // documents in an unsorted import batch wait in their own area
	}
	if f.tag != "" {
		add("exists(select 1 from document_tags x join tags t on t.id=x.tag_id where x.document_id=d.id and t.name=? collate nocase)", f.tag)
	}
	return cl, args
}

func (s *Server) listDocs(w http.ResponseWriter, r *http.Request) {
	qp := r.URL.Query()
	f := filter{typ: qp.Get("type"), corr: qp.Get("correspondent"), tag: qp.Get("tag"), taxYear: qp.Get("tax_year"), physical: qp.Get("physical"), archived: truthy(qp.Get("archived")), revisit: qp.Get("revisit"), searching: strings.TrimSpace(qp.Get("q")) != ""}
	if c, err := strconv.ParseInt(qp.Get("collection"), 10, 64); err == nil {
		f.collection = c
	}
	if v := qp.Get("reviewed"); v != "" {
		b := truthy(v)
		f.reviewed = &b
	}
	cl, args := f.where()
	order := map[string]string{"-doc_date": "coalesce(d.doc_date,d.added) desc", "doc_date": "coalesce(d.doc_date,d.added) asc",
		"-added": "d.added desc", "title": "d.title collate nocase", "-amount": "d.amount desc"}[qp.Get("sort")]
	if order == "" {
		if qp.Get("sort") == "" {
			order = "coalesce(d.doc_date,d.added) desc"
		} else {
			order = "d.added desc"
		}
	}
	limit, offset := qInt(r, "limit", 60), qInt(r, "offset", 0)
	if limit > 500 {
		httpErr(w, 422, "limit must be <= 500")
		return
	}
	sel := "d.*, c.name as corr"
	frm := "documents d left join correspondents c on c.id=d.correspondent_id"
	fts := ""
	if strings.TrimSpace(qp.Get("q")) != "" {
		fts = ftsQuery(qp.Get("q"))
	}
	if fts != "" {
		frm += " join docs_fts f on f.rowid=d.id"
		cl = append(cl, "docs_fts match ?")
		args = append(args, fts)
		sel += ", snippet(docs_fts,1,char(1),char(2),'…',14) as snippet"
		order = "bm25(docs_fts,5,1,2,3)"
	}
	where := ""
	if len(cl) > 0 {
		where = "where " + strings.Join(cl, " and ")
	}
	var total int64
	if err := DB.QueryRow(fmt.Sprintf("select count(*) from %s %s", frm, where), args...).Scan(&total); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	rows := queryMaps(DB, fmt.Sprintf("select %s from %s %s order by %s limit ? offset ?", sel, frm, where, order), append(append([]any{}, args...), limit, offset)...)
	lb := lastBackup(DB)
	tagmap := map[int64][]string{}
	if len(rows) > 0 {
		marks := make([]string, len(rows))
		ids := make([]any, len(rows))
		for i, r := range rows {
			marks[i], ids[i] = "?", r["id"]
		}
		for _, t := range queryMaps(DB, "select x.document_id i, t.name n from document_tags x join tags t on t.id=x.tag_id where x.document_id in ("+strings.Join(marks, ",")+") order by t.name", ids...) {
			i := t["i"].(int64)
			tagmap[i] = append(tagmap[i], str(t["n"]))
		}
	}
	heldIDs := map[int64]bool{}
	if len(rows) > 0 {
		marks, ids := make([]string, len(rows)), make([]any, len(rows))
		for i, r := range rows {
			marks[i], ids[i] = "?", r["id"]
		}
		for _, h := range queryMaps(DB, "select d.id from documents d where d.id in ("+strings.Join(marks, ",")+") and "+held("d"), ids...) {
			heldIDs[h["id"].(int64)] = true
		}
	}
	items := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		tags := tagmap[r["id"].(int64)]
		if tags == nil {
			tags = []string{}
		}
		d := map[string]any{}
		for _, k := range []string{"id", "title", "doc_date", "doc_type", "tax_year", "amount", "due_date", "added", "reviewed", "physical", "verified_at", "pages", "mirror_path", "review_on", "archived"} {
			d[k] = r[k]
		}
		d["correspondent"], d["tags"], d["has_thumb"] = r["corr"], tags, str(r["thumb_path"]) != ""
		d["held"] = heldIDs[r["id"].(int64)]
		d["snippet"] = nil
		if fts != "" {
			d["snippet"] = r["snippet"]
		}
		d["shred_verdict"] = shredOf(d, lb).Verdict
		items = append(items, d)
	}
	writeJSON(w, 200, map[string]any{"total": total, "items": items})
}

// ---------------------------------------------------------------- single document
func (s *Server) getDoc(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	d, found := docDict(DB, id, true)
	if !ok || !found {
		httpErr(w, 404, "Document not found")
		return
	}
	writeJSON(w, 200, d)
}

func isoDate(v any) (any, bool) {
	s := strings.TrimSpace(str(v))
	if s == "" {
		return nil, true
	}
	t, err := time.Parse("2006-01-02", s)
	if err != nil {
		return nil, false
	}
	return dateOnly(t), true
}

func emptyToNil(v any) any {
	if s, ok := v.(string); ok && s == "" {
		return nil
	}
	if v == nil || v == false {
		return nil
	}
	return v
}

func (s *Server) patchDoc(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 404, "Document not found")
		return
	}
	var data map[string]any
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&data); err != nil {
		httpErr(w, 422, "bad JSON")
		return
	}
	force, _ := data["force"].(bool)
	has := func(k string) bool { _, ok := data[k]; return ok }

	var errCode int
	var errDetail any
	fail := func(code int, detail any) error { errCode, errDetail = code, detail; return fmt.Errorf("fail") }

	err := tx(DB, func(t *sql.Tx) error {
		rows := queryMaps(t, "select * from documents where id=?", id)
		if len(rows) == 0 {
			return fail(404, "Document not found")
		}
		row := rows[0]
		var sets []string
		var args []any
		set := func(col string, v any) { sets = append(sets, col+"=?"); args = append(args, v) }
		for _, f := range []string{"title", "doc_type", "reference", "tax_year"} {
			if has(f) {
				set(f, emptyToNil(data[f]))
			}
		}
		if has("amount") {
			set("amount", emptyToNil(data["amount"]))
		}
		if has("notes") {
			set("notes", str(data["notes"]))
		}
		for _, f := range []string{"doc_date", "due_date", "review_on"} {
			if has(f) {
				v, ok := isoDate(data[f])
				if !ok {
					return fail(422, fmt.Sprintf("Bad date '%s' (use YYYY-MM-DD)", str(data[f])))
				}
				set(f, v)
			}
		}
		if has("correspondent") {
			name := strings.TrimSpace(str(data["correspondent"]))
			var v any
			if name != "" {
				cid, err := getOrCreate(t, "correspondents", name)
				if err != nil {
					return err
				}
				v = cid
			}
			set("correspondent_id", v)
		}
		if has("archived") {
			b, _ := data["archived"].(bool)
			set("archived", map[bool]int{true: 1, false: 0}[b])
			act := "unarchived"
			if b {
				act = "archived"
			}
			logEvent(t, &id, str(row["title"]), act, "")
			if b && !has("review_on") {
				set("review_on", nil)
			}
		}
		if has("reviewed") {
			b, _ := data["reviewed"].(bool)
			set("reviewed", map[bool]int{true: 1, false: 0}[b])
		}
		verifiedNow := false
		if has("verified") {
			b, _ := data["verified"].(bool)
			verifiedNow = b
			var v any
			if b {
				v = nowStr()
			}
			set("verified_at", v)
			act := "unverified"
			if b {
				act = "verified"
			}
			logEvent(t, &id, str(row["title"]), act, "")
		}
		if has("physical") {
			nv := str(data["physical"])
			if nv != "unknown" && nv != "in_hand" && nv != "keeping" && nv != "shredded" {
				return fail(422, "physical must be unknown, in_hand, keeping or shredded")
			}
			if nv == "shredded" {
				d, _ := docDict(t, id, false)
				if has("verified") { // same request verifying then shredding
					if verifiedNow {
						d["verified_at"] = nowStr()
					} else {
						d["verified_at"] = nil
					}
				}
				a := shredOf(d, lastBackup(t))
				if a.Verdict != "ready" && !force {
					return fail(409, map[string]any{"message": "Not safe to shred yet", "reasons": a.Reasons})
				}
				detail := "all checks passed"
				if a.Verdict != "ready" {
					detail = "forced by user"
				}
				logEvent(t, &id, str(row["title"]), "paper shredded", detail)
			}
			set("physical", nv)
			set("physical_at", nowStr())
		}
		if len(sets) > 0 {
			if _, err := t.Exec("update documents set "+strings.Join(sets, ", ")+" where id=?", append(args, id)...); err != nil {
				return err
			}
		}
		if has("tags") {
			var names []string
			if arr, ok := data["tags"].([]any); ok {
				seen := map[string]bool{}
				for _, x := range arr {
					n := strings.TrimSpace(str(x))
					if n != "" && !seen[n] {
						seen[n] = true
						names = append(names, n)
					}
				}
			}
			if err := setTags(t, id, names); err != nil {
				return err
			}
		}
		return reindex(t, id)
	})
	if err != nil {
		if errCode != 0 {
			httpErr(w, errCode, errDetail)
		} else {
			httpErr(w, 500, err.Error())
		}
		return
	}
	mirrorSafely(id) // keep cloud file names in step with edits
	d, _ := docDict(DB, id, true)
	writeJSON(w, 200, d)
}

func (s *Server) reanalyse(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 404, "Document not found")
		return
	}
	var out map[string]any
	err := tx(DB, func(t *sql.Tx) error {
		rows := queryMaps(t, "select content,original_name from documents where id=?", id)
		if len(rows) == 0 {
			return errNotFound
		}
		a := analyse(str(rows[0]["content"]), str(rows[0]["original_name"]), time.Now())
		var corr, dd, due, ty, ref, amt any
		if a.Correspondent != "" {
			cid, err := getOrCreate(t, "correspondents", a.Correspondent)
			if err != nil {
				return err
			}
			corr = cid
		}
		dd, due, ty, ref = emptyToNil(a.DocDate), emptyToNil(a.DueDate), emptyToNil(a.TaxYear), emptyToNil(a.Reference)
		if a.Amount != nil {
			amt = *a.Amount
		}
		meta, _ := json.Marshal(a.Meta)
		if _, err := t.Exec(`update documents set title=?,doc_type=?,doc_date=?,due_date=?,tax_year=?,amount=?,reference=?,
			correspondent_id=?,uk_meta=? where id=?`, a.Title, a.DocType, dd, due, ty, amt, ref, corr, string(meta), id); err != nil {
			return err
		}
		applyExisting(t, 0, false, true, id)
		if err := reindex(t, id); err != nil {
			return err
		}
		out, _ = docDict(t, id, true)
		return nil
	})
	if err == errNotFound {
		httpErr(w, 404, "Document not found")
		return
	} else if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, out)
}

func (s *Server) deleteDoc(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(r)
	if !ok {
		httpErr(w, 404, "Document not found")
		return
	}
	var stored, thumb []string
	err := tx(DB, func(t *sql.Tx) error {
		rows := queryMaps(t, "select title,stored_path,thumb_path from documents where id=?", id)
		if len(rows) == 0 {
			return errNotFound
		}
		logEvent(t, &id, str(rows[0]["title"]), "deleted", "digital copy deleted")
		_, _ = t.Exec("delete from docs_fts where rowid=?", id)
		if _, err := t.Exec("delete from documents where id=?", id); err != nil {
			return err
		}
		stored, thumb = []string{str(rows[0]["stored_path"])}, []string{str(rows[0]["thumb_path"])}
		return nil
	})
	if err == errNotFound {
		httpErr(w, 404, "Document not found")
		return
	} else if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	for _, rel := range append(stored, thumb...) {
		if rel != "" {
			os.Remove(filepath.Join(dataDir(), rel))
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) getFile(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	rows := queryMaps(DB, "select stored_path,mime,original_name from documents where id=?", id)
	if len(rows) == 0 {
		httpErr(w, 404, "Document not found")
		return
	}
	p := filepath.Join(dataDir(), str(rows[0]["stored_path"]))
	if !fileExists(p) {
		httpErr(w, 404, "File missing from disk")
		return
	}
	w.Header().Set("Content-Type", str(rows[0]["mime"]))
	if truthy(r.URL.Query().Get("download")) {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename*=UTF-8''%s`, urlEscape(str(rows[0]["original_name"]))))
	} else {
		w.Header().Set("Content-Disposition", "inline")
	}
	http.ServeFile(w, r, p)
}

func urlEscape(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("-._~", c) >= 0 {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func (s *Server) getThumb(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	rows := queryMaps(DB, "select thumb_path from documents where id=?", id)
	if len(rows) == 0 || str(rows[0]["thumb_path"]) == "" {
		httpErr(w, 404, "Not Found")
		return
	}
	p := filepath.Join(dataDir(), str(rows[0]["thumb_path"]))
	if !fileExists(p) {
		httpErr(w, 404, "Not Found")
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "max-age=86400")
	http.ServeFile(w, r, p)
}

// ---------------------------------------------------------------- overview
func (s *Server) meta(w http.ResponseWriter, r *http.Request) {
	q := Q(DB)
	last := cloudLastOK()
	waitArg := last
	if waitArg == "" {
		waitArg = "0"
	}
	one := func(query string, args ...any) any {
		rows := queryMaps(q, query, args...)
		if len(rows) == 0 {
			return nil
		}
		return rows[0]
	}
	n := func(query string, args ...any) any {
		rows := queryMaps(q, query, args...)
		for _, v := range rows[0] {
			return v
		}
		return nil
	}
	var lastOK any
	if last != "" {
		lastOK = last
	}
	var merr any
	if e := getSetting(q, "mirror_error"); e != "" {
		merr = e
	}
	var lb any
	if b := lastBackup(q); b != "" {
		lb = b
	}
	writeJSON(w, 200, map[string]any{
		"types":            queryMaps(q, "select doc_type name, count(*) n from documents group by doc_type order by n desc"),
		"correspondents":   queryMaps(q, "select c.name, count(*) n from documents d join correspondents c on c.id=d.correspondent_id group by c.id order by n desc, c.name"),
		"tags":             queryMaps(q, "select t.name, count(*) n from tags t join document_tags x on x.tag_id=t.id group by t.id order by n desc, t.name"),
		"tax_years":        queryMaps(q, "select tax_year name, count(*) n from documents where tax_year is not null group by tax_year order by tax_year desc"),
		"all_types":        allTypes,
		"current_tax_year": taxYearFor(time.Now()),
		"ocr_available":    ocrAvailable(),
		"last_backup":      lb,
		"revisit": map[string]any{"due": n("select count(*) n from documents where archived=0 and review_on is not null and review_on<=?", time.Now().Format("2006-01-02")),
			"archived": n("select count(*) n from documents where archived=1")},
		"collections": collectionList(q),
		"held":        one("select count(*) docs from documents d where " + held("d")),
		"totals": one(`select count(*) docs, sum(reviewed=0 and archived=0 and not ` + held("documents") + `) inbox, sum(physical='shredded') shredded,
			sum(physical in ('unknown','in_hand')) paper_left from documents`),
		"cloud": map[string]any{"enabled": cloudStatusFile() != "", "last_ok": lastOK,
			"waiting": n("select count(*) n from documents where mirror_path is null or added > ?", waitArg)},
		"mirror": map[string]any{"enabled": mirrorDir() != "",
			"pending": n("select count(*) n from documents where mirror_path is null"), "error": merr},
		"email_in":  mailStatusSnapshot(),
		"needs_ocr": n("select count(*) n from documents where ocr_method='none'"),
	})
}

func (s *Server) reminders(w http.ResponseWriter, r *http.Request) {
	days := qInt(r, "days", 90)
	today := time.Now()
	lo, hi := today.AddDate(0, 0, -30).Format("2006-01-02"), today.AddDate(0, 0, days).Format("2006-01-02")
	idHi := today.AddDate(0, 0, max(days, 183)).Format("2006-01-02")
	var idTs []any
	ph := ""
	for t := range idTypes {
		idTs = append(idTs, t)
		ph += ",?"
	}
	args := append(append([]any{lo, hi}, idTs...), lo, idHi)
	rows := queryMaps(DB, `select d.id,d.title,d.due_date,d.doc_type,d.amount,c.name correspondent
		from documents d left join correspondents c on c.id=d.correspondent_id
		where d.archived=0 and (d.due_date between ? and ? or (d.doc_type in (`+ph[1:]+`) and d.due_date between ? and ?))
		order by d.due_date`, args...)
	t0 := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, time.UTC)
	for _, r := range rows {
		if d, ok := parseDay(str(r["due_date"])); ok {
			r["days"] = int(d.Sub(t0).Hours() / 24)
			r["expiry"] = idTypes[str(r["doc_type"])]
		}
	}
	writeJSON(w, 200, rows)
}

func (s *Server) shredList(w http.ResponseWriter, r *http.Request) {
	verdict := r.URL.Query().Get("verdict")
	lb := lastBackup(DB)
	out := []map[string]any{}
	for _, d := range queryMaps(DB, `select id,title,doc_type,doc_date,tax_year,added,physical,verified_at,mirror_path from documents
		where physical!='shredded' order by coalesce(doc_date,added) desc limit 2000`) {
		sh := shredOf(d, lb)
		if verdict != "" && sh.Verdict != verdict {
			continue
		}
		item := map[string]any{"shred": sh, "retention": retentionMap(str(d["doc_type"]), str(d["doc_date"]), str(d["tax_year"]), str(d["added"]))}
		for _, k := range []string{"id", "title", "doc_type", "doc_date", "physical", "verified_at"} {
			item[k] = d[k]
		}
		out = append(out, item)
	}
	var lbv any
	if lb != "" {
		lbv = lb
	}
	writeJSON(w, 200, map[string]any{"last_backup": lbv, "items": out})
}

func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, queryMaps(DB, "select * from events order by id desc limit ?", qInt(r, "limit", 100)))
}

func (s *Server) mirrorSync(w http.ResponseWriter, r *http.Request) {
	if mirrorDir() == "" {
		httpErr(w, 409, "No mirror folder configured (set UKDOCS_MIRROR_DIR)")
		return
	}
	writeJSON(w, 200, mirrorSyncAll())
}

func (s *Server) backup(w http.ResponseWriter, r *http.Request) {
	b, err := makeBackup()
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, b)
}

func (s *Server) backups(w http.ResponseWriter, r *http.Request) {
	files, _ := filepath.Glob(filepath.Join(sub("backups"), "*.zip"))
	out := []map[string]any{}
	for _, f := range files {
		if st, err := os.Stat(f); err == nil {
			out = append(out, map[string]any{"name": filepath.Base(f), "size": st.Size()})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i]["name"].(string) > out[j]["name"].(string) })
	writeJSON(w, 200, out)
}

func (s *Server) getBackup(w http.ResponseWriter, r *http.Request) {
	p := filepath.Join(sub("backups"), filepath.Base(r.PathValue("name")))
	if !fileExists(p) {
		httpErr(w, 404, "Not Found")
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filepath.Base(p)))
	http.ServeFile(w, r, p)
}

func csvSafe(v string) string { // stop spreadsheet formula injection from scanned text
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

func (s *Server) exportCSV(w http.ResponseWriter, r *http.Request) {
	qp := r.URL.Query()
	f := filter{typ: qp.Get("type"), taxYear: qp.Get("tax_year")}
	cl, args := f.where()
	where := ""
	if len(cl) > 0 {
		where = "where " + strings.Join(cl, " and ")
	}
	rows := queryMaps(DB, `select d.id,d.doc_date,c.name corr,d.doc_type,d.title,d.amount,d.reference,d.tax_year
		from documents d left join correspondents c on c.id=d.correspondent_id `+where+` order by d.doc_date`, args...)
	name := strings.ReplaceAll(qp.Get("tax_year"), "/", "-")
	if name == "" {
		name = "all"
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="letterbox-%s.csv"`, name))
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"ID", "Date", "From", "Type", "Title", "Amount (GBP)", "Reference", "Tax year"})
	for _, r := range rows {
		amt := ""
		if v, ok := r["amount"].(float64); ok {
			amt = fmt.Sprintf("%.2f", v)
		}
		_ = cw.Write([]string{str(r["id"]), str(r["doc_date"]), csvSafe(str(r["corr"])), str(r["doc_type"]),
			csvSafe(str(r["title"])), amt, csvSafe(str(r["reference"])), str(r["tax_year"])})
	}
	cw.Flush()
}

// ---------------------------------------------------------------- rules
type RuleIn struct {
	Name          string `json:"name"`
	Keywords      string `json:"keywords"`
	MatchAll      bool   `json:"match_all"`
	Tags          string `json:"tags"`
	Correspondent string `json:"correspondent"`
	DocType       string `json:"doc_type"`
	Enabled       *bool  `json:"enabled"`
}

func (r RuleIn) check() string {
	if len(terms(r.Keywords)) == 0 {
		return "Add at least one keyword"
	}
	if len(terms(r.Tags)) == 0 && strings.TrimSpace(r.Correspondent) == "" && r.DocType == "" {
		return "Choose what the rule should do: add tags, set the sender, or set the type"
	}
	if r.DocType != "" {
		ok := false
		for _, t := range allTypes {
			if t == r.DocType {
				ok = true
			}
		}
		if !ok {
			return "Unknown document type"
		}
	}
	return ""
}

func (r RuleIn) args() []any {
	name := strings.TrimSpace(r.Name)
	if name == "" {
		name = "Rule"
	}
	en := 1
	if r.Enabled != nil && !*r.Enabled {
		en = 0
	}
	all := 0
	if r.MatchAll {
		all = 1
	}
	return []any{name, r.Keywords, all, r.Tags, strings.TrimSpace(r.Correspondent), r.DocType, en}
}

func readRule(w http.ResponseWriter, r *http.Request) (RuleIn, bool) {
	var in RuleIn
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Name == "" && in.Keywords == "" && r.ContentLength == 0 {
		httpErr(w, 422, "bad JSON")
		return in, false
	}
	if msg := in.check(); msg != "" {
		httpErr(w, 422, msg)
		return in, false
	}
	return in, true
}

func (s *Server) listRules(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, queryMaps(DB, "select * from rules order by id"))
}

func (s *Server) createRule(w http.ResponseWriter, r *http.Request) {
	in, ok := readRule(w, r)
	if !ok {
		return
	}
	res, err := DB.Exec("insert into rules(name,keywords,match_all,tags,correspondent,doc_type,enabled) values(?,?,?,?,?,?,?)", in.args()...)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	id, _ := res.LastInsertId()
	writeJSON(w, 200, queryMaps(DB, "select * from rules where id=?", id)[0])
}

func (s *Server) updateRule(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	in, ok := readRule(w, r)
	if !ok {
		return
	}
	if len(queryMaps(DB, "select 1 from rules where id=?", id)) == 0 {
		httpErr(w, 404, "Not Found")
		return
	}
	if _, err := DB.Exec("update rules set name=?,keywords=?,match_all=?,tags=?,correspondent=?,doc_type=?,enabled=? where id=?", append(in.args(), id)...); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, queryMaps(DB, "select * from rules where id=?", id)[0])
}

func (s *Server) deleteRule(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	_, _ = DB.Exec("delete from rules where id=?", id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) applyRules(w http.ResponseWriter, r *http.Request) {
	qp := r.URL.Query()
	var ruleID int64
	if v := qp.Get("rule_id"); v != "" {
		ruleID, _ = strconv.ParseInt(v, 10, 64)
	}
	dry := true
	if v := qp.Get("dry_run"); v != "" {
		dry = truthy(v)
	}
	var res ApplyResult
	_ = tx(DB, func(t *sql.Tx) error {
		res = applyExisting(t, ruleID, dry, truthy(qp.Get("overwrite")), 0)
		if !dry {
			label := "all"
			if ruleID != 0 {
				label = strconv.FormatInt(ruleID, 10)
			}
			logEvent(t, nil, "rule "+label, "rules applied", fmt.Sprintf("%d documents changed", res.Changed))
		}
		return nil
	})
	writeJSON(w, 200, res)
}

// ---------------------------------------------------------------- bulk
func (s *Server) bulk(w http.ResponseWriter, r *http.Request) {
	var b struct {
		IDs        []int64  `json:"ids"`
		AddTags    []string `json:"add_tags"`
		RemoveTags []string `json:"remove_tags"`
		Reviewed   *bool    `json:"reviewed"`
		Shredded   bool     `json:"shredded"`
		AddToColl  int64    `json:"add_collection"`
		RemoveColl int64    `json:"remove_collection"`
	}
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		httpErr(w, 422, "bad JSON")
		return
	}
	seen := map[int64]bool{}
	var ids []int64
	for _, i := range b.IDs {
		if !seen[i] && len(ids) < 500 {
			seen[i] = true
			ids = append(ids, i)
		}
	}
	done := 0
	skipped := []map[string]any{}
	err := tx(DB, func(t *sql.Tx) error {
		lb := lastBackup(t)
		for _, i := range ids {
			rows := queryMaps(t, "select title from documents where id=?", i)
			if len(rows) == 0 {
				continue
			}
			title := str(rows[0]["title"])
			if b.Shredded {
				d, _ := docDict(t, i, false)
				a := shredOf(d, lb)
				if a.Verdict != "ready" {
					why := a.Verdict
					if len(a.Reasons) > 0 {
						why = a.Reasons[0]
					}
					skipped = append(skipped, map[string]any{"id": i, "title": title, "why": why})
					continue
				}
				_, _ = t.Exec("update documents set physical='shredded', physical_at=? where id=?", nowStr(), i)
				logEvent(t, &i, title, "paper shredded", "bulk: all checks passed")
			}
			if b.Reviewed != nil {
				v := 0
				if *b.Reviewed {
					v = 1
				}
				_, _ = t.Exec("update documents set reviewed=? where id=?", v, i)
			}
			if b.AddToColl != 0 {
				addToCollection(t, b.AddToColl, i)
			}
			if b.RemoveColl != 0 {
				_, _ = t.Exec("delete from collection_documents where collection_id=? and document_id=?", b.RemoveColl, i)
			}
			for _, tg := range b.AddTags {
				_ = addTag(t, i, tg)
			}
			for _, tg := range b.RemoveTags {
				_, _ = t.Exec("delete from document_tags where document_id=? and tag_id in (select id from tags where name=? collate nocase)", i, strings.TrimSpace(tg))
			}
			if len(b.AddTags) > 0 || len(b.RemoveTags) > 0 || b.Reviewed != nil {
				_ = reindex(t, i)
			}
			done++
		}
		return nil
	})
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	if len(b.AddTags) > 0 || len(b.RemoveTags) > 0 {
		for _, i := range ids {
			mirrorSafely(i)
		}
	}
	writeJSON(w, 200, map[string]any{"done": done, "skipped": skipped})
}

// ---------------------------------------------------------------- suggest
func likeEscape(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s) + "%"
}

func (s *Server) suggest(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) < 2 {
		writeJSON(w, 200, map[string]any{"senders": []string{}, "tags": []string{}, "types": []string{}, "docs": []string{}})
		return
	}
	like := likeEscape(q)
	names := func(query string) []string {
		out := []string{}
		for _, r := range queryMaps(DB, query, like) {
			out = append(out, str(r["name"]))
		}
		return out
	}
	types := []string{}
	for _, t := range allTypes {
		if strings.Contains(strings.ToLower(t), strings.ToLower(q)) && len(types) < 3 {
			types = append(types, t)
		}
	}
	writeJSON(w, 200, map[string]any{
		"senders": names(`select name from correspondents where name like ? escape '\' order by name limit 4`),
		"tags":    names(`select name from tags where name like ? escape '\' order by name limit 4`),
		"types":   types,
		"docs":    queryMaps(DB, `select id,title from documents where title like ? escape '\' order by added desc limit 4`, like),
	})
}

func (s *Server) suggestRule(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	rows := queryMaps(DB, "select title,original_name,content from documents where id=?", id)
	if len(rows) == 0 {
		httpErr(w, 404, "Document not found")
		return
	}
	d, _ := docDict(DB, id, false)
	name := strings.TrimSpace(str(d["correspondent"]))
	if len([]rune(name)) < 3 {
		writeJSON(w, 200, nil)
		return
	}
	pat := wordPat(name)
	hay := haystack(str(rows[0]["title"]), str(rows[0]["original_name"]), str(rows[0]["content"]))
	if !pat.MatchString(hay) {
		writeJSON(w, 200, nil)
		return
	}
	for _, rl := range loadRules(DB, 0) {
		for _, p := range rl.Pats {
			if p.String() == pat.String() {
				writeJSON(w, 200, nil)
				return
			}
		}
	}
	others := 0
	for _, o := range queryMaps(DB, "select title,original_name,substr(content,1,60000) content from documents where id!=?", id) {
		if pat.MatchString(haystack(str(o["title"]), str(o["original_name"]), str(o["content"]))) {
			others++
		}
	}
	var tags []string
	if ts, ok := d["tags"].([]string); ok {
		for _, t := range ts {
			if t != "Sensitive" && t != "Needs OCR" {
				tags = append(tags, t)
			}
		}
	}
	dtp := str(d["doc_type"])
	if dtp == "Other" {
		dtp = ""
	}
	writeJSON(w, 200, map[string]any{"keyword": name, "correspondent": name, "doc_type": dtp,
		"tags": strings.Join(tags, ", "), "also_matches": others})
}
