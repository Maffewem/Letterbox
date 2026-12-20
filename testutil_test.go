package main

import (
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"strconv"
	"strings"
	"testing"
)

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
