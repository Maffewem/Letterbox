package main

import (
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// waitJob follows a background upload job to the end and returns {results, batches, job},
// results being one entry per top-level file in upload order.
func waitJob(h http.Handler, started map[string]any) map[string]any {
	id, _ := started["id"].(string)
	var snap map[string]any
	for i := 0; i < 600; i++ {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest("GET", "/api/jobs/"+id, nil))
		snap = nil
		_ = json.Unmarshal(rec.Body.Bytes(), &snap)
		if snap != nil && snap["done"] == true {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	results := []any{}
	items, _ := snap["items"].([]any)
	for _, x := range items {
		it := x.(map[string]any)
		r := map[string]any{"name": it["name"]}
		switch it["stage"] {
		case "error":
			r["error"] = it["error"]
		case "duplicate":
			r["id"], r["duplicate"] = it["doc_id"], true
		default:
			r["id"], r["duplicate"] = it["doc_id"], false
		}
		results = append(results, r)
	}
	return map[string]any{"results": results, "batches": snap["batches"], "job": snap}
}

func itoa(i int) string { return strconv.Itoa(i) }

func writeTestJPEG(path string, w, h int) error {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{235, 235, 230, 255}
			if y%60 < 6 && x > 100 && x < w-100 {
				c = color.RGBA{30, 30, 30, 255}
			}
			img.Set(x, y, c)
		}
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return jpeg.Encode(f, img, nil)
}

func exec_pdfinfo(p string) (string, error) {
	out, err := run(10e9, "pdfinfo", p)
	return string(out), err
}

func TestCleanPhotoRuns(t *testing.T) {
	d := t.TempDir()
	src, dst := d+"/a.jpg", d+"/b.jpg"
	if err := writeTestJPEG(src, 800, 1100); err != nil {
		t.Fatal(err)
	}
	if err := cleanPhoto(src, dst); err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(dst); err != nil || st.Size() == 0 {
		t.Fatal("no output")
	}
	_ = strings.TrimSpace
}

// callList is call for endpoints that answer with a JSON array.
func callList(h http.Handler, path string) (int, []map[string]any) {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	var out []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func jsonInto(w *httptest.ResponseRecorder, v any) error { return json.Unmarshal(w.Body.Bytes(), v) }
