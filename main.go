// Letterbox: a UK-aware, self-hosted document manager.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"
)

//go:embed static/index.html
var indexHTML []byte

func main() {
	if len(os.Args) == 2 && os.Args[1] == "healthcheck" {
		if err := healthcheck(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if len(os.Args) == 4 && os.Args[1] == "decrypt" {
		if err := decryptFile(os.Args[2], os.Args[3]); err != nil {
			log.Fatal(err)
		}
		fmt.Println("Wrote", os.Args[3])
		return
	}
	var err error
	if DB, err = openDB(); err != nil {
		log.Fatalf("database: %v", err)
	}
	if len(os.Args) == 3 && os.Args[1] == "reset-password" {
		pw, err := resetPassword(os.Args[2])
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println("New temporary password for", os.Args[2]+":", pw)
		return
	}
	for _, d := range []string{"originals", "thumbs", "consume", "backups", "tmp"} {
		sub(d)
	}
	lockDown()
	if err := startEncryption(); err != nil {
		log.Fatalf("encryption: %v", err)
	}
	cert, key, err := tlsFiles()
	if err != nil {
		log.Fatalf("https: %v", err)
	}
	go indexOldKeys()
	go remakeThumbs()
	go sealLibrary()() // the list is made now, before anything new can arrive
	stop := make(chan struct{})
	if watchConsume() {
		startWatcher(stop)
	}
	startDeepWorker(stop)
	startMailIn()
	startUpdateCheck(stop)
	startBackupSchedule(stop)
	startCloud(stop)

	addr := env("UKDOCS_ADDR", ":8000")
	srv := &http.Server{Addr: addr, Handler: newServer(indexHTML), ReadHeaderTimeout: 15 * time.Second}
	go func() {
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
		<-sig
		close(stop)
		close(mailStop)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}()
	if !hasAccounts(DB) && password() != "" && commonPassword(password()) {
		log.Printf("WARNING: UKDOCS_PASSWORD is easy to guess. Use three or more unrelated words.")
	}
	if password() == "" && !hasAccounts(DB) {
		log.Printf("WARNING: no password is set, so anyone who can reach %s can open everything. Set UKDOCS_PASSWORD or create an account.", addr)
	}
	if st := storageStatus(); !st.Persistent {
		log.Printf("WARNING: %s", st.Warning)
	}
	log.Printf("Letterbox (Go) listening on %s, data in %s", addr, dataDir())
	serve := srv.ListenAndServe
	if cert != "" {
		srv.TLSConfig = tlsConfig()
		serve = func() error { return srv.ListenAndServeTLS(cert, key) }
	}
	if err := serve(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}

// lockDown keeps other users of this machine out of the stored documents, and points temporary
// files at the data folder: a container's /tmp can be tiny, and readable copies belong in one place.
func lockDown() {
	for _, d := range []string{"originals", "thumbs", "backups", "tmp"} {
		_ = os.Chmod(sub(d), 0o700)
	}
	for _, s := range []string{"", "-wal", "-shm"} {
		_ = os.Chmod(dbPath()+s, 0o600)
	}
	ents, _ := os.ReadDir(sub("tmp")) // left over from a crash: nothing uses these after a restart
	for _, e := range ents {
		_ = os.RemoveAll(filepath.Join(sub("tmp"), e.Name()))
	}
	if os.Getenv("TMPDIR") == "" || os.Getenv("TMPDIR") == "/tmp" {
		_ = os.Setenv("TMPDIR", sub("tmp"))
	}
}
