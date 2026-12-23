package main

// Which version this is, and whether a newer one has been released.

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
)

//go:embed VERSION
var versionFile string

var appVersion = strings.TrimSpace(versionFile)

// The check fetches one small public file and sends nothing about this library. UKDOCS_UPDATE_CHECK=0 stops it.
var updateURL = "https://raw.githubusercontent.com/Maffewem/Letterbox/main/VERSION"

const releasesURL = "https://github.com/Maffewem/Letterbox/commits/main"

var versionRe = regexp.MustCompile(`^\d{1,4}\.\d{1,4}\.\d{1,4}$`)

var update struct {
	sync.Mutex
	latest, checked, err string
}

func updateCheckOn() bool { return env("UKDOCS_UPDATE_CHECK", "1") != "0" }

func newerVersion(a, b string) bool { // is a newer than b?
	var x, y [3]int
	if !versionRe.MatchString(a) || !versionRe.MatchString(b) {
		return false
	}
	_, _ = fmt.Sscanf(a, "%d.%d.%d", &x[0], &x[1], &x[2])
	_, _ = fmt.Sscanf(b, "%d.%d.%d", &y[0], &y[1], &y[2])
	for i := range x {
		if x[i] != y[i] {
			return x[i] > y[i]
		}
	}
	return false
}

func fetchLatest() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", updateURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "Letterbox")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", errors.New("could not reach GitHub")
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 64))
	v := strings.TrimSpace(string(b))
	if res.StatusCode != 200 || !versionRe.MatchString(v) {
		return "", fmt.Errorf("GitHub did not give a version number (%s)", res.Status)
	}
	return v, nil
}

func checkForUpdate() {
	v, err := fetchLatest()
	update.Lock()
	defer update.Unlock()
	update.checked, update.err = nowStr(), ""
	if err != nil {
		update.err = err.Error()
		return
	}
	update.latest = v
}

func startUpdateCheck(stop <-chan struct{}) {
	if !updateCheckOn() {
		return
	}
	go func() {
		for {
			checkForUpdate()
			select {
			case <-stop:
				return
			case <-time.After(24 * time.Hour):
			}
		}
	}()
}

func versionInfo() map[string]any {
	update.Lock()
	defer update.Unlock()
	return map[string]any{"current": appVersion, "latest": update.latest, "checked": update.checked, "error": update.err,
		"available": newerVersion(update.latest, appVersion), "check": updateCheckOn(), "url": releasesURL}
}
