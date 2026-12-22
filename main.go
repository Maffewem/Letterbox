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
	if err := startEncryption(); err != nil {
		log.Fatalf("encryption: %v", err)
	}
	cert, key, err := tlsFiles()
	if err != nil {
		log.Fatalf("https: %v", err)
	}
	go indexOldKeys()
	go sealLibrary()() // the list is made now, before anything new can arrive
	stop := make(chan struct{})
	if watchConsume() {
		startWatcher(stop)
	}
	startDeepWorker(stop)
	startMailIn()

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
