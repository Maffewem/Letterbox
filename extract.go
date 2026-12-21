package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "golang.org/x/image/bmp"
	"golang.org/x/image/draw"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// Text extraction uses poppler (pdftotext / pdftoppm / pdfinfo) for PDFs and tesseract for OCR.
// They are small command-line tools in the container image; the Go binary itself stays static.

var imageExt = map[string]bool{".png": true, ".jpg": true, ".jpeg": true, ".tif": true, ".tiff": true, ".bmp": true, ".webp": true}

func supported(ext string) bool { return imageExt[ext] || ext == ".pdf" || ext == ".txt" }

func mimeFor(ext string) string {
	switch ext {
	case ".pdf":
		return "application/pdf"
	case ".txt":
		return "text/plain"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".tif", ".tiff":
		return "image/tiff"
	case ".bmp":
		return "image/bmp"
	case ".webp":
		return "image/webp"
	}
	return "application/octet-stream"
}

func ocrAvailable() bool {
	_, err := exec.LookPath("tesseract")
	return err == nil
}

func run(timeout time.Duration, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	// tesseract starts one OpenMP thread per CPU; with several files read at once that thrashes a small
	// machine, so keep each OCR process to one thread (the files themselves run in parallel).
	cmd.Env = append(os.Environ(), "OMP_THREAD_LIMIT=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return out, fmt.Errorf("%s: %v: %s", name, err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func ocrFile(path string) (string, error) {
	out, err := run(180*time.Second, "tesseract", path, "stdout", "-l", ocrLang())
	return string(out), err
}

type Extracted struct {
	Text   string
	Pages  int
	Method string // text-layer | ocr | mixed | none
}

var errEncrypted = errors.New("PDF is password-protected — remove the password and add it again")

func extractText(path string) (Extracted, error) {
	ext := strings.ToLower(filepath.Ext(path))
	canOCR := ocrAvailable()
	switch {
	case ext == ".txt":
		b, err := os.ReadFile(path)
		return Extracted{strings.ToValidUTF8(string(b), "�"), 1, "text-layer"}, err
	case imageExt[ext]:
		if !canOCR {
			return Extracted{"", 1, "none"}, nil
		}
		tmp, cleanup, err := orientedPNG(path)
		if err != nil {
			return Extracted{}, err
		}
		defer cleanup()
		t, err := ocrFile(tmp)
		return Extracted{t, 1, "ocr"}, err
	}
	// PDF: pdftotext marks every page end with a form feed, so no separate pdfinfo call is needed.
	pages, encrypted := 0, false
	txt, err := run(120*time.Second, "pdftotext", "-enc", "UTF-8", path, "-")
	if err != nil {
		if encrypted || strings.Contains(err.Error(), "password") {
			return Extracted{}, errEncrypted
		}
		return Extracted{}, err
	}
	parts := strings.Split(string(txt), "\f") // one chunk per page
	if n := len(parts); n > 1 && strings.TrimSpace(parts[n-1]) == "" {
		parts = parts[:n-1] // text after the last form feed is empty
	}
	pages = len(parts)
	usedText, usedOCR := false, false
	for i, p := range parts {
		t := strings.TrimSpace(p)
		if len([]rune(t)) >= 25 {
			usedText = true
		} else if canOCR {
			t = strings.TrimSpace(ocrPDFPage(path, i+1))
			usedOCR = true
		}
		parts[i] = t
	}
	method := "none"
	switch {
	case usedText && usedOCR:
		method = "mixed"
	case usedOCR:
		method = "ocr"
	case usedText:
		method = "text-layer"
	}
	return Extracted{strings.Join(parts, "\n\n"), pages, method}, nil
}

func ocrPDFPage(path string, page int) string {
	dir, err := os.MkdirTemp("", "ocr")
	if err != nil {
		return ""
	}
	defer os.RemoveAll(dir)
	base := filepath.Join(dir, "p")
	if _, err := run(120*time.Second, "pdftoppm", "-r", "300", "-f", strconv.Itoa(page), "-l", strconv.Itoa(page), "-png", "-singlefile", path, base); err != nil {
		return ""
	}
	t, _ := ocrFile(base + ".png")
	return t
}

// orientedPNG writes an EXIF-upright PNG copy for tesseract.
func orientedPNG(path string) (string, func(), error) {
	img, err := loadOriented(path)
	if err != nil {
		return "", func() {}, err
	}
	f, err := os.CreateTemp("", "ocr*.png")
	if err != nil {
		return "", func() {}, err
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		return "", func() {}, err
	}
	return f.Name(), func() { os.Remove(f.Name()) }, nil
}

func makeThumbnail(path, out string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	switch {
	case ext == ".pdf":
		base := strings.TrimSuffix(out, filepath.Ext(out))
		if _, err := run(60*time.Second, "pdftoppm", "-r", "43", "-f", "1", "-l", "1", "-png", "-singlefile", path, base); err != nil {
			return false
		}
		return base+".png" == out || os.Rename(base+".png", out) == nil
	case imageExt[ext]:
		img, err := loadOriented(path)
		if err != nil {
			return false
		}
		b := img.Bounds()
		k := minF(400/float64(b.Dx()), 560/float64(b.Dy()))
		if k > 1 {
			k = 1
		}
		w, h := maxI(1, int(float64(b.Dx())*k)), maxI(1, int(float64(b.Dy())*k))
		dst := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		f, err := os.Create(out)
		if err != nil {
			return false
		}
		defer f.Close()
		return png.Encode(f, dst) == nil
	}
	return false
}

func minF(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}
func maxI(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// ---------------------------------------------------------------- images -> PDF
type pdfPage struct {
	jpeg   []byte
	w, h   int
	pw, ph float64 // page size in points
}

// imagesToPDF combines photos/scans into one PDF, one page per image. A4-shaped images (flattened
// scans) get a real A4 page whatever their pixel size; others assume ~150 dpi.
func imagesToPDF(paths []string, out string) error {
	var pages []pdfPage
	for _, p := range paths {
		img, err := loadOriented(p)
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
			return err
		}
		b := img.Bounds()
		w, h := b.Dx(), b.Dy()
		long, short := maxI(w, h), minI(w, h)
		pw, ph := float64(w)*72/150, float64(h)*72/150
		if r := float64(long) / float64(short); r > 1.3 && r < 1.52 {
			pw, ph = 595.28, 841.89
			if w > h {
				pw, ph = 841.89, 595.28
			}
		}
		pages = append(pages, pdfPage{buf.Bytes(), w, h, pw, ph})
	}
	return writePDF(out, pages)
}

func minI(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// writePDF emits a minimal valid PDF: each page is one full-page DCT (JPEG) image.
func writePDF(out string, pages []pdfPage) error {
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	w := bufio.NewWriter(f)
	var off []int64
	pos := int64(0)
	write := func(s string) { n, _ := w.WriteString(s); pos += int64(n) }
	writeB := func(b []byte) { n, _ := w.Write(b); pos += int64(n) }
	mark := func() { off = append(off, pos) }
	write("%PDF-1.4\n%\xe2\xe3\xcf\xd3\n")
	mark()
	write("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	kids := make([]string, len(pages))
	for i := range pages {
		kids[i] = fmt.Sprintf("%d 0 R", 3+3*i)
	}
	mark()
	write(fmt.Sprintf("2 0 obj\n<< /Type /Pages /Kids [%s] /Count %d >>\nendobj\n", strings.Join(kids, " "), len(pages)))
	for i, p := range pages {
		po, co, io := 3+3*i, 4+3*i, 5+3*i
		mark()
		write(fmt.Sprintf("%d 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %.2f %.2f] /Resources << /XObject << /Im0 %d 0 R >> >> /Contents %d 0 R >>\nendobj\n", po, p.pw, p.ph, io, co))
		content := fmt.Sprintf("q %.2f 0 0 %.2f 0 0 cm /Im0 Do Q", p.pw, p.ph)
		mark()
		write(fmt.Sprintf("%d 0 obj\n<< /Length %d >>\nstream\n%s\nendstream\nendobj\n", co, len(content), content))
		mark()
		write(fmt.Sprintf("%d 0 obj\n<< /Type /XObject /Subtype /Image /Width %d /Height %d /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length %d >>\nstream\n", io, p.w, p.h, len(p.jpeg)))
		writeB(p.jpeg)
		write("\nendstream\nendobj\n")
	}
	xref := pos
	write(fmt.Sprintf("xref\n0 %d\n0000000000 65535 f \n", len(off)+1))
	for _, o := range off {
		write(fmt.Sprintf("%010d 00000 n \n", o))
	}
	write(fmt.Sprintf("trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(off)+1, xref))
	if err := w.Flush(); err != nil {
		return err
	}
	return f.Sync()
}
