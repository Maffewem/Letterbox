package main

import "testing"

func TestTitlesCarryDates(t *testing.T) {
	d, _ := parseDay("2026-11-28")
	for typ, want := range map[string]string{
		"Payslip": "Acme – Payslip – 28 Nov 2026", "P45": "Acme – P45 – 28 Nov 2026", "P60": "Acme – P60 – 2026/27",
		"Tax code notice": "Acme – Tax code notice – 2026/27 – 28 Nov 2026", "Utility bill": "Acme – Utility bill – 28 Nov 2026",
	} {
		eq(t, typ, buildTitle("Acme", typ, d, true, "2026/27", "x.pdf"), want)
	}
	eq(t, "no date", buildTitle("Acme", "Payslip", d, false, "2026/27", "x.pdf"), "Acme – Payslip – 2026/27")
}

func TestTitlesFollowCorrections(t *testing.T) {
	h := setup(t)
	id := upload(h, "p.txt", "Northfield Engineering Ltd\nPayslip\nPay date: 28 November 2026\nNet pay £2,000.00\nGross pay £3,000.00\n")["id"]
	title := func() string { return str(queryMaps(DB, "select title from documents where id=?", id)[0]["title"]) }
	path := "/api/documents/" + itoa(int(id.(float64)))
	was := title()
	eq(t, "new", was, "Northfield Engineering Ltd – Payslip – 28 Nov 2026")
	send(h, "PATCH", path, map[string]any{"title": was, "doc_date": "2026-10-28", "correspondent": "Northfield"})
	eq(t, "corrected", title(), "Northfield – Payslip – 28 Oct 2026")
	send(h, "PATCH", path, map[string]any{"title": "October pay"})
	send(h, "PATCH", path, map[string]any{"title": "October pay", "doc_date": "2026-09-28"})
	eq(t, "mine", title(), "October pay")

	exec := func(q string, a ...any) {
		if _, err := DB.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	exec("delete from settings where key='titles_dated'")
	if err := dateOldTitles(DB); err != nil {
		t.Fatal(err)
	}
	eq(t, "still mine", title(), "October pay")
	exec("delete from settings where key='titles_dated'")
	exec("update documents set title='Northfield – Payslip – 2026/27' where id=?", id)
	if err := dateOldTitles(DB); err != nil {
		t.Fatal(err)
	}
	eq(t, "old title", title(), "Northfield – Payslip – 28 Sep 2026")
}
