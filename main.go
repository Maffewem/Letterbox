// Letterbox: a UK-aware, self-hosted document manager.
package main

import (
	"context"
	_ "embed"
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
	var err error
	if DB, err = openDB(); err != nil {
		log.Fatalf("database: %v", err)
	}
	for _, d := range []string{"originals", "thumbs", "consume", "backups", "tmp"} {
		sub(d)
	}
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
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatal(err)
	}
}
