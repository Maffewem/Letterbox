package main

import (
	"fmt"
	"net/http"
	"testing"
	"time"
)

func inDays(n int) string { return time.Now().AddDate(0, 0, n).Format("2006-01-02") }

func ukDay(iso string) string { d, _ := parseDay(iso); return d.Format("2 January 2006") }

func gasBill(ref, due, amount string) string {
	return fmt.Sprintf("British Gas\nYour energy statement\nStatement date: %s\nElectricity 412 kWh used. Standing charge applies.\nReference %s\nTotal amount due: £%s\nPayment due by %s\n", ukDay(daysBefore(due, 21)), ref, amount, ukDay(due))
}

func remind(t *testing.T, h http.Handler) map[int]map[string]any {
	t.Helper()
	code, l := callList(h, "/api/reminders?days=90")
	if code != 200 {
		t.Fatal(code)
	}
	out := map[int]map[string]any{}
	for _, r := range l {
		out[int(r["id"].(float64))] = r
	}
	return out
}

func billState(r map[string]any) string {
	b, _ := r["bill"].(map[string]any)
	return str(b["state"])
}

func docNo(m map[string]any) int { return int(m["id"].(float64)) }

func TestBillsStayUntilPaid(t *testing.T) {
	h := setup(t)
	due := docNo(upload(h, "a.txt", gasBill("AA1", inDays(10), "142.17")))
	late := docNo(upload(h, "b.txt", gasBill("BB2", inDays(-5), "88.40")))
	old := docNo(upload(h, "c.txt", gasBill("CC3", inDays(-200), "70.00")))
	r := remind(t, h)
	eq(t, "due", billState(r[due]), "due")
	eq(t, "late", billState(r[late]), "late")
	if r[old] != nil {
		t.Fatal("old paperwork scanned today must not be listed as late")
	}
	// a bill that went unpaid for months, but was added at the time, stays on the list
	for q, a := range map[string]any{"update documents set due_date=?, added='2020-01-01T00:00:00' where id=?": inDays(-120), "update settings set value=? where key='bills_since' and ?>0": "2020-01-01"} {
		if _, err := DB.Exec(q, a, late); err != nil {
			t.Fatal(err)
		}
	}
	eq(t, "still late", billState(remind(t, h)[late]), "late")

	_, b := call(h, "POST", "/api/documents/bulk", map[string]any{"ids": []int{late, due}, "paid": true})
	eq(t, "paid", b["done"], 2.0)
	if len(remind(t, h)) != 0 {
		t.Fatal("paid bills must leave the list")
	}
	_, d := call(h, "GET", "/api/documents/"+itoa(due), nil)
	eq(t, "paid on", d["paid_on"], inDays(0))
	call(h, "POST", "/api/documents/bulk", map[string]any{"ids": []int{due}, "paid": false})
	eq(t, "undone", billState(remind(t, h)[due]), "due")
}

func TestOnlyBillsCanBePaid(t *testing.T) {
	h := setup(t)
	mot := docNo(upload(h, "mot.txt", "MOT test certificate\nVehicle registration AB12 CDE\nExpiry date: "+ukDay(inDays(40))+"\n"))
	appt := docNo(upload(h, "nhs.txt", "NHS\nHospital clinic\nDear patient\nYour appointment is on "+ukDay(inDays(12))+"\n"))
	r := remind(t, h)
	if r[mot] == nil || r[mot]["bill"] != nil || r[mot]["expiry"] != true {
		t.Fatalf("mot: %v", r[mot])
	}
	if r[appt] == nil || r[appt]["bill"] != nil || r[appt]["appointment"] != true {
		t.Fatalf("appointment: %v", r[appt])
	}
	_, b := call(h, "POST", "/api/documents/bulk", map[string]any{"ids": []int{mot}, "paid": true})
	if b["done"] != 0.0 || len(b["skipped"].([]any)) != 1 {
		t.Fatalf("an MOT is not a bill: %v", b)
	}
}

func TestDueMeaning(t *testing.T) {
	d, _ := parseDay("2027-02-01")
	for s, want := range map[string]string{
		"Payment due by 1 February 2027": "payment", "Amount due: £5. Please pay by 1 February 2027": "payment",
		"Renewal date: 1 February 2027": "expiry", "Valid until 1 February 2027": "expiry", "Due date 1 February 2027": "", "Written 1 February 2027": "",
	} {
		eq(t, s, dueMeaning(s, d), want)
	}
}

func TestCouncilTaxInstalment(t *testing.T) {
	row := map[string]any{"doc_type": "Council tax bill", "due_date": "2027-04-01", "amount": 1987.32, "content": "Payable in 10 instalments of £198.73. Payment due 01/04/2027"}
	b := billOf(row, false, "2026-01-01", "2027-03-01")
	if b == nil || !b.Instalment || *b.Amount != 198.73 {
		t.Fatalf("%+v", b)
	}
	row["amount"] = -20.0
	if billOf(row, false, "2026-01-01", "2027-03-01") != nil {
		t.Fatal("in credit is not a bill to pay")
	}
}

func TestDirectDebitIsPerPerson(t *testing.T) {
	_, alex, sam := household(t)
	a := docNo(upload(alex, "a.txt", gasBill("AA1", inDays(10), "142.17")))
	a2 := docNo(upload(alex, "a2.txt", gasBill("AA2", inDays(-3), "150.00")))
	s := docNo(upload(sam, "s.txt", gasBill("SS1", inDays(9), "61.00")))
	p := "/api/documents/" + itoa(a) + "/direct-debit"
	eq(t, "someone else's", send(sam, "POST", p, map[string]any{"on": true}).Code, 404)
	send(alex, "PATCH", "/api/documents/"+itoa(a), map[string]any{"shared": true})
	eq(t, "shared, not theirs", send(sam, "POST", p, map[string]any{"on": true}).Code, 403)
	eq(t, "no answer given", send(alex, "POST", p, map[string]any{}).Code, 422)
	eq(t, "on", send(alex, "POST", p, map[string]any{"on": true}).Code, 200)
	r := remind(t, alex)
	eq(t, "leaves the account", billState(r[a]), "debit")
	if r[a2] != nil {
		t.Fatal("a Direct Debit is never late")
	}
	eq(t, "sam pays by hand", billState(remind(t, sam)[s]), "due")
	send(alex, "POST", p, map[string]any{"on": false})
	eq(t, "off", billState(remind(t, alex)[a2]), "late")

	send(sam, "POST", "/api/documents/bulk", map[string]any{"ids": []int{a2}, "paid": true})
	eq(t, "private bill untouched", billState(remind(t, alex)[a2]), "late")
}

func TestShreddingCanBeTakenBack(t *testing.T) {
	h := setup(t)
	id := docNo(upload(h, "p60.txt", samples["p60"]))
	bulk := func(on bool) map[string]any {
		_, b := call(h, "POST", "/api/documents/bulk", map[string]any{"ids": []int{id}, "shredded": on})
		return b
	}
	call(h, "PATCH", "/api/documents/"+itoa(id), map[string]any{"verified": true})
	_, b := call(h, "POST", "/api/backup", nil)
	send(h, "GET", "/api/backups/"+str(b["name"]), nil)
	eq(t, "shredded", bulk(true)["done"], 1.0)
	bulk(false)
	bulk(false) // nothing left to undo, so no second entry in the log
	_, d := call(h, "GET", "/api/documents/"+itoa(id), nil)
	eq(t, "back", d["shred"].(map[string]any)["verdict"], "ready")
	eq(t, "logged once", len(queryMaps(DB, "select 1 from events where action='shredding undone'")), 1)
}

func TestUpgradeAddsBills(t *testing.T) {
	h := setup(t)
	id := docNo(upload(h, "a.txt", gasBill("AA1", inDays(-20), "20.00")))
	for _, q := range []string{"alter table documents drop column paid_on", "drop table direct_debits", "delete from settings where key='bills_since'",
		"update documents set due_date='2024-01-05', added='2024-01-01T00:00:00'"} {
		if _, err := DB.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	DB.Close()
	var err error
	if DB, err = openDB(); err != nil {
		t.Fatal(err)
	}
	if remind(t, h)[id] != nil {
		t.Fatal("upgrading must not turn years of old bills into late ones")
	}
}

// Paper is shredded on the strength of a backup, so one must never claim a document that just missed it.
func TestBackupNeverClaimsWhatItMissed(t *testing.T) {
	h := setup(t)
	upload(h, "gas.txt", samples["gas"])
	b, err := makeBackup()
	if err != nil {
		t.Fatal(err)
	}
	id := docNo(upload(h, "p60.txt", samples["p60"]))
	if added := str(queryMaps(DB, "select added from documents where id=?", id)[0]["added"]); added <= backupTime(b.Name) {
		t.Fatalf("added %s, after the backup of %s", added, backupTime(b.Name))
	}
}
