package main

// Bills: which documents ask for money by a date, whether they have been paid, and which senders take the
// money by Direct Debit. Letterbox only records this. It never makes a payment.

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// billTypes are asking for money whenever they carry a due date, unless the page calls that date something else.
var billTypes = []string{"Utility bill", "Council tax bill", "Invoice / Receipt", "Self Assessment"}

var (
	dueExpiry  = regexp.MustCompile(`(?i)\b(?:expir\w*|valid|renew\w*|ends?|end date)\b`)
	duePayment = regexp.MustCompile(`(?i)\bpay(?:ment|able)?\b|\b(?:amount|balance|total|invoice|bill) (?:is )?due\b`)
	instalment = regexp.MustCompile(`(?i)\binstal+ments? of\s+£?\s?(\d[\d,]*\.\d\d)`)
)

// dueMeaning says what a due date on the page is for: "payment", "expiry", or "" when the words don't say.
func dueMeaning(text string, due time.Time) string {
	for _, d := range findDates(text) {
		w := before(text, d.p, 40)
		if !d.d.Equal(due) || !dueKW.MatchString(w) {
			continue
		}
		switch {
		case dueExpiry.MatchString(w):
			return "expiry"
		case duePayment.MatchString(w):
			return "payment"
		}
		return ""
	}
	return ""
}

// Bill is what a document asks you to pay. State is due, late, paid, debit (the bank pays it), taken (a
// Direct Debit whose date has passed) or old (long past when Letterbox first saw it, so taken as settled).
type Bill struct {
	State      string   `json:"state"`
	Amount     *float64 `json:"amount"`
	Instalment bool     `json:"instalment"` // Amount is one instalment, not the whole bill
	PaidOn     string   `json:"paid_on,omitempty"`
	Debit      bool     `json:"direct_debit"`
}

func daysBefore(day string, n int) string {
	d, ok := parseDay(day)
	if !ok {
		return ""
	}
	return dateOnly(d.AddDate(0, 0, -n))
}

// billOf reads a documents row. since is the earliest due date that can count as late.
func billOf(d map[string]any, debit bool, since, today string) *Bill {
	typ, due := str(d["doc_type"]), str(d["due_date"])
	if due == "" || idTypes[typ] || typ == "MOT certificate" {
		return nil
	}
	meta := map[string]any{}
	_ = json.Unmarshal([]byte(str(d["uk_meta"])), &meta)
	if meta["appointment"] == due || meta["expiry"] == due || meta["payment"] != due && !slices.Contains(billTypes, typ) {
		return nil
	}
	b := &Bill{PaidOn: str(d["paid_on"]), Debit: debit}
	if v, ok := d["amount"].(float64); ok {
		if v <= 0 { // in credit: nothing to pay
			return nil
		}
		b.Amount = &v
	}
	if typ == "Council tax bill" {
		if m := instalment.FindStringSubmatch(str(d["content"])); m != nil {
			if v, err := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", ""), 64); err == nil && v > 0 {
				b.Amount, b.Instalment = &v, true
			}
		}
	}
	added := str(d["added"])
	switch {
	case b.PaidOn != "":
		b.State = "paid"
	case debit && due < today:
		b.State = "taken"
	case debit:
		b.State = "debit"
	case due >= today:
		b.State = "due"
	case due < since || len(added) >= 10 && due < daysBefore(added[:10], 30):
		b.State = "old"
	default:
		b.State = "late"
	}
	return b
}

func todayStr() string { return time.Now().Format("2006-01-02") }

func billsSince(q Q) string { return getSetting(q, "bills_since") }

// startBills remembers when bills began to be tracked, so an existing library's old bills are not all late.
func startBills(db *sql.DB) error {
	if billsSince(db) != "" {
		return nil
	}
	return setSetting(db, "bills_since", daysBefore(todayStr(), 30))
}

// debitKey is how a sender's Direct Debit setting is found. It belongs to the document's owner: two people in
// one home can pay the same company in different ways.
func debitKey(owner, sender any) string {
	if owner == nil {
		owner = int64(0)
	}
	return str(owner) + "/" + str(sender)
}

func debits(q Q) map[string]bool {
	out := map[string]bool{}
	for _, r := range queryMaps(q, "select owner_id,correspondent_id from direct_debits") {
		out[debitKey(r["owner_id"], r["correspondent_id"])] = true
	}
	return out
}

func billFor(q Q, row map[string]any) *Bill {
	return billOf(row, debits(q)[debitKey(row["owner_id"], row["correspondent_id"])], billsSince(q), todayStr())
}

// setPaid records a bill as paid today, or takes that back. It says why when it could not.
func setPaid(t Q, id int64, paid bool) (string, error) {
	rows := queryMaps(t, "select * from documents where id=?", id)
	if len(rows) == 0 {
		return "not found", nil
	}
	if b := billFor(t, rows[0]); b == nil {
		return "it isn't a bill with a date to pay by", nil
	} else if paid == (b.PaidOn != "") {
		return "", nil // already so: keep the first date
	}
	var on any
	act := "bill marked unpaid"
	if paid {
		on, act = todayStr(), "bill paid"
	}
	if _, err := t.Exec("update documents set paid_on=? where id=?", on, id); err != nil {
		return "", err
	}
	logEvent(t, &id, str(rows[0]["title"]), act, "")
	return "", nil
}

func (s *Server) setDebit(w http.ResponseWriter, r *http.Request) {
	id, _ := pathID(r)
	var b struct {
		On *bool `json:"on"`
	}
	if json.NewDecoder(r.Body).Decode(&b) != nil || b.On == nil {
		httpErr(w, 422, "Say on: true or false")
		return
	}
	uid := uidOf(r)
	if uid != 0 && ownerOf(DB, id) != uid {
		httpErr(w, 403, "Only the person who added this can say how it is paid")
		return
	}
	rows := queryMaps(DB, "select d.title,d.correspondent_id,c.name from documents d left join correspondents c on c.id=d.correspondent_id where d.id=?", id)
	if len(rows) == 0 {
		httpErr(w, 404, "Document not found")
		return
	}
	if rows[0]["correspondent_id"] == nil {
		httpErr(w, 422, "Say who this is from first, so Letterbox knows which bills are paid this way")
		return
	}
	err := tx(DB, func(t *sql.Tx) error {
		q, act := "delete from direct_debits where owner_id=? and correspondent_id=?", "direct debit off"
		if *b.On {
			q, act = "insert or ignore into direct_debits(owner_id,correspondent_id) values(?,?)", "direct debit on"
		}
		if _, err := t.Exec(q, ownerOf(t, id), rows[0]["correspondent_id"]); err != nil {
			return err
		}
		logEvent(t, &id, str(rows[0]["title"]), act, str(rows[0]["name"]))
		return nil
	})
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	d, _ := docDict(DB, id, uid, true)
	writeJSON(w, 200, d)
}

// reminders is what is coming up: bills until they are paid, and other dates from a month ago onwards.
func (s *Server) reminders(w http.ResponseWriter, r *http.Request) {
	days := qInt(r, "days", 90)
	now, today := time.Now(), todayStr()
	lo, hi := daysBefore(today, 30), dateOnly(now.AddDate(0, 0, days))
	idHi := dateOnly(now.AddDate(0, 0, max(days, 183)))
	since, dd := billsSince(DB), debits(DB)
	rows := queryMaps(DB, `select d.id,d.title,d.due_date,d.doc_type,d.amount,d.added,d.paid_on,d.uk_meta,d.owner_id,d.correspondent_id,c.name correspondent,
		case when d.doc_type='Council tax bill' then d.content end content
		from `+docsFor(uidOf(r))+` d left join correspondents c on c.id=d.correspondent_id
		where d.archived=0 and d.due_date between ? and ? order by d.due_date,d.id`, min(lo, since), idHi)
	t0, _ := parseDay(today)
	out := []map[string]any{}
	for _, r := range rows {
		due, typ := str(r["due_date"]), str(r["doc_type"])
		d, ok := parseDay(due)
		if !ok || due > hi && !idTypes[typ] {
			continue
		}
		b := billOf(r, dd[debitKey(r["owner_id"], r["correspondent_id"])], since, today)
		if b == nil && due < lo || b != nil && b.State != "due" && b.State != "late" && b.State != "debit" {
			continue
		}
		meta := map[string]any{}
		_ = json.Unmarshal([]byte(str(r["uk_meta"])), &meta)
		out = append(out, map[string]any{"id": r["id"], "title": r["title"], "due_date": due, "doc_type": typ, "amount": r["amount"],
			"correspondent": r["correspondent"], "days": int(d.Sub(t0).Hours() / 24), "bill": b,
			"expiry": idTypes[typ] || meta["expiry"] == due, "appointment": meta["appointment"] == due})
	}
	writeJSON(w, 200, out)
}
