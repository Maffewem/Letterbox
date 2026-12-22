package main

// The deep read. Uploads are skimmed first (see extractQuick) so a document is filed within seconds; this
// worker then re-reads documents that still need it (scanned pages, full resolution) one at a time, only
// while no upload is being read, and updates the text, search index and, where you have not changed them,
// the details Letterbox filled in.

import (
	"database/sql"
	"path/filepath"
	"time"
)

var deepKick = make(chan struct{}, 1)

func kickDeep() {
	select {
	case deepKick <- struct{}{}:
	default:
	}
}

func startDeepWorker(stop <-chan struct{}) {
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			default:
			}
			if len(ingestSlots) > 0 { // uploads come first
				select {
				case <-stop:
					return
				case <-time.After(1500 * time.Millisecond):
				}
				continue
			}
			if deepReadOne() {
				continue
			}
			select {
			case <-stop:
				return
			case <-deepKick:
			case <-t.C:
			}
		}
	}()
}

// deepReadOne reads the oldest document waiting for it. It reports whether there was one.
func deepReadOne() bool {
	rows := queryMaps(DB, "select id,title,stored_path,reviewed,edited from documents where deep=1 order by id limit 1")
	if len(rows) == 0 {
		return false
	}
	id, _ := rows[0]["id"].(int64)
	title := str(rows[0]["title"])
	edited := rows[0]["edited"] == int64(1)
	var ex Extracted
	p, cleanup, err := plainPath(filepath.Join(dataDir(), str(rows[0]["stored_path"])))
	if err == nil {
		ex, err = extractText(p)
		cleanup()
	}
	err2 := tx(DB, func(t *sql.Tx) error {
		if err != nil || ex.Partial { // could not do better: keep the skim and stop retrying
			_, e := t.Exec("update documents set deep=0 where id=?", id)
			logEvent(t, &id, title, "deep read failed", "kept the quick read")
			return e
		}
		if _, e := t.Exec("update documents set content=?,pages=?,ocr_method=?,deep=0 where id=?", ex.Text, ex.Pages, ex.Method, id); e != nil {
			return e
		}
		if e := indexKeys(t, id); e != nil {
			return e
		}
		if !edited { // nothing typed by the user yet: refresh the details from the better text
			if e := reanalyseDoc(t, id); e != nil {
				return e
			}
		} else {
			applyExisting(t, 0, false, false, id) // rules may now match; never overwrite
			if e := reindex(t, id); e != nil {
				return e
			}
		}
		logEvent(t, &id, title, "read in detail", ex.Method)
		return nil
	})
	if err2 != nil { // never loop on a document that cannot be updated
		_, _ = DB.Exec("update documents set deep=0 where id=?", id)
	}
	mirrorSafely(id)
	return true
}
