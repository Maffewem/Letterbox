package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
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

func uploadInto(h http.Handler, collection int, name, text string) map[string]any {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("collection", itoa(collection))
	fw, _ := mw.CreateFormFile("files", name)
	fw.Write([]byte(text))
	mw.Close()
	req := httptest.NewRequest("POST", "/api/documents", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if rec.Code != 202 {
		return map[string]any{"code": float64(rec.Code)}
	}
	return waitJob(h, out)
}

func TestRuleFilesIntoCollection(t *testing.T) {
	h := setup(t)
	old := upload(h, "old.txt", samples["gas"]) // stored before the rule exists
	code, _ := call(h, "POST", "/api/rules", map[string]any{"name": "Car", "keywords": "british gas, hire purchase", "collection": "Car"})
	if code != 200 {
		t.Fatalf("rule with only a collection should be allowed: %d", code)
	}
	fin := upload(h, "agreement.txt", "Hire Purchase Agreement\nCash price £18,500\nRepresentative APR 7.9%\nTotal amount payable £22,190")
	_, cs := callList(h, "/api/collections")
	if len(cs) != 1 || cs[0]["name"] != "Car" {
		t.Fatalf("the rule should create the Car collection: %v", cs)
	}
	cid := int(cs[0]["id"].(float64))
	if _, l := call(h, "GET", "/api/documents?collection="+itoa(cid), nil); l["total"].(float64) != 1 {
		t.Fatalf("new document should be filed in Car: %v", l["total"])
	}
	// applying to existing documents files the earlier one too, and doing it twice changes nothing more
	_, a := call(h, "POST", "/api/rules/apply?dry_run=false", nil)
	if a["changed"].(float64) != 1 {
		t.Fatalf("one stored document should be filed: %v", a)
	}
	_, a = call(h, "POST", "/api/rules/apply?dry_run=false", nil)
	if a["changed"].(float64) != 0 {
		t.Fatalf("second run should change nothing: %v", a)
	}
	if _, l := call(h, "GET", "/api/documents?collection="+itoa(cid), nil); l["total"].(float64) != 2 {
		t.Fatal("both documents should now be in Car")
	}
	_ = old
	_ = fin
}

func TestUploadIntoCollectionAndZip(t *testing.T) {
	h := setup(t)
	_, c := call(h, "POST", "/api/collections", map[string]any{"name": "House purchase"})
	cid := int(c["id"].(float64))
	r := uploadInto(h, cid, "p60.txt", samples["p60"])
	if r["code"] != nil || r["results"].([]any)[0].(map[string]any)["id"] == nil {
		t.Fatalf("%v", r)
	}
	// the same file dropped again is not stored twice but is still in the collection
	r = uploadInto(h, cid, "p60-again.txt", samples["p60"])
	if r["results"].([]any)[0].(map[string]any)["duplicate"] != true {
		t.Fatalf("%v", r)
	}
	if _, l := call(h, "GET", "/api/documents?collection="+itoa(cid), nil); l["total"].(float64) != 1 {
		t.Fatalf("one document in the collection: %v", l["total"])
	}
	// a zip dropped on a collection goes straight in: no held import batch
	var zb bytes.Buffer
	zw := zip.NewWriter(&zb)
	w, _ := zw.Create("a/gas.txt")
	w.Write([]byte(samples["gas"]))
	zw.Close()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("collection", itoa(cid))
	fw, _ := mw.CreateFormFile("files", "pack.zip")
	fw.Write(zb.Bytes())
	mw.Close()
	req := httptest.NewRequest("POST", "/api/documents", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var started map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &started)
	out := waitJob(h, started)
	if bs, _ := out["batches"].([]any); len(bs) != 0 {
		t.Fatalf("no import batch expected: %v", out["batches"])
	}
	if _, l := call(h, "GET", "/api/documents?collection="+itoa(cid), nil); l["total"].(float64) != 2 {
		t.Fatalf("zip contents should be in the collection: %v", l["total"])
	}
	_, cs := callList(h, "/api/collections")
	if len(cs) != 1 {
		t.Fatalf("no extra collection should appear: %v", cs)
	}
	if code := uploadInto(h, 9999, "x.txt", "hello")["code"]; code != float64(404) {
		t.Fatalf("unknown collection should be refused: %v", code)
	}
}

// scannedPDF makes a PDF with n image-only pages (no text layer), like a scanner would.
func scannedPDF(t *testing.T, n int) []byte {
	t.Helper()
	d := t.TempDir()
	var ps []string
	for i := 0; i < n; i++ {
		p := d + "/p" + itoa(i) + ".jpg"
		if err := writeTestJPEG(p, 600, 800); err != nil {
			t.Fatal(err)
		}
		ps = append(ps, p)
	}
	out := d + "/scan.pdf"
	if err := imagesToPDF(ps, out); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	return b
}

func uploadBytes(h http.Handler, name string, b []byte) map[string]any {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("files", name)
	fw.Write(b)
	mw.Close()
	req := httptest.NewRequest("POST", "/api/documents", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return waitJob(h, out)["results"].([]any)[0].(map[string]any)
}

func TestSkimThenDeepRead(t *testing.T) {
	h := setup(t)
	ocrOn, ocrFn := ocrAvailable, ocrFile
	t.Cleanup(func() { ocrAvailable, ocrFile = ocrOn, ocrFn })
	calls := 0
	ocrAvailable = func() bool { return true }
	ocrFile = func(string) (string, error) {
		calls++
		if calls == 1 {
			return "Thames Water bill\nDate of issue 3 May 2026\nTotal £42.00\nsewerage water supply", nil
		}
		return "second page marker zebra", nil
	}
	r := uploadBytes(h, "scan.pdf", scannedPDF(t, 3))
	id := int64(r["id"].(float64))
	if calls != 1 {
		t.Fatalf("the skim should OCR exactly one page, did %d", calls)
	}
	row := queryMaps(DB, "select content,deep,pages from documents where id=?", id)[0]
	if row["deep"] != int64(1) || strings.Contains(str(row["content"]), "zebra") || !strings.Contains(str(row["content"]), "Thames") {
		t.Fatalf("after the skim: %v", row)
	}
	if _, m := call(h, "GET", "/api/meta", nil); m["deep_pending"].(float64) != 1 {
		t.Fatalf("deep_pending: %v", m["deep_pending"])
	}
	if !deepReadOne() {
		t.Fatal("a document was waiting")
	}
	row = queryMaps(DB, "select content,deep,pages from documents where id=?", id)[0]
	if row["deep"] != int64(0) || !strings.Contains(str(row["content"]), "zebra") || row["pages"] != int64(3) {
		t.Fatalf("after the deep read: %v", row)
	}
	if deepReadOne() {
		t.Fatal("nothing should be left")
	}
	if _, l := call(h, "GET", "/api/documents?q=zebra", nil); l["total"].(float64) != 1 {
		t.Fatal("the deeper text should be searchable")
	}
}

func TestDeepReadKeepsYourEdits(t *testing.T) {
	h := setup(t)
	ocrOn, ocrFn := ocrAvailable, ocrFile
	t.Cleanup(func() { ocrAvailable, ocrFile = ocrOn, ocrFn })
	ocrAvailable = func() bool { return true }
	ocrFile = func(string) (string, error) {
		return "Thames Water bill\nDate of issue 3 May 2026\nTotal £42.00\nsewerage water supply", nil
	}
	r := uploadBytes(h, "scan.pdf", scannedPDF(t, 1))
	id := itoa(int(r["id"].(float64)))
	call(h, "PATCH", "/api/documents/"+id, map[string]any{"title": "My own title"})
	deepReadOne()
	_, d := call(h, "GET", "/api/documents/"+id, nil)
	if d["title"] != "My own title" || d["deep"].(float64) != 0 {
		t.Fatalf("edited title must survive the deep read: %v %v", d["title"], d["deep"])
	}
}
