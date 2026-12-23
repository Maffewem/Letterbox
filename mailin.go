package main

// Email-in: forward bills and letters to a dedicated mailbox and Letterbox files the attachments.
// Configure UKDOCS_IMAP_HOST / _USER / _PASSWORD (use an app password) and, strongly recommended,
// UKDOCS_IMAP_ALLOW (comma-separated senders allowed to add documents). Polls every
// UKDOCS_IMAP_INTERVAL seconds, reads only UNSEEN mail and marks it Seen once filed.
// Nothing is ever deleted from the mailbox.

import (
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/emersion/go-imap"
	"github.com/emersion/go-imap/client"
	gomail "github.com/emersion/go-message/mail"
)

const (
	minImage  = 15000 // skip logos / tracking pixels
	maxAttach = 40 << 20
)

var mailStatus = struct {
	sync.Mutex
	enabled bool
	lastOK  any
	err     any
	filed   int
}{lastOK: nil, err: nil}

func mailStatusSnapshot() map[string]any {
	mailStatus.Lock()
	defer mailStatus.Unlock()
	return map[string]any{"enabled": mailStatus.enabled, "last_ok": mailStatus.lastOK, "error": mailStatus.err, "filed": mailStatus.filed}
}

func senderAllowed(from string) bool {
	allow := imapAllow()
	if len(allow) == 0 {
		return true
	}
	addr := strings.ToLower(from)
	if a, err := mail.ParseAddress(from); err == nil {
		addr = strings.ToLower(a.Address)
	}
	for _, a := range allow {
		if addr == a || (strings.HasPrefix(a, "@") && strings.HasSuffix(addr, a)) {
			return true
		}
	}
	return false
}

type MailResult struct {
	Name      string
	Duplicate bool
	Err       string
}

// fileMessage files one message into Letterbox. Returns one result per document (empty if nothing usable).
func fileMessage(r io.Reader) ([]MailResult, bool, error) {
	mr, err := gomail.CreateReader(r)
	if err != nil {
		return nil, false, err
	}
	from := mr.Header.Get("From")
	if !senderAllowed(from) {
		return nil, false, nil
	}
	subject, _ := mr.Header.Subject()
	subject = strings.TrimSpace(subject)
	if subject == "" {
		subject = "Email"
	}
	date := mr.Header.Get("Date")
	tmp, err := os.MkdirTemp(sub("tmp"), "mail")
	if err != nil {
		return nil, true, err
	}
	defer os.RemoveAll(tmp)
	var out []MailResult
	n := 0
	plain := ""
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		switch h := p.Header.(type) {
		case *gomail.InlineHeader:
			ct, _, _ := h.ContentType()
			if ct == "text/plain" && plain == "" {
				b, _ := io.ReadAll(io.LimitReader(p.Body, 2<<20))
				plain = strings.TrimSpace(string(b))
			}
		case *gomail.AttachmentHeader:
			name, _ := h.Filename()
			ext := strings.ToLower(filepath.Ext(name))
			if name == "" || !supported(ext) {
				continue
			}
			data, _ := io.ReadAll(io.LimitReader(p.Body, maxAttach+1))
			if len(data) == 0 || len(data) > maxAttach || (imageExt[ext] && len(data) < minImage) {
				continue
			}
			n++
			fp := filepath.Join(tmp, fmt.Sprintf("%d%s", n, tidyExt(name)))
			if os.WriteFile(fp, data, 0o644) != nil {
				continue
			}
			res, err := ingestFile(fp, name, "email")
			if err != nil {
				out = append(out, MailResult{Name: name, Err: err.Error()})
			} else {
				out = append(out, MailResult{Name: name, Duplicate: res.Duplicate})
			}
		}
	}
	if n == 0 && len([]rune(plain)) > 80 { // no attachments: keep the message text itself (e.g. an e-receipt)
		fp := filepath.Join(tmp, "email.txt")
		_ = os.WriteFile(fp, []byte(fmt.Sprintf("%s\nFrom: %s\nDate: %s\n\n%s", subject, from, date, plain)), 0o644)
		safe := strings.TrimSpace(strings.Map(func(c rune) rune {
			if unicode.IsLetter(c) || unicode.IsDigit(c) || c == ' ' || c == '-' || c == '_' {
				return c
			}
			return -1
		}, subject))
		if r := []rune(safe); len(r) > 60 {
			safe = strings.TrimSpace(string(r[:60]))
		}
		if safe == "" {
			safe = "Email"
		}
		res, err := ingestFile(fp, safe+".txt", "email")
		if err != nil {
			out = append(out, MailResult{Name: safe, Err: err.Error()})
		} else {
			out = append(out, MailResult{Name: safe + ".txt", Duplicate: res.Duplicate})
		}
	}
	return out, true, nil
}

func pollOnce() (int, error) {
	host := imapHost()
	if host == "" {
		return 0, nil
	}
	addr := fmt.Sprintf("%s:%d", host, imapPort())
	var c *client.Client
	var err error
	if imapPort() != 143 {
		c, err = client.DialTLS(addr, nil)
	} else {
		c, err = client.Dial(addr)
	}
	if err != nil {
		return 0, err
	}
	defer c.Logout()
	if imapPort() == 143 { // never send the mailbox password unencrypted
		if err := c.StartTLS(&tls.Config{ServerName: host}); err != nil {
			return 0, fmt.Errorf("the mail server would not switch to an encrypted connection: %w", err)
		}
	}
	if err := c.Login(imapUser(), imapPassword()); err != nil {
		return 0, err
	}
	if _, err := c.Select(imapFolder(), false); err != nil {
		return 0, err
	}
	crit := imap.NewSearchCriteria()
	crit.WithoutFlags = []string{imap.SeenFlag}
	uids, err := c.Search(crit)
	if err != nil {
		return 0, err
	}
	filed := 0
	section := &imap.BodySectionName{Peek: true}
	for _, seq := range uids {
		set := new(imap.SeqSet)
		set.AddNum(seq)
		msgs := make(chan *imap.Message, 1)
		done := make(chan error, 1)
		go func() { done <- c.Fetch(set, []imap.FetchItem{section.FetchItem()}, msgs) }()
		var results []MailResult
		allowed, parsed := true, false
		for m := range msgs {
			body := m.GetBody(section)
			if body == nil {
				continue
			}
			res, ok, perr := fileMessage(body)
			if perr == nil {
				results, allowed, parsed = res, ok, true
			}
		}
		if err := <-done; err != nil {
			return filed, err
		}
		if !parsed {
			continue
		}
		okAny := false
		for _, r := range results {
			if r.Err == "" {
				okAny = true
				if !r.Duplicate {
					filed++
				}
			}
		}
		// mark Seen only when something was filed or the sender isn't allowed (don't re-scan forever)
		if okAny || !allowed || len(results) == 0 {
			item := imap.FormatFlagsOp(imap.AddFlags, true)
			if err := c.Store(set, item, []any{imap.SeenFlag}, nil); err != nil {
				return filed, err
			}
		}
	}
	return filed, nil
}

var mailStop = make(chan struct{})

func startMailIn() {
	mailStatus.Lock()
	mailStatus.enabled = imapHost() != "" && imapUser() != ""
	en := mailStatus.enabled
	mailStatus.Unlock()
	if !en {
		return
	}
	go func() {
		for {
			n, err := pollOnce()
			mailStatus.Lock()
			if err != nil {
				e := err.Error()
				if len(e) > 200 {
					e = e[:200]
				}
				mailStatus.err = e
				log.Printf("email-in failed: %v", err)
			} else {
				mailStatus.filed += n
				mailStatus.lastOK, mailStatus.err = nowStr(), nil
			}
			mailStatus.Unlock()
			select {
			case <-mailStop:
				return
			case <-time.After(time.Duration(imapInterval() * float64(time.Second))):
			}
		}
	}()
}
