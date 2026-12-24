package main

import (
	"bytes"
	"encoding/base64"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func sendScan(h http.Handler, body []byte) *httptest.ResponseRecorder {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, _ := mw.CreateFormFile("file", "Scanned Document.pdf")
	fw.Write(body)
	mw.Close()
	r := httptest.NewRequest("POST", "/api/scan/pages", &buf)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestPhoneScanBecomesPages(t *testing.T) {
	if _, err := exec.LookPath("pdftoppm"); err != nil {
		t.Skip("poppler unavailable")
	}
	h, dir := setup(t), t.TempDir()
	var jpgs []string
	for i := 0; i < 11; i++ { // over ten, so page order is really tested; each page has its own shape
		p := filepath.Join(dir, itoa(i)+".jpg")
		if err := writeTestJPEG(p, 600+40*i, 1200); err != nil {
			t.Fatal(err)
		}
		jpgs = append(jpgs, p)
	}
	pdf := filepath.Join(dir, "scan.pdf")
	if err := imagesToPDF(jpgs, pdf); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(pdf)
	b = append(b, bytes.Repeat([]byte("%"), 2<<20)...) // real scans are over the 1 MB limit other requests have
	w := sendScan(h, b)
	var out struct{ Pages []string }
	if err := jsonInto(w, &out); err != nil || w.Code != 200 || len(out.Pages) != 11 {
		t.Fatal(w.Code, err, len(out.Pages), w.Body.String()[:min(200, w.Body.Len())])
	}
	last := 0
	for i, p := range out.Pages {
		raw, err := base64.StdEncoding.DecodeString(p)
		if err != nil {
			t.Fatal(err)
		}
		c, err := jpeg.DecodeConfig(bytes.NewReader(raw))
		if err != nil || c.Height < 2300 {
			t.Fatal("page", i+1, c, err)
		}
		if c.Width < last {
			t.Fatal("page", i+1, "is out of order")
		}
		last = c.Width
	}
	if _, m := call(h, "GET", "/api/documents", nil); m["total"] != nil && m["total"].(float64) != 0 {
		t.Fatal("a scan was stored before it was checked")
	}
	if left, _ := filepath.Glob(filepath.Join(sub("tmp"), "scan*")); len(left) != 0 {
		t.Fatal("left behind", left)
	}
	if w := sendScan(h, []byte("not a pdf")); w.Code != 422 {
		t.Fatal(w.Code, w.Body)
	}
}
