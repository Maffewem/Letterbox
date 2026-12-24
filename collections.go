package main

import (
	"archive/zip"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// A collection groups documents that belong together (a house purchase, a car, a tax return).
// A document can be in several. An import *batch* is a collection made from a zip upload: its
// documents are held back from the main library until you press "Finished sorting".

// heldSQL is true for documents sitting in an import batch that is not sorted yet.
const heldSQL = `exists(select 1 from collection_documents hcd join collections hc on hc.id=hcd.collection_id
	where hcd.document_id=%s.id and hc.kind='batch' and hc.sorted_at is null)`

func held(alias string) string { return fmt.Sprintf(heldSQL, alias) }

func uniqueCollectionName(q Q, base string) string {
	name := base
	for i := 2; ; i++ {
		if len(queryMaps(q, "select 1 from collections where name=? collate nocase", name)) == 0 {
			return name
		}
		name = fmt.Sprintf("%s (%d)", base, i)
	}
}

func createCollection(q Q, name, kind, note string, owner int64) (int64, error) {
	r, err := q.Exec("insert into collections(name,kind,note,created,owner_id) values(?,?,?,?,nullif(?,0))", name, kind, note, nowStr(), owner)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func addToCollection(q Q, cid, docID int64) {
	_, _ = q.Exec("insert or ignore into collection_documents values(?,?)", cid, docID)
}

func collectionsOf(q Q, docID int64) []map[string]any {
	out := []map[string]any{}
	for _, r := range queryMaps(q, `select c.id, c.name, c.kind, c.sorted_at from collections c
		join collection_documents x on x.collection_id=c.id where x.document_id=? order by c.name`, docID) {
		out = append(out, map[string]any{"id": r["id"], "name": r["name"], "kind": r["kind"], "sorted": r["sorted_at"] != nil || str(r["kind"]) != "batch"})
	}
	return out
}

// collectionList shows uid the collections they made, plus any holding a document they can see.
func collectionList(q Q, uid int64) []map[string]any {
	today := time.Now().Format("2006-01-02")
	having := ""
	if uid != 0 {
		having = fmt.Sprintf("having c.owner_id=%d or count(d.id)>0", uid)
	}
	rows := queryMaps(q, `select c.id, c.name, c.kind, c.note, c.created, c.sorted_at,
		count(d.id) n, coalesce(sum(d.reviewed=0),0) unreviewed, coalesce(sum(d.physical!='shredded'),0) paper,
		min(case when d.due_date>=? and d.paid_on is null then d.due_date end) next_due, max(d.added) last_added
		from collections c left join collection_documents x on x.collection_id=c.id
		left join `+docsFor(uid)+` d on d.id=x.document_id and d.archived=0
		group by c.id `+having+` order by c.kind='batch' desc, coalesce(max(d.added), c.created) desc`, today)
	for _, r := range rows {
		r["held"] = str(r["kind"]) == "batch" && r["sorted_at"] == nil
	}
	return rows
}

func (s *Server) listCollections(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, collectionList(DB, uidOf(r)))
}

func (s *Server) createCollectionAPI(w http.ResponseWriter, r *http.Request) {
	var in struct{ Name, Note string }
	if json.NewDecoder(r.Body).Decode(&in) != nil || strings.TrimSpace(in.Name) == "" {
		httpErr(w, 422, "Give the collection a name")
		return
	}
	name := strings.TrimSpace(in.Name)
	if len(queryMaps(DB, "select 1 from collections where name=? collate nocase", name)) > 0 {
		httpErr(w, 409, "A collection called “"+name+"” already exists")
		return
	}
	id, err := createCollection(DB, name, "collection", strings.TrimSpace(in.Note), uidOf(r))
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	logEventBy(DB, uidOf(r), name, "collection created", "")
	writeJSON(w, 200, map[string]any{"id": id, "name": name})
}

func findCollection(uid, id int64) (map[string]any, bool) {
	for _, c := range collectionList(DB, uid) {
		if c["id"] == id {
			return c, true
		}
	}
	return nil, false
}

func collectionByID(r *http.Request) (map[string]any, bool) {
	id, ok := pathID(r)
	if !ok {
		return nil, false
	}
	return findCollection(uidOf(r), id)
}

func (s *Server) getCollection(w http.ResponseWriter, r *http.Request) {
	c, ok := collectionByID(r)
	if !ok {
		httpErr(w, 404, "Collection not found")
		return
	}
	writeJSON(w, 200, c)
}

func (s *Server) patchCollection(w http.ResponseWriter, r *http.Request) {
	c, ok := collectionByID(r)
	if !ok {
		httpErr(w, 404, "Collection not found")
		return
	}
	var in struct {
		Name   *string `json:"name"`
		Note   *string `json:"note"`
		Sorted *bool   `json:"sorted"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		httpErr(w, 422, "bad JSON")
		return
	}
	id := c["id"]
	if in.Name != nil {
		n := strings.TrimSpace(*in.Name)
		if n == "" {
			httpErr(w, 422, "Give the collection a name")
			return
		}
		if len(queryMaps(DB, "select 1 from collections where name=? collate nocase and id!=?", n, id)) > 0 {
			httpErr(w, 409, "A collection called “"+n+"” already exists")
			return
		}
		_, _ = DB.Exec("update collections set name=? where id=?", n, id)
	}
	if in.Note != nil {
		_, _ = DB.Exec("update collections set note=? where id=?", strings.TrimSpace(*in.Note), id)
	}
	if in.Sorted != nil && str(c["kind"]) == "batch" {
		if *in.Sorted {
			_, _ = DB.Exec("update collections set sorted_at=? where id=?", nowStr(), id)
			logEventBy(DB, uidOf(r), str(c["name"]), "batch sorted", "released to the library")
		} else {
			_, _ = DB.Exec("update collections set sorted_at=null where id=?", id)
		}
	}
	s.getCollection(w, r)
}

func (s *Server) deleteCollection(w http.ResponseWriter, r *http.Request) {
	c, ok := collectionByID(r)
	if !ok {
		httpErr(w, 404, "Collection not found")
		return
	}
	if uid := uidOf(r); uid != 0 && len(queryMaps(DB, "select 1 from collections where id=? and owner_id=?", c["id"], uid)) == 0 {
		httpErr(w, 403, "Only the person who made this collection can remove it")
		return
	}
	// Only the grouping goes. Documents in a held batch are released to the library first, never lost.
	_, _ = DB.Exec("delete from collections where id=?", c["id"])
	logEventBy(DB, uidOf(r), str(c["name"]), "collection removed", "documents kept")
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) collectionDocs(w http.ResponseWriter, r *http.Request) {
	c, ok := collectionByID(r)
	if !ok {
		httpErr(w, 404, "Collection not found")
		return
	}
	var in struct {
		IDs    []int64 `json:"ids"`
		Remove bool    `json:"remove"`
	}
	if json.NewDecoder(r.Body).Decode(&in) != nil {
		httpErr(w, 422, "bad JSON")
		return
	}
	n := 0
	for _, i := range in.IDs {
		if !canSee(DB, uidOf(r), i) {
			continue
		}
		if in.Remove {
			_, _ = DB.Exec("delete from collection_documents where collection_id=? and document_id=?", c["id"], i)
			takenOut(DB, uidOf(r), c["id"].(int64), i)
		} else {
			addToCollection(DB, c["id"].(int64), i)
		}
		n++
	}
	writeJSON(w, 200, map[string]any{"done": n})
}

var badNameChars = regexp.MustCompile(`[\\/:*?"<>|\x00-\x1f]+`)

func (s *Server) collectionZip(w http.ResponseWriter, r *http.Request) {
	c, ok := collectionByID(r)
	if !ok {
		httpErr(w, 404, "Collection not found")
		return
	}
	rows := queryMaps(DB, `select d.id, d.title, d.doc_date, d.original_name, d.stored_path from `+docsFor(uidOf(r))+` d
		join collection_documents x on x.document_id=d.id where x.collection_id=? order by coalesce(d.doc_date,d.added)`, c["id"])
	name := strings.Trim(badNameChars.ReplaceAllString(str(c["name"]), "-"), " .-")
	if name == "" {
		name = "collection"
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`.zip"`)
	zw := zip.NewWriter(w)
	defer zw.Close()
	used := map[string]bool{}
	for _, d := range rows {
		ext := strings.ToLower(filepath.Ext(str(d["stored_path"])))
		base := strings.Trim(badNameChars.ReplaceAllString(str(d["title"]), "-"), " .")
		if dd := str(d["doc_date"]); dd != "" {
			base = dd + " - " + base
		}
		fn := base + ext
		for i := 2; used[fn]; i++ {
			fn = fmt.Sprintf("%s (%d)%s", base, i, ext)
		}
		used[fn] = true
		f, err := openStored(filepath.Join(dataDir(), str(d["stored_path"])))
		if err != nil {
			continue
		}
		fw, err := zw.Create(fn)
		if err == nil {
			_, _ = io.Copy(fw, f)
		}
		f.Close()
	}
}

// ---------------------------------------------------------------- zip import
const (
	zipMaxEntries = 1000
	zipMaxEntry   = 150 << 20
	zipMaxTotal   = 2 << 30
)

type zipSkip struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// expandZip writes the readable documents of a zip into dir. Junk (folders, __MACOSX, dotfiles) is
// ignored silently; everything else that is left out is reported so nothing disappears unnoticed.
func expandZip(zipPath, dir string) (files []string, names []string, skipped []zipSkip, err error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("not a readable zip file")
	}
	defer zr.Close()
	if len(zr.File) > zipMaxEntries {
		return nil, nil, nil, fmt.Errorf("the zip has %d files; the limit is %d. Split it into smaller zips", len(zr.File), zipMaxEntries)
	}
	var total int64
	for i, f := range zr.File {
		base := filepath.Base(f.Name)
		if f.FileInfo().IsDir() || strings.HasPrefix(base, ".") || strings.Contains(f.Name, "__MACOSX/") || strings.EqualFold(base, "Thumbs.db") {
			continue
		}
		ext := strings.ToLower(filepath.Ext(base))
		switch {
		case ext == ".zip":
			skipped = append(skipped, zipSkip{f.Name, "a zip inside a zip: unzip it and upload it separately"})
			continue
		case !supported(ext):
			skipped = append(skipped, zipSkip{f.Name, "unsupported file type"})
			continue
		case f.UncompressedSize64 > zipMaxEntry:
			skipped = append(skipped, zipSkip{f.Name, "file is larger than 150 MB"})
			continue
		case f.UncompressedSize64 == 0:
			skipped = append(skipped, zipSkip{f.Name, "file is empty"})
			continue
		}
		total += int64(f.UncompressedSize64)
		if total > zipMaxTotal {
			skipped = append(skipped, zipSkip{f.Name, "the zip is too large to unpack in one go"})
			continue
		}
		rc, e := f.Open()
		if e != nil {
			skipped = append(skipped, zipSkip{f.Name, "could not be read (password-protected?)"})
			continue
		}
		p := filepath.Join(dir, fmt.Sprintf("%d%s", i, tidyExt(base)))
		out, e := os.Create(p)
		if e != nil {
			rc.Close()
			return nil, nil, nil, e
		}
		n, e := io.Copy(out, io.LimitReader(rc, zipMaxEntry+1)) // the declared size can lie
		out.Close()
		rc.Close()
		if e != nil || n > zipMaxEntry {
			os.Remove(p)
			skipped = append(skipped, zipSkip{f.Name, "could not be read (damaged or password-protected?)"})
			continue
		}
		files = append(files, p)
		names = append(names, base)
	}
	return files, names, skipped, nil
}

var _ = sql.ErrNoRows
