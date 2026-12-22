package main

// HTTPS served by Letterbox itself, when UKDOCS_TLS_CERT and UKDOCS_TLS_KEY are set.

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

var postQuantumGroups = []tls.CurveID{tls.X25519MLKEM768}

func tlsFiles() (cert, key string, err error) {
	cert, key = expandHome(os.Getenv("UKDOCS_TLS_CERT")), expandHome(os.Getenv("UKDOCS_TLS_KEY"))
	if (cert == "") != (key == "") {
		err = errors.New("set both UKDOCS_TLS_CERT and UKDOCS_TLS_KEY, or neither")
	}
	return
}

// tlsConfig prefers the hybrid X25519 + ML-KEM-768 key exchange, so traffic recorded today cannot
// be opened by a future quantum computer. Older browsers fall back to X25519 alone, unless
// UKDOCS_TLS_PQ_ONLY=1 refuses them.
func tlsConfig() *tls.Config {
	c := &tls.Config{MinVersion: tls.VersionTLS13, CurvePreferences: append(postQuantumGroups[:1:1], tls.X25519, tls.CurveP256)}
	if truthy(os.Getenv("UKDOCS_TLS_PQ_ONLY")) {
		c.CurvePreferences = postQuantumGroups
	}
	return c
}

// connectionKind describes how this browser reached us, as far as Letterbox can tell.
func connectionKind(r *http.Request) string {
	switch {
	case r.TLS != nil && r.TLS.CurveID == tls.X25519MLKEM768:
		return "post-quantum"
	case r.TLS != nil:
		return "https"
	case secureRequest(r):
		return "proxy"
	}
	return "http"
}

// healthcheck is "letterbox healthcheck", used by the container. It only ever talks to itself.
func healthcheck() error {
	_, port, err := net.SplitHostPort(env("UKDOCS_ADDR", ":8000"))
	if err != nil {
		return err
	}
	scheme := "http"
	if cert, _, _ := tlsFiles(); cert != "" {
		scheme = "https"
	}
	c := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} // loopback: the name will not match
	res, err := c.Get(fmt.Sprintf("%s://127.0.0.1:%s/healthz", scheme, strings.TrimSpace(port)))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return errors.New(res.Status)
	}
	return nil
}
