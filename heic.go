package main

// iPhone photos (HEIC/HEIF) are turned into JPEG on the way in, so thumbnails, OCR, page clean-up and
// every browser can use them. libheif's tools do it in the container; a Mac uses the built-in sips.

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var heicExt = map[string]bool{".heic": true, ".heif": true}

// heicToJPEG writes a JPEG copy of src into dir and returns its path.
func heicToJPEG(src, dir string) (string, error) {
	out := filepath.Join(dir, strings.TrimSuffix(filepath.Base(src), filepath.Ext(src))+"-heic.jpg")
	var err error
	switch {
	case have("heif-dec"):
		_, err = run(90*time.Second, "heif-dec", "-q", "92", src, out)
	case have("heif-convert"):
		_, err = run(90*time.Second, "heif-convert", "-q", "92", src, out)
	case have("sips"):
		_, err = run(90*time.Second, "sips", "-s", "format", "jpeg", "-s", "formatOptions", "92", src, "--out", out)
	default:
		return "", errors.New("no HEIC converter is installed (libheif-tools)")
	}
	if !fileExists(out) { // a file holding several pictures is written as name-1.jpg, name-2.jpg...
		first := strings.TrimSuffix(out, ".jpg") + "-1.jpg"
		if fileExists(first) {
			return out, os.Rename(first, out)
		}
		if err == nil {
			err = errors.New("nothing was converted")
		}
		return "", err
	}
	return out, nil
}

func have(tool string) bool {
	_, err := exec.LookPath(tool)
	return err == nil
}
