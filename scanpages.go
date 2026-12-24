package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// A scan made with the phone's own scanner arrives as a PDF. scanPages hands its pages back as pictures so they
// can join the pages taken with the live camera: same tray, same check, same save. Nothing is stored here.
const (
	maxScanPDF   = 100 << 20
	maxScanPages = 40
)

var (
	scanSlots  = make(chan struct{}, 2) // turning pages into pictures is heavy work for a small machine
	pdfPagesRe = regexp.MustCompile(`(?m)^Pages:\s+(\d+)`)
)

func (s *Server) scanPages(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxScanPDF)
	if err := r.ParseMultipartForm(16 << 20); err != nil {
		httpErr(w, 422, "That scan could not be received. It may be over 100 MB")
		return
	}
	defer r.MultipartForm.RemoveAll()
	in, _, err := r.FormFile("file")
	if err != nil {
		httpErr(w, 422, "no file")
		return
	}
	defer in.Close()
	select {
	case scanSlots <- struct{}{}:
		defer func() { <-scanSlots }()
	case <-r.Context().Done():
		return
	}
	dir, err := os.MkdirTemp(sub("tmp"), "scan")
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	defer os.RemoveAll(dir)
	src := filepath.Join(dir, "scan.pdf")
	out, err := os.Create(src)
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	_, err = io.Copy(out, in)
	if e := out.Close(); err == nil {
		err = e
	}
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	info, err := run(30*time.Second, "pdfinfo", src)
	m := pdfPagesRe.FindSubmatch(info)
	if err != nil || m == nil {
		httpErr(w, 422, "That file could not be opened as a PDF scan")
		return
	}
	n, _ := strconv.Atoi(string(m[1]))
	if n < 1 || n > maxScanPages {
		httpErr(w, 422, "A scan can have up to "+strconv.Itoa(maxScanPages)+" pages here. Use Upload for longer PDFs")
		return
	}
	// 2339 pixels on the long side is A4 at 200 dpi, as for pages from the live camera
	if _, err := run(180*time.Second, "pdftoppm", "-scale-to", "2339", "-jpeg", "-jpegopt", "quality=88", src, filepath.Join(dir, "p")); err != nil {
		httpErr(w, 422, "The pages of that scan could not be read")
		return
	}
	names, _ := filepath.Glob(filepath.Join(dir, "p-*.jpg")) // page numbers are zero-padded, so names sort in page order
	sort.Strings(names)
	if len(names) != n { // never let a page go missing quietly
		httpErr(w, 422, "Some pages of that scan could not be read")
		return
	}
	pages := make([][]byte, 0, n) // sent as base64
	for _, p := range names {
		b, err := os.ReadFile(p)
		if err != nil {
			httpErr(w, 500, err.Error())
			return
		}
		pages = append(pages, b)
	}
	writeJSON(w, 200, map[string]any{"pages": pages})
}
