package main

// Uploading backups to OneDrive, Google Drive or Dropbox. rclone does the talking; this file sets it up
// from the Backups page, sends each new backup, checks it arrived and tidies old ones.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	rcloneBin = "rclone"
	graphURL  = "https://graph.microsoft.com/v1.0/me/drive"

	cloudNames = map[string]string{"onedrive": "OneDrive", "drive": "Google Drive", "dropbox": "Dropbox"}
	folderRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 _-]{0,59}$`)

	upMu      sync.Mutex // held while rclone runs: it rewrites its settings file when the sign-in is renewed
	cloudKick = make(chan struct{}, 1)
	cloudNow  struct { // the upload in progress
		sync.Mutex
		busy   bool
		cancel context.CancelFunc
	}
)

func cloudConf() string { return filepath.Join(dataDir(), "rclone.conf") }
func cloudOn() bool     { return getSetting(DB, "cloud_provider") != "" }
func cloudKeep() int {
	n, err := strconv.Atoi(getSetting(DB, "cloud_keep"))
	if err != nil || n < 1 {
		return 7
	}
	return n
}

// rclone runs with only the settings it needs: not our password, key or anyone else's rclone set-up.
func rclone(ctx context.Context, conf string, args ...string) ([]byte, error) {
	args = append([]string{"--config", conf, "--retries", "2", "--contimeout", "30s", "--timeout", "2m", "--transfers", "1", "--checkers", "1"}, args...)
	cmd := exec.CommandContext(ctx, rcloneBin, args...)
	cmd.Env = []string{"HOME=" + sub("tmp"), "TMPDIR=" + sub("tmp")}
	for _, k := range []string{"PATH", "HTTPS_PROXY", "https_proxy", "NO_PROXY", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v := os.Getenv(k); v != "" {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
	}
	var out, errOut capped
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, errors.New("it took too long")
	}
	if err != nil {
		return nil, errors.New(rcloneError(errOut.String(), err))
	}
	return out.Bytes(), nil
}

var rcloneNoise = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d (ERROR|CRITICAL|NOTICE|Failed to \w+)\s*:?\s*`)

func rcloneError(stderr string, err error) string {
	low := strings.ToLower(stderr)
	switch {
	case errors.Is(err, exec.ErrNotFound):
		return "rclone is not installed on the server"
	case strings.Contains(low, "invalid_grant") || strings.Contains(low, "couldn't fetch token") || strings.Contains(low, "unauthenticated") || strings.Contains(low, "invalid_access_token"):
		return "the sign-in has expired or was withdrawn; connect it again on the Backups page"
	case strings.Contains(low, "quota") || strings.Contains(low, "insufficient_space") || strings.Contains(low, "insufficient space"):
		return "the cloud storage is full"
	}
	lines := strings.Split(strings.TrimSpace(stderr), "\n")
	msg := strings.TrimSpace(rcloneNoise.ReplaceAllString(lines[len(lines)-1], ""))
	if msg == "" {
		msg = err.Error()
	}
	if len(msg) > 300 {
		msg = strings.ToValidUTF8(msg[:300], "") + "…"
	}
	return msg
}

// ---------------------------------------------------------------- connecting

// readToken finds the sign-in in whatever was pasted from "rclone authorize": the whole output or just
// the middle, as JSON or in rclone's packed form. Only the fields a token has are kept.
func readToken(pasted string) (string, error) {
	bad := errors.New("That does not look like the text rclone printed. Copy everything between the two arrows")
	s := pasted
	if i := strings.LastIndex(s, "--->"); i >= 0 {
		s = s[i+4:]
	}
	if i := strings.Index(s, "<---"); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if !strings.HasPrefix(s, "{") {
		b, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(strings.Join(strings.Fields(s), ""), "="))
		if err != nil {
			return "", bad
		}
		var packed struct{ Token string }
		if json.Unmarshal(b, &packed) != nil {
			return "", bad
		}
		s = packed.Token
	}
	var t struct {
		Access  string `json:"access_token"`
		Type    string `json:"token_type,omitempty"`
		Refresh string `json:"refresh_token"`
		Expiry  string `json:"expiry,omitempty"`
	}
	if json.Unmarshal([]byte(s), &t) != nil || t.Access == "" {
		return "", bad
	}
	if t.Refresh == "" {
		return "", errors.New("That sign-in would stop working within hours. Run the command again and paste the new text")
	}
	out, err := json.Marshal(t) // one line, so nothing pasted can add settings of its own
	return string(out), err
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9!_.-]{1,200}$`)

// oneDriveID asks Microsoft which drive the sign-in is for: rclone needs to be told.
func oneDriveID(ctx context.Context, token string) (id, kind string, err error) {
	var t struct {
		Access string `json:"access_token"`
	}
	_ = json.Unmarshal([]byte(token), &t)
	req, err := http.NewRequestWithContext(ctx, "GET", graphURL, nil)
	if err != nil {
		return "", "", err
	}
	req.Header.Set("Authorization", "Bearer "+t.Access)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", errors.New("could not reach OneDrive")
	}
	defer res.Body.Close()
	var d struct {
		ID   string `json:"id"`
		Type string `json:"driveType"`
	}
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode == 401 || res.StatusCode == 403 {
		return "", "", errors.New("OneDrive did not accept that sign-in. Run the command again and paste the new text")
	}
	if res.StatusCode != 200 || json.Unmarshal(b, &d) != nil || !idRe.MatchString(d.ID) || !idRe.MatchString(d.Type) {
		return "", "", fmt.Errorf("OneDrive gave an unexpected answer (%s)", res.Status)
	}
	return d.ID, d.Type, nil
}

func connectCloud(provider, pasted, folder string, keep int) error {
	if cloudNames[provider] == "" {
		return errors.New("Choose OneDrive, Google Drive or Dropbox")
	}
	if folder = strings.TrimSpace(folder); !folderRe.MatchString(folder) {
		return errors.New("Use a simple folder name: letters, numbers, spaces and dashes")
	}
	if keep < 1 || keep > 365 {
		return errors.New("Keep between 1 and 365 backups")
	}
	token, err := readToken(pasted)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	conf := "[lb]\ntype = " + provider + "\ntoken = " + token + "\n"
	switch provider {
	case "onedrive":
		id, kind, err := oneDriveID(ctx, token)
		if err != nil {
			return err
		}
		conf += "drive_id = " + id + "\ndrive_type = " + kind + "\n"
	case "drive":
		conf += "scope = drive.file\n"
	}
	stopUpload()
	upMu.Lock()
	defer upMu.Unlock()
	try := cloudConf() + ".new"
	defer os.Remove(try)
	if err := os.WriteFile(try, []byte(conf), 0o600); err != nil {
		return err
	}
	if _, err := rclone(ctx, try, "mkdir", "lb:"+folder); err != nil { // proves it can write there
		return fmt.Errorf("Could not use %s: %v", cloudNames[provider], err)
	}
	if err := os.Rename(try, cloudConf()); err != nil {
		return err
	}
	for k, v := range map[string]string{"cloud_folder": folder, "cloud_keep": strconv.Itoa(keep), "cloud_done": "", "cloud_done_at": "", "cloud_error": "", "cloud_retry": "", "cloud_provider": provider} {
		if err := setSetting(DB, k, v); err != nil {
			return err
		}
	}
	kickCloud()
	return nil
}

func disconnectCloud() error {
	stopUpload()
	upMu.Lock()
	defer upMu.Unlock()
	for _, k := range []string{"cloud_provider", "cloud_error", "cloud_done", "cloud_done_at", "cloud_retry"} {
		if err := setSetting(DB, k, ""); err != nil {
			return err
		}
	}
	if err := os.Remove(cloudConf()); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

// ---------------------------------------------------------------- uploading

func kickCloud() {
	select {
	case cloudKick <- struct{}{}:
	default:
	}
}

func stopUpload() {
	cloudNow.Lock()
	defer cloudNow.Unlock()
	if cloudNow.cancel != nil {
		cloudNow.cancel()
	}
}

// uploadPending sends the newest backup if it is not in the cloud yet. A failure is tried again an hour
// later, or at once when asked for.
func uploadPending(now time.Time, asked bool) {
	upMu.Lock()
	defer upMu.Unlock()
	name := getSetting(DB, "backup_name")
	if !cloudOn() || name == "" || name == getSetting(DB, "cloud_done") {
		return
	}
	if encOn() && !strings.HasSuffix(name, encSuffix) { // made before encryption was switched on: the next one will be sealed
		return
	}
	at := now.UTC().Format(stamp)
	if retry := getSetting(DB, "cloud_retry"); !asked && at < retry && retry <= now.Add(time.Hour).UTC().Format(stamp) {
		return
	}
	src := filepath.Join(sub("backups"), name)
	st, err := os.Stat(src)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()
	cloudNow.Lock()
	cloudNow.busy, cloudNow.cancel = true, cancel
	cloudNow.Unlock()
	defer func() {
		cloudNow.Lock()
		cloudNow.busy, cloudNow.cancel = false, nil
		cloudNow.Unlock()
	}()
	where := cloudNames[getSetting(DB, "cloud_provider")]
	err = uploadBackup(ctx, src, name, st.Size())
	if ctx.Err() == context.Canceled { // being disconnected, reconnected or shut down
		return
	}
	if err != nil {
		msg := "Upload to " + where + " failed: " + err.Error()
		if msg != getSetting(DB, "cloud_error") {
			logEventBy(DB, defaultOwner(DB), name, "backup upload failed", msg)
		}
		log.Printf("%s; will try again in an hour", msg)
		_ = setSetting(DB, "cloud_error", msg)
		_ = setSetting(DB, "cloud_retry", now.Add(time.Hour).UTC().Format(stamp))
		return
	}
	markSafeBackup(backupTime(name))
	for k, v := range map[string]string{"cloud_done": name, "cloud_done_at": nowStr(), "cloud_error": "", "cloud_retry": ""} {
		_ = setSetting(DB, k, v)
	}
	logEventBy(DB, defaultOwner(DB), name, "backup uploaded", where)
}

type cloudFile struct {
	Name string
	Size int64
}

func uploadBackup(ctx context.Context, src, name string, size int64) error {
	folder := "lb:" + getSetting(DB, "cloud_folder")
	if _, err := rclone(ctx, cloudConf(), "copyto", src, folder+"/"+name); err != nil { // compares checksums itself
		return err
	}
	out, err := rclone(ctx, cloudConf(), "lsjson", "--files-only", folder)
	if err != nil {
		return err
	}
	var files []cloudFile
	if err := json.Unmarshal(bytes.TrimSpace(out), &files); err != nil {
		return errors.New("could not check that it arrived")
	}
	var names []string
	arrived := false
	for _, f := range files {
		arrived = arrived || f.Name == name && f.Size == size
		if ownBackupRe.MatchString(f.Name) {
			names = append(names, f.Name)
		}
	}
	if !arrived {
		return errors.New("it did not arrive complete")
	}
	sort.Slice(names, func(i, j int) bool { return backupTime(names[i]) > backupTime(names[j]) })
	for _, n := range names[min(cloudKeep(), len(names)):] {
		if n == name {
			continue
		}
		if _, err := rclone(ctx, cloudConf(), "deletefile", folder+"/"+n); err != nil {
			log.Printf("could not remove old cloud backup %s: %v", n, err)
		}
	}
	return nil
}

func startCloud(stop <-chan struct{}) {
	_ = os.Remove(cloudConf() + ".new")
	go func() {
		<-stop
		stopUpload()
	}()
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-cloudKick:
				uploadPending(time.Now(), true)
			case now := <-t.C:
				uploadPending(now, false)
			}
		}
	}()
}

// ---------------------------------------------------------------- what the app shows

func cloudStatus() map[string]any {
	cloudNow.Lock()
	busy := cloudNow.busy
	cloudNow.Unlock()
	return map[string]any{"on": cloudOn(), "provider": cloudNames[getSetting(DB, "cloud_provider")], "folder": getSetting(DB, "cloud_folder"),
		"keep": cloudKeep(), "error": getSetting(DB, "cloud_error"), "uploading": busy, "last": emptyToNil(getSetting(DB, "cloud_done_at"))}
}

func (s *Server) putCloud(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Provider, Token, Folder string
		Keep                    int
	}
	if !readJSON(w, r, &b) {
		return
	}
	if err := connectCloud(b.Provider, b.Token, b.Folder, b.Keep); err != nil {
		httpErr(w, 422, err.Error())
		return
	}
	logEventBy(DB, defaultOwner(DB), cloudNames[b.Provider], "cloud backup connected", "")
	writeJSON(w, 200, cloudStatus())
}

func (s *Server) deleteCloud(w http.ResponseWriter, r *http.Request) {
	if err := disconnectCloud(); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	logEventBy(DB, defaultOwner(DB), "Cloud backup", "cloud backup disconnected", "")
	writeJSON(w, 200, cloudStatus())
}
