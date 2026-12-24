package main

import (
	"encoding/json"
	"net/http"
	"testing"
)

const passportText = "UNITED KINGDOM OF GREAT BRITAIN\nPASSPORT\nNationality BRITISH CITIZEN\nDate of issue: 3 March 2026\n"
const invoiceText = "Acme Plumbing Ltd\nInvoice\nDate: 3 March 2026\nTotal due £431.77\nVAT £71.96\n"

func taxYearOf(t *testing.T, id any) string {
	t.Helper()
	return str(queryMaps(DB, "select tax_year from documents where id=?", id)[0]["tax_year"])
}

func total(t *testing.T, h http.Handler, path string) int {
	t.Helper()
	var out struct{ Total int }
	if err := json.Unmarshal(send(h, "GET", path, nil).Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Total
}

func TestTaxYearOnlyOnMoneyPapers(t *testing.T) {
	h := setup(t)
	pass, inv := upload(h, "passport.txt", passportText)["id"], upload(h, "invoice.txt", invoiceText)["id"]
	eq(t, "passport", taxYearOf(t, pass), "")
	eq(t, "invoice", taxYearOf(t, inv), "2025/26")

	patch := func(id any, m map[string]any) {
		t.Helper()
		if w := send(h, "PATCH", "/api/documents/"+itoa(int(id.(float64))), m); w.Code != 200 {
			t.Fatal(w.Body)
		}
	}
	patch(pass, map[string]any{"doc_type": "Payslip"})
	eq(t, "now a payslip", taxYearOf(t, pass), "2025/26")
	patch(pass, map[string]any{"doc_date": "2026-05-01"})
	eq(t, "date corrected", taxYearOf(t, pass), "2026/27")
	patch(pass, map[string]any{"doc_type": "Passport", "tax_year": "2026/27"})
	eq(t, "a passport again", taxYearOf(t, pass), "")
	patch(inv, map[string]any{"tax_year": "2019/20"})
	patch(inv, map[string]any{"doc_date": "2026-05-02"})
	eq(t, "typed in, so kept", taxYearOf(t, inv), "2019/20")
	patch(inv, map[string]any{"tax_year": nil})
	patch(inv, map[string]any{"title": "Plumber"})
	eq(t, "removed, so stays removed", taxYearOf(t, inv), "")

	if n := total(t, h, "/api/documents?year=2026"); n != 2 {
		t.Error("year filter:", n)
	}
	if n := total(t, h, "/api/documents?year=2025"); n != 0 {
		t.Error("other year:", n)
	}
}

func TestOldTaxYearsAreTidiedOnce(t *testing.T) {
	h := setup(t)
	pass, edited, typed, inv := upload(h, "a.txt", passportText)["id"], upload(h, "b.txt", passportText+"2")["id"], upload(h, "c.txt", passportText+"3")["id"], upload(h, "d.txt", invoiceText)["id"]
	run := func(q string, a ...any) {
		t.Helper()
		if _, err := DB.Exec(q, a...); err != nil {
			t.Fatal(err)
		}
	}
	run("delete from settings where key='tax_years_tidied'")
	run("update documents set tax_year='2025/26'")
	run("update documents set edited=1 where id in (?,?)", edited, typed)
	run("update documents set tax_year='2022/23' where id=?", typed)
	for range 2 {
		if err := dropOldTaxYears(DB); err != nil {
			t.Fatal(err)
		}
	}
	eq(t, "untouched", taxYearOf(t, pass), "")
	eq(t, "edited elsewhere", taxYearOf(t, edited), "")
	eq(t, "typed in", taxYearOf(t, typed), "2022/23")
	eq(t, "invoice", taxYearOf(t, inv), "2025/26")
	run("update documents set tax_year='2025/26' where id=?", pass)
	if err := dropOldTaxYears(DB); err != nil {
		t.Fatal(err)
	}
	eq(t, "added by hand later", taxYearOf(t, pass), "2025/26")
}

func TestMoneyTypesExist(t *testing.T) {
	known := map[string]bool{}
	for _, n := range allTypes {
		known[n] = true
	}
	for _, n := range moneyTypes {
		if !known[n] {
			t.Error("unknown type", n)
		}
	}
}
