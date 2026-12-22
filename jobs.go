package main

// Background upload jobs. The upload request only has to receive the files; reading them
// (text extraction, OCR, thumbnails, filing) happens afterwards in a small worker pool, and
// the browser follows each file's stage through GET /api/jobs.

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ingestSlots limits how many files are read at once (poppler and tesseract are separate processes).
var ingestSlots = make(chan struct{}, 4)

// batchInfo describes one zip import once it has been filed.
type batchInfo struct {
	Name    string    `json:"name"`
	ID      int64     `json:"id"`
	Added   int       `json:"added"`
	Dup     int       `json:"duplicates"`
	Failed  int       `json:"failed"`
	Skipped []zipSkip `json:"skipped"`
	Error   string    `json:"error,omitempty"`
}

type jobItem struct {
	ID       int        `json:"id"`
	Name     string     `json:"name"`
	Stage    string     `json:"stage"` // queued | preparing | unpacking | reading | filing | done | duplicate | error
	DocID    int64      `json:"doc_id,omitempty"`
	Error    string     `json:"error,omitempty"`
	Zip      bool       `json:"zip,omitempty"`
	Total    int        `json:"total,omitempty"`    // zip: files found inside
	Finished int        `json:"finished,omitempty"` // zip: files already read
	Batch    *batchInfo `json:"batch,omitempty"`
	Similar  string     `json:"similar,omitempty"` // title of a document this looks like a copy of

	paths            []string
	enhance, combine bool
	parent           *jobItem
}

type Job struct {
	ID      string
	Created time.Time
	owner   int64 // who uploaded

	mu       sync.Mutex
	items    []*jobItem
	children []*jobItem // files unpacked from zips; summarised on their zip's row
	done     bool
	dir      string
	wg       sync.WaitGroup
	// collection, when set, is where everything in this job is filed as it is read (no held import batch)
	collection     int64
	collectionName string
}

var (
	jobsMu sync.Mutex
	jobs   = map[string]*Job{}
)

func newJobID() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func registerJob(j *Job) {
	jobsMu.Lock()
	defer jobsMu.Unlock()
	for id, o := range jobs { // forget finished jobs after half an hour
		o.mu.Lock()
		old := o.done && time.Since(o.Created) > 30*time.Minute
		o.mu.Unlock()
		if old {
			delete(jobs, id)
		}
	}
	jobs[j.ID] = j
}

func (j *Job) set(it *jobItem, stage string) {
	j.mu.Lock()
	it.Stage = stage
	j.mu.Unlock()
}

func (j *Job) snapshot() map[string]any {
	j.mu.Lock()
	defer j.mu.Unlock()
	items := make([]jobItem, 0, len(j.items))
	var batches []batchInfo
	for _, it := range j.items {
		c := *it
		if it.Batch != nil { // copy: the workers keep changing the original after we let go of the lock
			b := *it.Batch
			b.Skipped = append([]zipSkip{}, it.Batch.Skipped...)
			c.Batch = &b
		}
		if it.Zip {
			c.Total, c.Finished = 0, 0
			for _, ch := range j.children {
				if ch.parent == it {
					c.Total++
					if ch.Stage == "done" || ch.Stage == "duplicate" || ch.Stage == "error" {
						c.Finished++
					}
				}
			}
			if c.Batch != nil && j.done && j.collection == 0 {
				batches = append(batches, *c.Batch)
			}
		}
		items = append(items, c)
	}
	return map[string]any{"id": j.ID, "done": j.done, "items": items, "batches": batches, "collection": j.collection, "collection_name": j.collectionName}
}

// start runs the job in the background. The caller has already written every file into j.dir.
func (j *Job) start() {
	registerJob(j)
	go func() {
		for _, it := range j.items {
			ingestSlots <- struct{}{} // keep upload order: the next file waits for a free slot
			j.wg.Add(1)
			go func(it *jobItem) {
				defer j.wg.Done()
				j.process(it)
			}(it)
		}
		j.wg.Wait()
		j.finishBatches()
		_ = os.RemoveAll(j.dir)
		j.mu.Lock()
		j.done = true
		j.mu.Unlock()
	}()
}

// process handles one file. It owns an ingest slot on entry and always releases it.
func (j *Job) process(it *jobItem) {
	released := false
	release := func() {
		if !released {
			released = true
			<-ingestSlots
		}
	}
	defer release()
	defer func() { // a crash in one file must not take the server (or the rest of the job) down
		if r := recover(); r != nil {
			j.mu.Lock()
			it.Stage, it.Error = "error", fmt.Sprint("could not read this file: ", r)
			j.mu.Unlock()
		}
	}()

	if it.Zip {
		j.unpackZip(it, release)
		return
	}
	paths, name := it.paths, it.Name
	if it.enhance || it.combine {
		j.set(it, "preparing")
		for i, p := range paths { // iPhone photos first become JPEG, so they can be tidied and combined
			if heicExt[strings.ToLower(filepath.Ext(p))] {
				q, err := heicToJPEG(p, j.dir)
				if err != nil {
					j.mu.Lock()
					it.Stage, it.Error = "error", "Could not read this HEIC photo: "+err.Error()
					j.mu.Unlock()
					return
				}
				paths[i] = q
				if len(paths) == 1 {
					name = strings.TrimSuffix(name, filepath.Ext(name)) + ".jpg"
				}
			}
		}
		if it.enhance { // camera scans: straighten, crop to the page, even out the light
			for i, p := range paths {
				if imageExt[strings.ToLower(filepath.Ext(p))] {
					q := strings.TrimSuffix(p, filepath.Ext(p)) + "-clean.jpg"
					if cleanPhoto(p, q) == nil { // never lose a scan because tidying failed
						paths[i] = q
						if len(paths) == 1 {
							name = strings.TrimSuffix(name, filepath.Ext(name)) + ".jpg"
						}
					}
				}
			}
		}
		if it.combine && len(paths) > 0 {
			merged := filepath.Join(j.dir, fmt.Sprintf("combined-%d.pdf", it.ID))
			if err := imagesToPDF(paths, merged); err != nil {
				j.mu.Lock()
				it.Stage, it.Error = "error", err.Error()
				j.mu.Unlock()
				return
			}
			paths = []string{merged}
		}
	}
	j.ingest(it, paths[0], name)
}

// ingest reads and files one path, recording the outcome on the item.
func (j *Job) ingest(it *jobItem, path, name string) {
	j.set(it, "reading")
	res, err := ingestFileStage(path, name, "upload", j.owner, func(s string) { j.set(it, s) })
	similar := ""
	if err == nil && !res.Duplicate {
		if l := similarDocs(DB, res.ID, j.owner); len(l) > 0 {
			similar = str(l[0]["title"])
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	var ie IngestError
	switch {
	case err == nil:
		it.DocID, it.Similar = res.ID, similar
		if j.collection != 0 { // dropped onto a collection: file it there, even if it was already stored
			addToCollection(DB, j.collection, res.ID)
		}
		if res.Duplicate {
			it.Stage = "duplicate"
		} else {
			it.Stage = "done"
		}
	case asIngestErr(err, &ie):
		it.Stage, it.Error = "error", ie.Msg
	default:
		it.Stage, it.Error = "error", err.Error()
	}
}

func (j *Job) unpackZip(it *jobItem, release func()) {
	bi := &batchInfo{Name: it.Name, Skipped: []zipSkip{}}
	j.mu.Lock()
	it.Batch, it.Stage = bi, "unpacking"
	j.mu.Unlock()
	dir := filepath.Join(j.dir, fmt.Sprintf("zip%d", it.ID))
	_ = os.MkdirAll(dir, 0o755)
	paths, names, sk, err := expandZip(it.paths[0], dir)
	fail := func(msg string) {
		j.mu.Lock()
		bi.Error, it.Stage, it.Error = msg, "error", msg
		j.mu.Unlock()
	}
	if sk != nil {
		j.mu.Lock()
		bi.Skipped = sk
		j.mu.Unlock()
	}
	switch {
	case err != nil:
		fail(err.Error())
		return
	case len(paths) == 0:
		fail("no documents found in this zip")
		return
	}
	kids := make([]*jobItem, len(paths))
	j.mu.Lock()
	for i := range paths {
		kids[i] = &jobItem{ID: 1000*(it.ID+1) + i, Name: names[i], Stage: "queued", parent: it}
		j.children = append(j.children, kids[i])
	}
	it.Stage = "reading"
	j.mu.Unlock()
	release() // the unpacking is done; the files inside queue for slots like any others
	for i, k := range kids {
		ingestSlots <- struct{}{}
		j.wg.Add(1) // this item still holds the group open, so Wait cannot return early
		go func(k *jobItem, p string) {
			defer j.wg.Done()
			defer func() { <-ingestSlots }()
			defer func() {
				if r := recover(); r != nil {
					j.mu.Lock()
					k.Stage, k.Error = "error", fmt.Sprint("could not read this file: ", r)
					j.mu.Unlock()
				}
			}()
			j.ingest(k, p, k.Name)
		}(k, paths[i])
	}
}

// finishBatches puts each zip's new documents into a held "Import:" batch once every file has been read.
func (j *Job) finishBatches() {
	for _, it := range j.items {
		if !it.Zip || it.Batch == nil || it.Batch.Error != "" {
			continue
		}
		bi := it.Batch
		if j.collection != 0 { // the files went straight into the chosen collection
			j.mu.Lock()
			for _, k := range j.children {
				if k.parent != it {
					continue
				}
				switch k.Stage {
				case "error":
					bi.Failed++
					bi.Skipped = append(bi.Skipped, zipSkip{k.Name, k.Error})
				case "duplicate":
					bi.Dup++
				case "done":
					bi.Added++
				}
			}
			bi.ID, bi.Name = j.collection, j.collectionName
			it.Stage = "done"
			if bi.Added+bi.Dup == 0 {
				bi.Error = "nothing in this zip could be added"
				it.Stage, it.Error = "error", bi.Error
			}
			j.mu.Unlock()
			continue
		}
		var ids []int64
		j.mu.Lock()
		for _, k := range j.children {
			if k.parent != it {
				continue
			}
			switch k.Stage {
			case "error":
				bi.Failed++
				bi.Skipped = append(bi.Skipped, zipSkip{k.Name, k.Error})
			case "duplicate":
				bi.Dup++
			case "done":
				ids = append(ids, k.DocID)
			}
		}
		bi.Added = len(ids)
		j.mu.Unlock()
		if len(ids) == 0 {
			j.mu.Lock()
			bi.Error = "everything in this zip was already in Letterbox"
			it.Stage, it.Error = "error", bi.Error
			j.mu.Unlock()
			continue
		}
		label := strings.TrimSuffix(bi.Name, filepath.Ext(bi.Name))
		err := tx(DB, func(t *sql.Tx) error {
			name := uniqueCollectionName(t, "Import: "+label+" · "+time.Now().Format("2 Jan 2006"))
			cid, err := createCollection(t, name, "batch", fmt.Sprintf("From %s, %s", bi.Name, time.Now().Format("2 Jan 2006 15:04")), j.owner)
			if err != nil {
				return err
			}
			j.mu.Lock()
			bi.ID, bi.Name = cid, name
			j.mu.Unlock()
			for _, id := range ids {
				addToCollection(t, cid, id)
			}
			logEventBy(t, j.owner, name, "zip imported", fmt.Sprintf("%d added, %d already stored, %d left out", len(ids), bi.Dup, len(bi.Skipped)))
			return nil
		})
		j.mu.Lock()
		if err != nil {
			bi.Error, it.Stage, it.Error = err.Error(), "error", err.Error()
		} else {
			it.Stage = "done"
		}
		j.mu.Unlock()
	}
}

// ---------------------------------------------------------------- API
func (s *Server) listJobs(w http.ResponseWriter, r *http.Request) {
	want := map[string]bool{}
	for _, id := range strings.Split(r.URL.Query().Get("ids"), ",") {
		if id != "" {
			want[id] = true
		}
	}
	activeOnly := truthy(r.URL.Query().Get("active"))
	out := []map[string]any{}
	jobsMu.Lock()
	list := make([]*Job, 0, len(jobs))
	for _, j := range jobs {
		list = append(list, j)
	}
	jobsMu.Unlock()
	for _, j := range list {
		if j.owner != uidOf(r) || len(want) > 0 && !want[j.ID] {
			continue
		}
		snap := j.snapshot()
		if activeOnly && snap["done"] == true {
			continue
		}
		out = append(out, snap)
	}
	writeJSON(w, 200, map[string]any{"jobs": out})
}

func (s *Server) getJob(w http.ResponseWriter, r *http.Request) {
	jobsMu.Lock()
	j := jobs[r.PathValue("id")]
	jobsMu.Unlock()
	if j == nil || j.owner != uidOf(r) {
		httpErr(w, 404, "no such upload (it may have finished a while ago)")
		return
	}
	writeJSON(w, 200, j.snapshot())
}
