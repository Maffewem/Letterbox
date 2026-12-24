package main

// Devices someone has already signed in on. Wrong tries from strangers lock an account for everyone else, but
// not for these, so nobody can be shut out of their own documents by a person who only knows their username.

import (
	"crypto/rand"
	"encoding/base64"
	"net/http"
	"time"
)

const (
	deviceCookie = "letterbox_device"
	deviceLife   = 400 * 24 * time.Hour // the longest a browser keeps a cookie
)

// knownDevice is the stored form of this browser's token if this person has signed in with it before, or "".
func knownDevice(r *http.Request, username string) string {
	c, err := r.Cookie(deviceCookie)
	if err != nil {
		return ""
	}
	h := tokenHash(c.Value)
	var n int
	if DB.QueryRow("select count(*) from devices d join users u on u.id=d.user_id where d.token_hash=? and u.username=? and d.seen>=?",
		h, username, time.Now().Add(-deviceLife).Unix()).Scan(&n) != nil || n == 0 {
		return ""
	}
	return h
}

// rememberDevice is called for someone who is signed in. It opens nothing by itself: a password is still needed.
func rememberDevice(w http.ResponseWriter, r *http.Request, u *User) {
	if knownDevice(r, u.Username) != "" {
		return
	}
	tok := ""
	if c, err := r.Cookie(deviceCookie); err == nil { // a shared computer: is it already known for somebody else?
		var n int
		if DB.QueryRow("select count(*) from devices where token_hash=?", tokenHash(c.Value)).Scan(&n) == nil && n > 0 {
			tok = c.Value
		}
	}
	if tok == "" {
		b := make([]byte, 32)
		_, _ = rand.Read(b)
		tok = base64.RawURLEncoding.EncodeToString(b)
	}
	now := time.Now()
	_, _ = DB.Exec("delete from devices where seen<?", now.Add(-deviceLife).Unix())
	if _, err := DB.Exec("insert or replace into devices(token_hash,user_id,seen) values(?,?,?)", tokenHash(tok), u.ID, now.Unix()); err != nil {
		return
	}
	http.SetCookie(w, &http.Cookie{Name: deviceCookie, Value: tok, Path: "/api/", HttpOnly: true, Secure: secureRequest(r),
		SameSite: http.SameSiteStrictMode, MaxAge: int(deviceLife.Seconds())})
}

// forgetDevices goes with signing someone out everywhere, so a lost phone loses its standing too.
func forgetDevices(uid int64, keep *http.Request) {
	k := ""
	if keep != nil {
		if c, err := keep.Cookie(deviceCookie); err == nil {
			k = tokenHash(c.Value)
		}
	}
	_, _ = DB.Exec("delete from devices where user_id=? and token_hash!=?", uid, k)
}
