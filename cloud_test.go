package main

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testToken = `{"access_token":"acc-SECRET","token_type":"Bearer","refresh_token":"ref-SECRET","expiry":"2030-01-01T00:00:00Z"}`

func TestReadToken(t *testing.T) {
	packed := base64.RawStdEncoding.EncodeToString([]byte(`{"token":` + strings.ReplaceAll(`"`+strings.ReplaceAll(testToken, `"`, `\"`)+`"`, "\n", "") + `}`))
	for _, in := range []string{testToken, "  " + testToken + "\n",
		"2026/12/23 NOTICE: Got code\nPaste the following into your remote machine --->\n" + testToken + "\n<---End paste\n",
		"Paste the following into your remote machine --->\n" + packed[:40] + "\n" + packed[40:] + "\n<---End paste"} {
		if got, err := readToken(in); err != nil || got != testToken {
			t.Errorf("%.40q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "hello", "{}", `{"access_token":"a"}`, "[lb]\ntype = local", `{"access_token":1}`} {
		if _, err := readToken(in); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
	got, err := readToken(`{"access_token":"a\ntype = sftp\nssh = evil","refresh_token":"b","other":"x"}`)
	if err != nil || strings.Contains(got, "\n") || strings.Contains(got, "other") {
		t.Errorf("settings could be smuggled in: %q %v", got, err)
	}
}

// fakeRclone stands in for the real program: "lb:" is a folder, and a file called "broken" makes it fail.
func fakeRclone(t *testing.T) (cloud string) {
	t.Helper()
	d := t.TempDir()
	cloud = filepath.Join(d, "cloud")
	script := `#!/bin/sh
root='` + cloud + `'
[ -n "$UKDOCS_KEY$UKDOCS_PASSWORD" ] && { echo "leaked our secrets" >&2; exit 9; }
while [ "${1#--}" != "$1" ]; do shift 2; done
[ -f "$root/../broken" ] && { cat "$root/../broken" >&2; exit 1; }
cmd=$1; shift
case $cmd in
mkdir) mkdir -p "$root/${1#lb:}" ;;
copyto) cp "$1" "$root/${2#lb:}" ;;
deletefile) rm "$root/${1#lb:}" ;;
lsjson) cd "$root/${2#lb:}" || exit 1; printf '['; s=; for f in *; do printf '%s{"Name":"%s","Size":%s}' "$s" "$f" $(wc -c <"$f"); s=,; done; printf ']' ;;
esac
`
	bin := filepath.Join(d, "rclone")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	was := rcloneBin
	rcloneBin = bin
	t.Cleanup(func() { rcloneBin = was })
	return cloud
}

func TestCloudBackups(t *testing.T) {
	h := setup(t)
	t.Setenv("UKDOCS_BACKUP_COPY_DIR", "")
	t.Setenv("UKDOCS_PASSWORD", "")
	cloud := fakeRclone(t)
	drive := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer acc-SECRET" {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"id":"b!abc_123","driveType":"personal"}`))
	}))
	defer drive.Close()
	was := graphURL
	graphURL = drive.URL
	defer func() { graphURL = was }()

	upload(h, "a.txt", "A letter worth keeping")
	good := map[string]any{"provider": "onedrive", "token": testToken, "folder": "Letterbox backups", "keep": 3}
	with := func(k string, v any) map[string]any {
		m := map[string]any{}
		for a, b := range good {
			m[a] = b
		}
		m[k] = v
		return m
	}
	for _, bad := range []map[string]any{with("provider", "local"), with("folder", "../x"), with("folder", "a\nb"), with("folder", ""), with("keep", 0),
		with("token", "nope"), with("token", strings.Replace(testToken, "acc-SECRET", "wrong", 1))} {
		if r := send(h, "PUT", "/api/backup/cloud", bad); r.Code != 422 {
			t.Errorf("%v: %d %s", bad, r.Code, r.Body)
		}
	}
	if fileExists(cloudConf()) || cloudOn() {
		t.Fatal("a refused sign-in was kept")
	}
	if r := send(h, "PUT", "/api/backup/cloud", good); r.Code != 200 || strings.Contains(r.Body.String(), "SECRET") {
		t.Fatal(r.Code, r.Body)
	}
	b, _ := os.ReadFile(cloudConf())
	if st, err := os.Stat(cloudConf()); err != nil || st.Mode().Perm() != 0o600 || !strings.Contains(string(b), "drive_id = b!abc_123\n") {
		t.Fatal("settings file wrong", err, string(b))
	}

	folder := filepath.Join(cloud, "Letterbox backups")
	fakeBackups(t, folder, 5)
	mine := filepath.Join(folder, "holiday.zip")
	if err := os.WriteFile(mine, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := makeBackup()
	if err != nil {
		t.Fatal(err)
	}
	uploadPending(time.Now(), false)
	ents, _ := os.ReadDir(folder)
	if safeBackup(DB) != backupTime(info.Name) || !fileExists(filepath.Join(folder, info.Name)) || !fileExists(mine) || len(ents) != 4 {
		t.Fatal("not uploaded, not counted as safe, or wrong files tidied", ents, getSetting(DB, "cloud_error"))
	}

	// failure: shown, waits an hour, then recovers
	time.Sleep(1100 * time.Millisecond)
	broken := filepath.Join(filepath.Dir(cloud), "broken")
	if err := os.WriteFile(broken, []byte("2026/12/23 10:00:00 ERROR : x: invalid_grant: AADSTS70000\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if info, err = makeBackup(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	uploadPending(now, true)
	if m := send(h, "GET", "/api/meta", nil).Body.String(); !strings.Contains(m, "connect it again") {
		t.Fatal("failure not shown")
	}
	if safeBackup(DB) == backupTime(info.Name) {
		t.Fatal("a failed upload counted as safe")
	}
	if err := os.Remove(broken); err != nil {
		t.Fatal(err)
	}
	uploadPending(now.Add(10*time.Minute), false)
	if fileExists(filepath.Join(folder, info.Name)) {
		t.Fatal("did not wait")
	}
	uploadPending(now.Add(61*time.Minute), false)
	if safeBackup(DB) != backupTime(info.Name) || getSetting(DB, "cloud_error") != "" {
		t.Fatal("did not recover", getSetting(DB, "cloud_error"))
	}
	if r := send(h, "DELETE", "/api/backup/cloud", nil); r.Code != 200 || fileExists(cloudConf()) || cloudOn() || !fileExists(mine) {
		t.Fatal("not disconnected cleanly", r.Code)
	}
}

func TestCloudIsForAdministrators(t *testing.T) {
	anon, _, sam := household(t)
	for _, m := range []string{"PUT", "DELETE"} {
		if a, b := send(sam, m, "/api/backup/cloud", map[string]any{}).Code, send(anon, m, "/api/backup/cloud", map[string]any{}).Code; a != 403 || b != 401 {
			t.Errorf("%s: member %d, signed out %d", m, a, b)
		}
	}
}
