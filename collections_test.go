package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

func uploadZip(h http.Handler, name string, files map[string]string) map[string]any {
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	for n, c := range files {
		w, _ := zw.Create(n)
		w.Write([]byte(c))
	}
	zw.Close()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("files", name)
	fw.Write(zb.Bytes())
	mw.Close()
	req := httptest.NewRequest("POST", "/api/documents", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return waitJob(h, out)
}

func TestZipImportHeldBatchAndCollections(t *testing.T) {
	h := setup(t)
	r := uploadZip(h, "house-pack.zip", map[string]string{
		"solicitor/p60.txt":        samples["p60"],
		"solicitor/council.txt":    samples["council"],
		"__MACOSX/solicitor/._p60": "junk",
		".DS_Store":                "junk",
		"../../evil.txt":           "path traversal attempt that is just a file",
		"notes/movie.mp4":          "not a document",
		"inner.zip":                "PK",
	})
	bs, _ := r["batches"].([]any)
	if len(bs) != 1 {
		t.Fatalf("want one batch: %v", r)
	}
	b := bs[0].(map[string]any)
	if b["added"].(float64) != 3 {
		t.Fatalf("added: %v", b)
	}
	sk, _ := b["skipped"].([]any)
	if len(sk) != 2 { // the mp4 and the nested zip; junk is ignored silently
		t.Fatalf("skipped should list the mp4 and inner zip only: %v", sk)
	}
	bid := int(b["id"].(float64))
	// held: not in the library, not counted as inbox, but searchable and visible in its own batch
	_, l := call(h, "GET", "/api/documents", nil)
	if l["total"].(float64) != 0 {
		t.Fatalf("held docs leaked into the library: %v", l["total"])
	}
	_, m := call(h, "GET", "/api/meta", nil)
	if m["totals"].(map[string]any)["inbox"].(float64) != 0 || m["held"].(map[string]any)["docs"].(float64) != 3 {
		t.Fatalf("meta: %v %v", m["totals"], m["held"])
	}
	_, l = call(h, "GET", "/api/documents?q=council", nil)
	if l["total"].(float64) != 1 {
		t.Fatalf("search should still find held docs: %v", l["total"])
	}
	_, l = call(h, "GET", "/api/documents?collection="+itoa(bid), nil)
	if l["total"].(float64) != 3 || !l["items"].([]any)[0].(map[string]any)["held"].(bool) {
		t.Fatalf("batch view: %v", l)
	}
	// a second upload of the same zip adds nothing new
	r2 := uploadZip(h, "again.zip", map[string]string{"p60.txt": samples["p60"]})
	if b2 := r2["batches"].([]any)[0].(map[string]any); b2["error"] == nil {
		t.Fatalf("duplicate-only zip should explain itself: %v", b2)
	}
	// finished sorting releases them
	if code, _ := call(h, "PATCH", "/api/collections/"+itoa(bid), map[string]any{"sorted": true}); code != 200 {
		t.Fatal(code)
	}
	_, l = call(h, "GET", "/api/documents", nil)
	if l["total"].(float64) != 3 {
		t.Fatalf("released docs: %v", l["total"])
	}
	_, m = call(h, "GET", "/api/meta", nil)
	if m["totals"].(map[string]any)["inbox"].(float64) != 3 {
		t.Fatalf("released docs should now need checking: %v", m["totals"])
	}

	// manual collection: create, add via bulk, list, zip, delete keeps documents
	code, c := call(h, "POST", "/api/collections", map[string]any{"name": "House purchase"})
	if code != 200 {
		t.Fatal(code, c)
	}
	cid := int(c["id"].(float64))
	if code, _ := call(h, "POST", "/api/collections", map[string]any{"name": "house PURCHASE"}); code != 409 {
		t.Fatalf("duplicate name: %d", code)
	}
	ids := []int64{}
	for _, it := range l["items"].([]any) {
		ids = append(ids, int64(it.(map[string]any)["id"].(float64)))
	}
	call(h, "POST", "/api/documents/bulk", map[string]any{"ids": ids[:2], "add_collection": cid})
	_, list := call(h, "GET", "/api/collections", nil)
	_ = list
	req := httptest.NewRequest("GET", "/api/collections", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var arr []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &arr)
	found := false
	for _, x := range arr {
		if int(x["id"].(float64)) == cid {
			found = true
			if x["n"].(float64) != 2 {
				t.Fatalf("collection count: %v", x)
			}
		}
	}
	if !found {
		t.Fatal("collection missing from list")
	}
	_, d := call(h, "GET", "/api/documents/"+itoa(int(ids[0])), nil)
	if cs, _ := d["collections"].([]any); len(cs) < 1 {
		t.Fatalf("document should list its collections: %v", d["collections"])
	}
	zr := httptest.NewRecorder()
	h.ServeHTTP(zr, httptest.NewRequest("GET", "/api/collections/"+itoa(cid)+"/export.zip", nil))
	z, err := zip.NewReader(bytes.NewReader(zr.Body.Bytes()), int64(zr.Body.Len()))
	if err != nil || len(z.File) != 2 {
		t.Fatalf("export zip: %v %d", err, zr.Body.Len())
	}
	call(h, "DELETE", "/api/collections/"+itoa(cid), nil)
	_, l = call(h, "GET", "/api/documents", nil)
	if l["total"].(float64) != 3 {
		t.Fatalf("deleting a collection must keep documents: %v", l["total"])
	}
}

func TestBadZip(t *testing.T) {
	h := setup(t)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("files", "broken.zip")
	fw.Write([]byte("this is not a zip"))
	mw.Close()
	req := httptest.NewRequest("POST", "/api/documents", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	out = waitJob(h, out)
	b := out["batches"].([]any)[0].(map[string]any)
	if rec.Code != 202 || b["error"] == nil {
		t.Fatalf("bad zip should be reported, not crash: %d %v", rec.Code, out)
	}
}

func TestUploadReturnsAtOnceAndJobIsListed(t *testing.T) {
	h := setup(t)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("files", "gas.txt")
	fw.Write([]byte(samples["gas"]))
	mw.Close()
	req := httptest.NewRequest("POST", "/api/documents", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var started map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &started)
	items, _ := started["items"].([]any)
	if rec.Code != 202 || started["id"] == nil || len(items) != 1 || items[0].(map[string]any)["name"] != "gas.txt" {
		t.Fatalf("upload should answer at once with the job: %d %v", rec.Code, started)
	}
	waitJob(h, started)
	code, l := call(h, "GET", "/api/jobs?ids="+started["id"].(string), nil)
	js, _ := l["jobs"].([]any)
	if code != 200 || len(js) != 1 || js[0].(map[string]any)["items"].([]any)[0].(map[string]any)["stage"] != "done" {
		t.Fatalf("finished job should be listed as done: %v", l)
	}
	if code, _ := call(h, "GET", "/api/jobs/nope", nil); code != 404 {
		t.Fatal("unknown job should be 404")
	}
}
