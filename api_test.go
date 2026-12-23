package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func setup(t *testing.T) http.Handler {
	t.Helper()
	t.Setenv("UKDOCS_DATA", t.TempDir())
	t.Setenv("UKDOCS_PASSWORD", "")
	t.Setenv("UKDOCS_MIRROR_DIR", "")
	t.Setenv("UKDOCS_CLOUD_STATUS_FILE", "")
	var err error
	if DB, err = openDB(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { DB.Close() })
	return newServer(indexHTML)
}

func call(h http.Handler, method, path string, body any) (int, map[string]any) {
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func upload(h http.Handler, name, text string) map[string]any {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("files", name)
	fw.Write([]byte(text))
	mw.Close()
	req := httptest.NewRequest("POST", "/api/documents", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return waitJob(h, out)["results"].([]any)[0].(map[string]any)
}

func TestUploadSearchAndDuplicate(t *testing.T) {
	h := setup(t)
	r := upload(h, "p60.txt", samples["p60"])
	if r["duplicate"] != false {
		t.Fatalf("first upload: %v", r)
	}
	if upload(h, "again.txt", samples["p60"])["duplicate"] != true {
		t.Fatal("expected duplicate")
	}
	_, l := call(h, "GET", "/api/documents?q=certificate", nil)
	if l["total"].(float64) != 1 {
		t.Fatalf("search: %v", l)
	}
	if _, l := call(h, "GET", "/api/documents?q=nonsenseword", nil); l["total"].(float64) != 0 {
		t.Fatal("expected no hits")
	}
	res := upload(h, "x.xyz", "hi")
	if res["error"] == nil {
		t.Fatalf("unsupported type should error: %v", res)
	}
}

func TestShredGuardAndFlow(t *testing.T) {
	h := setup(t)
	id := int(upload(h, "p60.txt", samples["p60"])["id"].(float64))
	p := "/api/documents/" + itoa(id)
	code, d := call(h, "PATCH", p, map[string]any{"physical": "shredded"})
	if code != 409 {
		t.Fatalf("shred before checks should 409, got %d %v", code, d)
	}
	call(h, "PATCH", p, map[string]any{"verified": true})
	_, b := call(h, "POST", "/api/backup", nil)
	if code, _ = call(h, "PATCH", p, map[string]any{"physical": "shredded"}); code != 409 {
		t.Fatalf("a backup on the same disk must not be enough, got %d", code)
	}
	send(h, "HEAD", "/api/backups/"+str(b["name"]), nil)
	if code, _ = call(h, "PATCH", p, map[string]any{"physical": "shredded"}); code != 409 {
		t.Fatalf("nothing was downloaded, got %d", code)
	}
	send(h, "GET", "/api/backups/"+str(b["name"]), nil)
	code, d = call(h, "PATCH", p, map[string]any{"physical": "shredded"})
	if code != 200 || d["physical"] != "shredded" {
		t.Fatalf("shred after checks: %d %v", code, d)
	}
	// keep-type documents are never ready, even verified and backed up
	wid := int(upload(h, "will.txt", samples["will"])["id"].(float64))
	call(h, "PATCH", "/api/documents/"+itoa(wid), map[string]any{"verified": true})
	call(h, "POST", "/api/backup", nil)
	if code, _ := call(h, "PATCH", "/api/documents/"+itoa(wid), map[string]any{"physical": "shredded"}); code != 409 {
		t.Fatalf("will must stay protected, got %d", code)
	}
}

func TestRulesAndBulk(t *testing.T) {
	h := setup(t)
	upload(h, "gas.txt", samples["gas"])
	code, _ := call(h, "POST", "/api/rules", map[string]any{"name": "gas", "keywords": "standing charge", "tags": "Home"})
	if code != 200 {
		t.Fatal("create rule")
	}
	_, res := call(h, "POST", "/api/rules/apply?dry_run=false", nil)
	if res["changed"].(float64) != 1 {
		t.Fatalf("apply: %v", res)
	}
	_, l := call(h, "GET", "/api/documents?tag=Home", nil)
	if l["total"].(float64) != 1 {
		t.Fatal("tag not applied")
	}
	if code, _ := call(h, "POST", "/api/rules", map[string]any{"name": "x", "keywords": ""}); code != 422 {
		t.Fatal("empty rule should 422")
	}
	_, b := call(h, "POST", "/api/documents/bulk", map[string]any{"ids": []int{1}, "add_tags": []string{"Bulk"}, "shredded": true})
	if b["done"].(float64) != 0 || len(b["skipped"].([]any)) != 1 {
		t.Fatalf("bulk shred must skip unverified: %v", b)
	}
}

func TestSuggestAndMeta(t *testing.T) {
	h := setup(t)
	upload(h, "gas.txt", samples["gas"])
	_, s := call(h, "GET", "/api/suggest?q=bri", nil)
	if len(s["senders"].([]any)) != 1 {
		t.Fatalf("suggest: %v", s)
	}
	_, m := call(h, "GET", "/api/meta", nil)
	if m["totals"].(map[string]any)["docs"].(float64) != 1 {
		t.Fatalf("meta: %v", m)
	}
}

func TestPhotoAndPDFAssembly(t *testing.T) {
	dir := t.TempDir()
	var jpgs []string
	for i := 0; i < 2; i++ {
		p := dir + "/" + itoa(i) + ".jpg"
		if err := writeTestJPEG(p, 1240, 1754); err != nil {
			t.Fatal(err)
		}
		jpgs = append(jpgs, p)
	}
	out := dir + "/out.pdf"
	if err := imagesToPDF(jpgs, out); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(out)
	if !strings.HasPrefix(string(b), "%PDF-") || strings.Count(string(b), "/Type /Page ") != 2 {
		t.Fatal("bad pdf")
	}
	if _, err := exec_pdfinfo(out); err != nil {
		t.Skip("pdfinfo unavailable")
	}
}

func TestConcurrentUploadsAllLand(t *testing.T) {
	h := setup(t)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for i := 0; i < 24; i++ {
		fw, _ := mw.CreateFormFile("files", "d"+itoa(i)+".txt")
		fw.Write([]byte("Thames Water bill number " + itoa(i) + "\nDate of issue 3 May 2026\nTotal £" + itoa(i+10) + ".00\nsewerage water supply"))
	}
	mw.Close()
	req := httptest.NewRequest("POST", "/api/documents", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 202 {
		t.Fatalf("%d %s", rec.Code, rec.Body.String())
	}
	var started map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &started)
	waitJob(h, started)
	_, m := call(h, "GET", "/api/meta", nil)
	if m["totals"].(map[string]any)["docs"].(float64) != 24 {
		t.Fatalf("lost documents under concurrency: %v", m["totals"])
	}
}

func TestRevisitAndArchive(t *testing.T) {
	h := setup(t)
	id := itoa(int(upload(h, "n.txt", samples["gas"])["id"].(float64)))
	_, d := call(h, "PATCH", "/api/documents/"+id, map[string]any{"review_on": "2020-01-01"})
	if d["review_on"] != "2020-01-01" {
		t.Fatalf("%v", d["review_on"])
	}
	_, m := call(h, "GET", "/api/meta", nil)
	if m["revisit"].(map[string]any)["due"].(float64) != 1 {
		t.Fatal("due count")
	}
	if _, l := call(h, "GET", "/api/documents?revisit=due", nil); l["total"].(float64) != 1 {
		t.Fatal("revisit filter")
	}
	if code, _ := call(h, "PATCH", "/api/documents/"+id, map[string]any{"review_on": "nonsense"}); code != 422 {
		t.Fatal("bad date should 422")
	}
	_, d = call(h, "PATCH", "/api/documents/"+id, map[string]any{"archived": true})
	if d["archived"].(float64) != 1 || d["review_on"] != nil {
		t.Fatalf("archive: %v", d)
	}
	if _, l := call(h, "GET", "/api/documents", nil); l["total"].(float64) != 0 {
		t.Fatal("archived should be hidden")
	}
	if _, l := call(h, "GET", "/api/documents?archived=true", nil); l["total"].(float64) != 1 {
		t.Fatal("archived list")
	}
}
