package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Settings are read from the environment on each call (keeps tests simple).

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func dataDir() string {
	p, err := filepath.Abs(expandHome(env("UKDOCS_DATA", "data")))
	if err != nil {
		p = "data"
	}
	_ = os.MkdirAll(p, 0o755)
	return p
}

func sub(name string) string {
	p := filepath.Join(dataDir(), name)
	_ = os.MkdirAll(p, 0o755)
	return p
}

func expandHome(p string) string {
	if strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[2:])
		}
	}
	return p
}

func dbPath() string        { return filepath.Join(dataDir(), "ukdocs.sqlite3") }
func password() string      { return os.Getenv("UKDOCS_PASSWORD") }
func ocrLang() string       { return env("UKDOCS_OCR_LANG", "eng") }
func watchConsume() bool    { return env("UKDOCS_WATCH", "1") != "0" }
func backupCopyDir() string { return expandHome(os.Getenv("UKDOCS_BACKUP_COPY_DIR")) }
func mirrorDir() string     { return expandHome(os.Getenv("UKDOCS_MIRROR_DIR")) }
func cloudStatusFile() string {
	return os.Getenv("UKDOCS_CLOUD_STATUS_FILE")
}

func backupKeep() int {
	n, err := strconv.Atoi(env("UKDOCS_BACKUP_KEEP", "7"))
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// backupCopyKeep: the second copy usually has more room, and is the one that has to go back further.
func backupCopyKeep() int {
	n, err := strconv.Atoi(env("UKDOCS_BACKUP_COPY_KEEP", "30"))
	if err != nil || n < 1 {
		return 30
	}
	return n
}

func imapHost() string     { return os.Getenv("UKDOCS_IMAP_HOST") }
func imapUser() string     { return os.Getenv("UKDOCS_IMAP_USER") }
func imapPassword() string { return os.Getenv("UKDOCS_IMAP_PASSWORD") }
func imapFolder() string   { return env("UKDOCS_IMAP_FOLDER", "INBOX") }
func imapPort() int {
	n, err := strconv.Atoi(env("UKDOCS_IMAP_PORT", "993"))
	if err != nil {
		return 993
	}
	return n
}
func imapInterval() float64 {
	f, err := strconv.ParseFloat(env("UKDOCS_IMAP_INTERVAL", "120"), 64)
	if err != nil || f < 30 {
		return 30
	}
	return f
}

// imapAllow: senders allowed to add documents ("me@x.com" or "@bank.co.uk"); empty = anyone who can email the box.
func imapAllow() []string {
	var out []string
	for _, a := range strings.Split(os.Getenv("UKDOCS_IMAP_ALLOW"), ",") {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			out = append(out, a)
		}
	}
	return out
}
