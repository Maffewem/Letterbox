package main

// Accounts, sign-in and who can see what.
//
// With no accounts, Letterbox behaves as it always has: one library, optionally behind
// UKDOCS_PASSWORD. Once the first account exists everyone signs in, each document has an owner,
// and it is private to them unless they share it with the household.

import (
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	sessionCookie  = "lb_session"
	sessionLife    = 30 * 24 * time.Hour
	sessionIdle    = 7 * 24 * time.Hour
	minPassword    = 12
	pbkdf2Rounds   = 600_000
	lockoutAfter   = 5
	lockoutMaximum = 24 * time.Hour
	limiterSize    = 20_000
	keepFailed     = 2000 // failed sign-ins remembered
)

type User struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name"`
	Admin    bool   `json:"admin"`
	TOTP     bool   `json:"two_step"`
	Disabled bool   `json:"disabled"`
	Weak     bool   `json:"weak_password"` // was too easy to guess when they last signed in; only they are told
}

type userKey struct{}

func userOf(r *http.Request) *User {
	u, _ := r.Context().Value(userKey{}).(*User)
	return u
}

// uidOf is the signed-in user's id, or 0 while there are no accounts.
func uidOf(r *http.Request) int64 {
	if u := userOf(r); u != nil {
		return u.ID
	}
	return 0
}

// visibleSQL is the one rule for who sees a document. uid 0 means there are no accounts.
func visibleSQL(alias string, uid int64) string {
	if uid == 0 {
		return "1=1"
	}
	return fmt.Sprintf("(%s.owner_id=%d or %s.shared=1)", alias, uid, alias)
}

// docsFor is the documents table narrowed to what uid may see, for use after "from" or "join".
func docsFor(uid int64) string {
	if uid == 0 {
		return "documents"
	}
	return "(select * from documents where " + visibleSQL("documents", uid) + ")"
}

func canSee(q Q, uid, docID int64) bool {
	return len(queryMaps(q, "select 1 from documents d where d.id=? and "+visibleSQL("d", uid), docID)) > 0
}

func hasAccounts(q Q) bool {
	var n int
	return q.QueryRow("select count(*) from users").Scan(&n) != nil || n > 0 // fail closed
}

// defaultOwner gets whatever arrives without a person attached (watch folder, email).
func defaultOwner(q Q) int64 {
	var id int64
	_ = q.QueryRow("select id from users where admin=1 and disabled=0 order by id limit 1").Scan(&id)
	return id
}

func loadUser(q Q, where string, args ...any) (User, string, bool) {
	var u User
	var hash, secret string
	err := q.QueryRow("select id,username,name,admin,disabled,pass_hash,coalesce(totp_secret,''),weak from users where "+where, args...).
		Scan(&u.ID, &u.Username, &u.Name, &u.Admin, &u.Disabled, &hash, &secret, &u.Weak)
	u.TOTP = secret != ""
	return u, hash, err == nil
}

// ---------------------------------------------------------------- passwords
var hashSlots = make(chan struct{}, 4) // hashing is deliberately slow: don't let a flood of guesses take every core

func hashPassword(pw string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	key, _ := pbkdf2.Key(sha256.New, pw, salt, pbkdf2Rounds, 32)
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s", pbkdf2Rounds, base64.RawStdEncoding.EncodeToString(salt), base64.RawStdEncoding.EncodeToString(key))
}

func checkPassword(hash, pw string) bool {
	hashSlots <- struct{}{}
	defer func() { <-hashSlots }()
	var rounds int
	p := strings.Split(hash, "$")
	if len(p) != 4 {
		return false
	}
	_, _ = fmt.Sscan(p[1], &rounds)
	salt, e1 := base64.RawStdEncoding.DecodeString(p[2])
	want, e2 := base64.RawStdEncoding.DecodeString(p[3])
	if e1 != nil || e2 != nil || rounds < 1 {
		return false
	}
	got, err := pbkdf2.Key(sha256.New, pw, salt, rounds, len(want))
	return err == nil && subtle.ConstantTimeCompare(got, want) == 1
}

var dummyHash = sync.OnceValue(func() string { return hashPassword("no such user") })

func passwordProblem(pw, username, name string) string {
	if len([]rune(pw)) < minPassword {
		return fmt.Sprintf("Use at least %d characters (a few unrelated words works well)", minPassword)
	}
	if len(pw) > 200 {
		return "That password is too long"
	}
	if strings.EqualFold(pw, username) {
		return "Don't use your username as your password"
	}
	if commonPassword(pw, username, name) {
		return "That is too easy to guess. Try three or more unrelated words, such as an animal, a food and a tool"
	}
	return ""
}

// ---------------------------------------------------------------- two-step codes (TOTP, RFC 6238)
var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

func totpCode(secret string, step uint64) string {
	key, err := b32.DecodeString(secret)
	if err != nil {
		return ""
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], step)
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	o := sum[len(sum)-1] & 0x0f
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(sum[o:o+4])&0x7fffffff)%1_000_000)
}

// matchTOTP returns the time step the code belongs to, allowing 30 seconds of clock drift. Steps
// at or before last are refused, so a code cannot be used twice.
func matchTOTP(secret, code string, last int64, now time.Time) (int64, bool) {
	code = strings.ReplaceAll(strings.TrimSpace(code), " ", "")
	t := now.Unix() / 30
	for step := t - 1; step <= t+1; step++ {
		if step > last && subtle.ConstantTimeCompare([]byte(code), []byte(totpCode(secret, uint64(step)))) == 1 {
			return step, true
		}
	}
	return 0, false
}

// ---------------------------------------------------------------- slowing down guessers
type attempts struct {
	fails int
	until time.Time
	last  time.Time
}

type limiter struct {
	mu sync.Mutex
	m  map[string]*attempts
}

func newLimiter() *limiter { return &limiter{m: map[string]*attempts{}} }

func (l *limiter) wait(key string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.m[key]; a != nil {
		return time.Until(a.until)
	}
	return 0
}

func (l *limiter) fail(key string, after int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a := l.m[key]
	if a == nil {
		l.makeRoom()
		a = &attempts{}
		l.m[key] = a
	}
	a.fails++
	a.last = time.Now()
	if a.fails >= after {
		longest := lockoutMaximum
		if key == "server" { // before there are accounts no device is known, so strangers could shut the owner out
			longest = time.Hour
		}
		a.until = time.Now().Add(min(30*time.Second<<min(a.fails-after, 12), longest))
	}
}

// makeRoom forgets the quietest names once there are very many. Locked ones are never dropped, so a
// flood of made-up usernames cannot buy fresh guesses at a real one.
func (l *limiter) makeRoom() {
	if len(l.m) < limiterSize {
		return
	}
	now := time.Now()
	for _, idle := range []time.Duration{time.Hour, time.Minute, 0} {
		for k, a := range l.m {
			if now.After(a.until) && now.Sub(a.last) >= idle && (idle > 0 || a.fails < 2) {
				delete(l.m, k)
			}
		}
		if len(l.m) < limiterSize*9/10 {
			return
		}
	}
}

// refund takes back one attempt that turned out not to be a wrong guess.
func (l *limiter) refund(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if a := l.m[key]; a != nil && a.fails > 0 {
		a.fails--
		a.until = time.Time{}
	}
}

func (l *limiter) ok(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.m, key)
}

func waitWords(d time.Duration) string {
	n, unit := int(d.Seconds())+1, "second"
	if d >= 90*time.Minute {
		n, unit = int(d.Hours()+0.99), "hour"
	} else if d >= 90*time.Second {
		n, unit = int(d.Minutes()+0.99), "minute"
	}
	if n != 1 {
		unit += "s"
	}
	return fmt.Sprint(n, " ", unit)
}

func tooMany(w http.ResponseWriter, d time.Duration) {
	w.Header().Set("Retry-After", fmt.Sprint(int(d.Seconds())+1))
	httpErr(w, 429, fmt.Sprintf("Too many wrong attempts. Try again in %s.", waitWords(d)))
}

// ---------------------------------------------------------------- sessions
func tokenHash(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// secureRequest reports whether the browser used HTTPS. With two proxies in a row (Cloudflare, then
// Caddy) the inner one reports its own plain hop in X-Forwarded-Proto, so Cloudflare's own header and
// the page address the browser sends with a form count too. A forged header only affects its sender.
func secureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") ||
		strings.Contains(strings.ReplaceAll(r.Header.Get("Cf-Visitor"), " ", ""), `"scheme":"https"`) ||
		strings.HasPrefix(r.Header.Get("Origin"), "https://")
}

// sessionKey is what is stored for a token. A server-password session is tied to the password,
// so changing UKDOCS_PASSWORD signs those out.
func sessionKey(tok string, uid int64) string {
	if uid == 0 {
		return tokenHash(tok + "|" + password())
	}
	return tokenHash(tok)
}

func serverSession(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return false
	}
	now := time.Now().Unix()
	var n int
	return DB.QueryRow("select count(*) from sessions where token_hash=? and user_id=0 and expires>=? and seen>=?",
		sessionKey(c.Value, 0), now, now-int64(sessionIdle.Seconds())).Scan(&n) == nil && n == 1
}

func startSession(w http.ResponseWriter, r *http.Request, uid int64) error {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	tok := base64.RawURLEncoding.EncodeToString(b)
	now := time.Now().Unix()
	_, _ = DB.Exec("delete from sessions where expires<? or seen<?", now, now-int64(sessionIdle.Seconds()))
	if _, err := DB.Exec("insert into sessions(token_hash,user_id,seen,expires) values(?,?,?,?)", sessionKey(tok, uid), uid, now, now+int64(sessionLife.Seconds())); err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: tok, Path: "/", HttpOnly: true, Secure: secureRequest(r),
		SameSite: http.SameSiteStrictMode, MaxAge: int(sessionLife.Seconds())})
	return nil
}

func sessionUser(r *http.Request) *User {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return nil
	}
	var uid, seen, expires int64
	h := tokenHash(c.Value)
	if DB.QueryRow("select user_id,seen,expires from sessions where token_hash=?", h).Scan(&uid, &seen, &expires) != nil {
		return nil
	}
	now := time.Now().Unix()
	if now > expires || now-seen > int64(sessionIdle.Seconds()) {
		_, _ = DB.Exec("delete from sessions where token_hash=?", h)
		return nil
	}
	if now-seen > 300 {
		_, _ = DB.Exec("update sessions set seen=? where token_hash=?", now, h)
	}
	u, _, ok := loadUser(DB, "id=?", uid)
	if !ok || u.Disabled {
		return nil
	}
	return &u
}

func signOutEverywhere(uid int64, keep *http.Request) {
	k := ""
	if keep != nil {
		if c, err := keep.Cookie(sessionCookie); err == nil {
			k = tokenHash(c.Value)
		}
	}
	_, _ = DB.Exec("delete from sessions where user_id=? and token_hash!=?", uid, k)
	forgetDevices(uid, keep)
}

func logSignin(r *http.Request, username, what string) {
	_, _ = DB.Exec("insert into signins(ts,username,ip,what) values(?,?,?,?)", nowStr(), username, clientIP(r), what)
	if what == "failed" { // a flood of guesses must not fill the disk, or push real sign-ins out of the history
		_, _ = DB.Exec("delete from signins where what='failed' and id<=(select id from signins where what='failed' order by id desc limit 1 offset ?)", keepFailed)
	}
}

// ---------------------------------------------------------------- the gate
func securityHeaders(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "SAMEORIGIN")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow, noarchive")
	h.Set("Permissions-Policy", "camera=(self), microphone=(), geolocation=()")
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self' 'unsafe-inline'; style-src 'self' 'unsafe-inline'; "+
		"img-src 'self' data: blob:; media-src 'self' blob:; connect-src 'self' blob:; frame-src 'self' blob:; "+
		"object-src 'self'; base-uri 'none'; frame-ancestors 'self'; form-action 'self'")
	if strings.HasPrefix(r.URL.Path, "/api/") {
		h.Set("Cache-Control", "no-store") // leave no copies in the browser or a proxy; previews are the exception
	}
	if secureRequest(r) {
		h.Set("Strict-Transport-Security", "max-age=31536000")
	}
}

// openPaths need no sign-in once accounts exist.
var openPaths = map[string]bool{"/": true, "/healthz": true, "/api/session": true, "/api/login": true, "/api/logout": true}

func isOpen(r *http.Request) bool {
	return openPaths[r.URL.Path] || iconPaths[r.URL.Path] != ""
}

// serverPassword checks UKDOCS_PASSWORD, slowing down guessers. It answers the request itself on failure.
func (s *Server) serverPassword(w http.ResponseWriter, r *http.Request, given string) bool {
	key, anywhere := "server|"+limitKey(r), "server"
	if d := max(s.limit.wait(key), s.limit.wait(anywhere)); d > 0 {
		tooMany(w, d)
		return false
	}
	s.limit.fail(key, lockoutAfter) // counted before checking, as for accounts
	s.limit.fail(anywhere, lockoutAfter*4)
	if subtle.ConstantTimeCompare([]byte(given), []byte(password())) != 1 {
		httpErr(w, 401, "Wrong password")
		return false
	}
	s.limit.ok(key)
	s.limit.ok(anywhere)
	return true
}

// unclaimed is a library with no accounts and no password. That is allowed at home, but it must never be
// served to the internet: the first stranger to find it could read everything and make themselves the owner.
func unclaimed(r *http.Request) bool {
	return !hasAccounts(DB) && password() == "" && fromInternet(r)
}

func (s *Server) auth(next http.Handler) http.Handler {
	gate := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		securityHeaders(w, r)
		if r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if plainAtCloudflare(r) { // nothing private, and no password, should cross the internet unencrypted
			if r.Method == http.MethodGet || r.Method == http.MethodHead {
				http.Redirect(w, r, "https://"+r.Host+r.URL.RequestURI(), http.StatusPermanentRedirect)
			} else {
				httpErr(w, 403, "Open this site with https:// instead")
			}
			return
		}
		if unclaimed(r) && r.URL.Path != "/" && r.URL.Path != "/api/session" && iconPaths[r.URL.Path] == "" {
			httpErr(w, 403, "Set UKDOCS_PASSWORD on the server before using this over the internet")
			return
		}
		if !(r.Method == "POST" && (r.URL.Path == "/api/documents" || r.URL.Path == "/api/scan/pages")) { // uploads have their own, larger limit
			r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		}
		if hasAccounts(DB) {
			u := sessionUser(r)
			if u == nil && !isOpen(r) {
				httpErr(w, 401, "Please sign in")
				return
			}
			if u != nil {
				r = r.WithContext(context.WithValue(r.Context(), userKey{}, u))
			}
		} else if password() != "" && !isOpen(r) && !serverSession(r) {
			// Scripts may still send the server password as a header. No pop-up is ever asked for.
			_, given, ok := r.BasicAuth()
			if !ok || !s.serverPassword(w, r, given) {
				if !ok {
					httpErr(w, 401, "Please sign in")
				}
				return
			}
		}
		next.ServeHTTP(w, r)
	})
	return http.NewCrossOriginProtection().Handler(gate) // other websites cannot make your browser change things
}

// doc guards a /api/documents/{id}... route: someone else's private document does not exist.
func (s *Server) doc(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, ok := pathID(r)
		if !ok || !canSee(DB, uidOf(r), id) {
			httpErr(w, 404, "Document not found")
			return
		}
		h(w, r)
	}
}

// admin guards things that reach everyone's documents. With no accounts, whoever is in may use them.
func (s *Server) admin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if u := userOf(r); u != nil && !u.Admin {
			httpErr(w, 403, "Only an administrator can do this")
			return
		}
		h(w, r)
	}
}

// signedIn guards things that only make sense with an account.
func (s *Server) signedIn(h func(http.ResponseWriter, *http.Request, *User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := userOf(r)
		if u == nil {
			httpErr(w, 401, "Please sign in")
			return
		}
		h(w, r, u)
	}
}

func (s *Server) authRoutes(m *http.ServeMux) {
	m.HandleFunc("GET /api/session", s.session)
	m.HandleFunc("POST /api/setup", s.setupAccounts)
	m.HandleFunc("POST /api/login", s.login)
	m.HandleFunc("POST /api/logout", s.logout)
	m.HandleFunc("GET /api/users", s.signedIn(s.listUsers))
	m.HandleFunc("POST /api/users", s.signedIn(s.createUser))
	m.HandleFunc("PATCH /api/users/{id}", s.signedIn(s.patchUser))
	m.HandleFunc("POST /api/account/password", s.signedIn(s.changePassword))
	m.HandleFunc("POST /api/account/two-step", s.signedIn(s.twoStep))
	m.HandleFunc("GET /api/signins", s.signedIn(s.signins))
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(v) != nil {
		httpErr(w, 422, "bad JSON")
		return false
	}
	return true
}

func (s *Server) session(w http.ResponseWriter, r *http.Request) {
	accounts := hasAccounts(DB)
	locked := userOf(r) == nil && (accounts || password() != "" && !serverSession(r))
	if unclaimed(r) {
		writeJSON(w, 200, map[string]any{"locked": true, "unclaimed": true})
		return
	}
	if locked { // a stranger learns only which boxes to show
		writeJSON(w, 200, map[string]any{"accounts": accounts, "locked": true, "user": nil})
		return
	}
	if u := userOf(r); u != nil {
		rememberDevice(w, r, u)
	}
	writeJSON(w, 200, map[string]any{"accounts": accounts, "locked": locked, "server_password": password() != "", "user": userOf(r),
		"connection": connectionKind(r), "encrypted_files": encOn()})
}

var usernameOK = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,31}$`)

type newUser struct {
	Username string `json:"username"`
	Name     string `json:"name"`
	Password string `json:"password"`
	Admin    bool   `json:"admin"`
}

func (n *newUser) check() string {
	n.Username, n.Name = strings.ToLower(strings.TrimSpace(n.Username)), strings.TrimSpace(n.Name)
	if !usernameOK.MatchString(n.Username) {
		return "Usernames are 2 to 32 letters, numbers, dots or dashes"
	}
	if n.Name == "" {
		n.Name = n.Username
	}
	return passwordProblem(n.Password, n.Username, n.Name)
}

// setupAccounts creates the first (administrator) account and hands it everything already stored.
// The gate has already asked for UKDOCS_PASSWORD, if one is set.
func (s *Server) setupAccounts(w http.ResponseWriter, r *http.Request) {
	var in newUser
	if !readJSON(w, r, &in) {
		return
	}
	if msg := in.check(); msg != "" {
		httpErr(w, 422, msg)
		return
	}
	hash := hashPassword(in.Password)
	defer func() { // server-password sessions end once accounts exist
		if hasAccounts(DB) {
			_, _ = DB.Exec("delete from sessions where user_id=0")
		}
	}()
	var id int64
	err := tx(DB, func(t *sql.Tx) error {
		if hasAccounts(t) {
			return errNotFound
		}
		res, err := t.Exec("insert into users(username,name,pass_hash,admin,created) values(?,?,?,1,?)", in.Username, in.Name, hash, nowStr())
		if err != nil {
			return err
		}
		id, _ = res.LastInsertId()
		for _, table := range []string{"documents", "collections", "events"} {
			if _, err := t.Exec("update "+table+" set owner_id=?", id); err != nil {
				return err
			}
		}
		if _, err := t.Exec("update suggestion_dismissed set user_id=?", id); err != nil {
			return err
		}
		if _, err := t.Exec("update direct_debits set owner_id=?", id); err != nil {
			return err
		}
		return nil
	})
	if err == errNotFound {
		httpErr(w, 409, "Accounts are already set up. Sign in instead.")
		return
	} else if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	logSignin(r, in.Username, "account created")
	if err := startSession(w, r, id); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) login(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if !hasAccounts(DB) { // only the server password to check
		if password() != "" {
			if !s.serverPassword(w, r, in.Password) {
				return
			}
			if err := startSession(w, r, 0); err != nil {
				httpErr(w, 500, err.Error())
				return
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	name := strings.ToLower(strings.TrimSpace(in.Username))
	if len(name) > 64 || len(in.Password) > 200 {
		httpErr(w, 401, "Wrong username or password")
		return
	}
	here, anywhere := "login|"+limitKey(r)+"|"+name, "user|"+name
	device := knownDevice(r, name)
	if device != "" { // counted by itself, so other people's wrong tries don't shut this device out
		here = "device|" + device + "|" + name
	}
	if d := s.limit.wait(here); d > 0 {
		tooMany(w, d)
		return
	}
	if d := s.limit.wait(anywhere); d > 0 && device == "" {
		tooMany(w, d)
		return
	}
	// Count the attempt before checking it, or a burst of guesses would all be let through together.
	s.limit.fail(here, lockoutAfter)
	if device == "" {
		s.limit.fail(anywhere, lockoutAfter*2)
	}
	u, hash, found := loadUser(DB, "username=?", name)
	if !found {
		hash = dummyHash() // take as long as for a real user, so usernames cannot be probed by timing
	}
	fail := func(msg string) {
		logSignin(r, name, "failed")
		httpErr(w, 401, msg)
	}
	if !checkPassword(hash, in.Password) || !found || u.Disabled {
		fail("Wrong username or password")
		return
	}
	if u.TOTP {
		if strings.TrimSpace(in.Code) == "" {
			s.limit.refund(here) // not reset: that would allow endless guesses at the code
			if device == "" {
				s.limit.refund(anywhere)
			}
			writeJSON(w, 200, map[string]any{"need_code": true})
			return
		}
		var secret string
		var last int64
		_ = DB.QueryRow("select totp_secret,totp_last from users where id=?", u.ID).Scan(&secret, &last)
		step, ok := matchTOTP(secret, in.Code, last, time.Now())
		if !ok {
			fail("That code is not right, or has already been used")
			return
		}
		_, _ = DB.Exec("update users set totp_last=? where id=?", step, u.ID)
	}
	s.limit.ok(here)
	if device == "" { // otherwise each sign-in would hand strangers fresh guesses
		s.limit.ok(anywhere)
	}
	if weak := commonPassword(in.Password, u.Username, u.Name); weak != u.Weak {
		_, _ = DB.Exec("update users set weak=? where id=?", weak, u.ID)
	}
	logSignin(r, name, "signed in")
	if err := startSession(w, r, u.ID); err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_, _ = DB.Exec("delete from sessions where token_hash in (?,?)", tokenHash(c.Value), sessionKey(c.Value, 0))
	}
	w.Header().Set("Clear-Site-Data", `"cache"`)
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteStrictMode})
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) listUsers(w http.ResponseWriter, r *http.Request, me *User) {
	out := []any{}
	for _, row := range queryMaps(DB, "select id from users order by id") {
		u, _, _ := loadUser(DB, "id=?", row["id"])
		if me.Admin {
			u.Weak = false // theirs to know
			out = append(out, u)
		} else {
			out = append(out, map[string]any{"id": u.ID, "name": u.Name})
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) createUser(w http.ResponseWriter, r *http.Request, me *User) {
	if !me.Admin {
		httpErr(w, 403, "Only an administrator can add people")
		return
	}
	var in newUser
	if !readJSON(w, r, &in) {
		return
	}
	if msg := in.check(); msg != "" {
		httpErr(w, 422, msg)
		return
	}
	if _, err := DB.Exec("insert into users(username,name,pass_hash,admin,created) values(?,?,?,?,?)",
		in.Username, in.Name, hashPassword(in.Password), in.Admin, nowStr()); err != nil {
		httpErr(w, 409, "That username is taken")
		return
	}
	logSignin(r, in.Username, "account created by "+me.Username)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// patchUser lets an administrator reset a password or switch an account off. A reset signs the
// person out and removes their two-step code, and is recorded in their sign-in history.
func (s *Server) patchUser(w http.ResponseWriter, r *http.Request, me *User) {
	if !me.Admin {
		httpErr(w, 403, "Only an administrator can change accounts")
		return
	}
	id, _ := pathID(r)
	u, _, ok := loadUser(DB, "id=?", id)
	if !ok {
		httpErr(w, 404, "No such account")
		return
	}
	var in struct {
		Password *string `json:"password"`
		Disabled *bool   `json:"disabled"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	if u.ID == me.ID {
		httpErr(w, 422, "Change your own password under Your account")
		return
	}
	if in.Password != nil {
		if msg := passwordProblem(*in.Password, u.Username, u.Name); msg != "" {
			httpErr(w, 422, msg)
			return
		}
		_, _ = DB.Exec("update users set weak=0, pass_hash=?, totp_secret=null, totp_pending=null where id=?", hashPassword(*in.Password), u.ID)
		signOutEverywhere(u.ID, nil)
		logSignin(r, u.Username, "password reset by "+me.Username)
	}
	if in.Disabled != nil {
		_, _ = DB.Exec("update users set disabled=? where id=?", *in.Disabled, u.ID)
		signOutEverywhere(u.ID, nil)
		what := "switched on by "
		if *in.Disabled {
			what = "switched off by "
		}
		logSignin(r, u.Username, what+me.Username)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// confirmPassword re-checks the signed-in user's password before a sensitive change.
func (s *Server) confirmPassword(w http.ResponseWriter, me *User, pw string) bool {
	key := "confirm|" + me.Username
	if d := s.limit.wait(key); d > 0 {
		tooMany(w, d)
		return false
	}
	s.limit.fail(key, lockoutAfter)
	if _, hash, ok := loadUser(DB, "id=?", me.ID); !ok || !checkPassword(hash, pw) {
		httpErr(w, 403, "Your current password is not right")
		return false
	}
	s.limit.ok(key)
	return true
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, me *User) {
	var in struct{ Current, New string }
	if !readJSON(w, r, &in) || !s.confirmPassword(w, me, in.Current) {
		return
	}
	if msg := passwordProblem(in.New, me.Username, me.Name); msg != "" {
		httpErr(w, 422, msg)
		return
	}
	_, _ = DB.Exec("update users set weak=0, pass_hash=? where id=?", hashPassword(in.New), me.ID)
	signOutEverywhere(me.ID, r)
	logSignin(r, me.Username, "password changed")
	writeJSON(w, 200, map[string]any{"ok": true})
}

// twoStep has three actions: "start" (returns a key for an authenticator app), "confirm"
// (switches it on once a code from the app works) and "off".
func (s *Server) twoStep(w http.ResponseWriter, r *http.Request, me *User) {
	var in struct{ Action, Password, Code string }
	if !readJSON(w, r, &in) {
		return
	}
	switch in.Action {
	case "start":
		if !s.confirmPassword(w, me, in.Password) {
			return
		}
		b := make([]byte, 20)
		_, _ = rand.Read(b)
		secret := b32.EncodeToString(b)
		_, _ = DB.Exec("update users set totp_pending=? where id=?", secret, me.ID)
		writeJSON(w, 200, map[string]any{"secret": secret,
			"uri": "otpauth://totp/Letterbox:" + url.PathEscape(me.Username) + "?secret=" + secret + "&issuer=Letterbox"})
	case "confirm":
		var secret sql.NullString
		_ = DB.QueryRow("select totp_pending from users where id=?", me.ID).Scan(&secret)
		step, ok := matchTOTP(secret.String, in.Code, 0, time.Now())
		if secret.String == "" || !ok {
			httpErr(w, 422, "That code is not right. Check the time on your phone and try the next one.")
			return
		}
		_, _ = DB.Exec("update users set totp_secret=?, totp_pending=null, totp_last=? where id=?", secret.String, step, me.ID)
		signOutEverywhere(me.ID, r)
		logSignin(r, me.Username, "two-step sign-in switched on")
		writeJSON(w, 200, map[string]any{"ok": true})
	case "off":
		if !s.confirmPassword(w, me, in.Password) {
			return
		}
		_, _ = DB.Exec("update users set totp_secret=null, totp_pending=null where id=?", me.ID)
		logSignin(r, me.Username, "two-step sign-in switched off")
		writeJSON(w, 200, map[string]any{"ok": true})
	default:
		httpErr(w, 422, "action must be start, confirm or off")
	}
}

func (s *Server) signins(w http.ResponseWriter, r *http.Request, me *User) {
	where, args := "where username=?", []any{me.Username}
	if me.Admin {
		where, args = "", nil
	}
	writeJSON(w, 200, queryMaps(DB, "select ts,username,ip,what from signins "+where+" order by id desc limit 100", args...))
}

// resetPassword is for someone locked out: run "letterbox reset-password <username>" on the server.
func resetPassword(username string) (string, error) {
	u, _, ok := loadUser(DB, "username=?", strings.ToLower(username))
	if !ok {
		return "", fmt.Errorf("no account called %q", username)
	}
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	pw := base64.RawURLEncoding.EncodeToString(b)
	if _, err := DB.Exec("update users set weak=0, pass_hash=?, totp_secret=null, totp_pending=null, disabled=0 where id=?", hashPassword(pw), u.ID); err != nil {
		return "", err
	}
	signOutEverywhere(u.ID, nil)
	_, _ = DB.Exec("insert into signins(ts,username,ip,what) values(?,?,?,?)", nowStr(), u.Username, "server", "password reset from the command line")
	return pw, nil
}
