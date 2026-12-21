package main

import (
	"strings"
	"testing"
	"time"
)

var today = time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC)

var samples = map[string]string{
	"p60":     "P60 End of Year Certificate\nTax year to 5 April 2025\nEmployer: Acme Widgets Ltd, 12 High Street, Leeds LS1 4AB\nEmployee's National Insurance number: AB123456C\nPay and Income Tax details\nTotal for year: £42,350.00   Tax deducted: £6,120.40\nPlease keep this certificate in a safe place. HM Revenue & Customs",
	"council": "Leeds City Council\nCouncil Tax Bill 2025/26\nDate of issue: 14/03/2025\nProperty: 5 Park Lane, Leeds LS6 2QR   Band D\nTotal amount payable for the year: £1,987.32\nPayable in 10 instalments of £198.73. Payment due 01/04/2025",
	"gas":     "British Gas\nYour energy statement\nStatement date: 3 March 2026\nAccount number: 12345678\nElectricity 412 kWh used. Gas 1,204 kWh. Standing charge applies. Meter reading submitted.\nTotal amount due: £142.17\nPayment due by 24 March 2026\nBritish Gas Trading Ltd, Company number 03078711, VAT GB 232 8770 33",
	"mot":     "MOT test certificate\nVehicle registration: AB12 CDE\nDate of test: 02/06/2026\nOdometer reading: 48,210 miles\nTest result: PASS\nMOT expiry date: 01 June 2027\nDriver and Vehicle Standards Agency",
	"will":    "THIS IS THE LAST WILL AND TESTAMENT of Jane Smith of 1 Station Road, Bristol BS1 5TR\ndated 9 January 2020. I appoint my brother as executor.",
	"bank":    "Monzo Bank\nBank statement\nStatement date: 30 September 2025\nSort code 04-00-04  Account number 12345678\nOpening balance £1,200.00  Closing balance £1,415.50\nPaid in £1,900.00  Paid out £1,684.50",
}

func eq(t *testing.T, name string, got, want any) {
	t.Helper()
	if got != want {
		t.Errorf("%s: got %v, want %v", name, got, want)
	}
}

func hasSens(a Analysis, s string) bool {
	v, _ := a.Meta["sensitive"].([]string)
	for _, x := range v {
		if x == s {
			return true
		}
	}
	return false
}

func TestTaxYearBoundaries(t *testing.T) {
	d := func(y, m, dd int) time.Time { return time.Date(y, time.Month(m), dd, 0, 0, 0, 0, time.UTC) }
	eq(t, "5 Apr", taxYearFor(d(2025, 4, 5)), "2024/25")
	eq(t, "6 Apr", taxYearFor(d(2025, 4, 6)), "2025/26")
	eq(t, "1 Jan", taxYearFor(d(2026, 1, 1)), "2025/26")
}

func TestUKDateOrder(t *testing.T) {
	d := findDates("Issued 03/04/2025")
	if len(d) != 1 || dateOnly(d[0].d) != "2025-04-03" {
		t.Fatalf("day-first failed: %v", d)
	}
	eq(t, "1st of March", dateOnly(findDates("1st of March 2024")[0].d), "2024-03-01")
	eq(t, "31/02", len(findDates("31/02/2024")), 0)
}

func TestP60(t *testing.T) {
	a := analyse(samples["p60"], "p60.pdf", today)
	eq(t, "type", a.DocType, "P60")
	eq(t, "ty", a.TaxYear, "2024/25")
	eq(t, "corr", a.Correspondent, "HMRC")
	eq(t, "ni", hasSens(a, "National Insurance number"), true)
	pcs, _ := a.Meta["postcodes"].([]string)
	eq(t, "postcode", len(pcs) == 1 && pcs[0] == "LS1 4AB", true)
}

func TestCouncilTax(t *testing.T) {
	a := analyse(samples["council"], "x.pdf", today)
	eq(t, "type", a.DocType, "Council tax bill")
	eq(t, "corr", a.Correspondent, "Leeds City Council")
	eq(t, "date", a.DocDate, "2025-03-14")
	eq(t, "due", a.DueDate, "2025-04-01")
	eq(t, "amount", *a.Amount, 1987.32)
}

func TestGasBill(t *testing.T) {
	a := analyse(samples["gas"], "x.pdf", today)
	eq(t, "type", a.DocType, "Utility bill")
	eq(t, "corr", a.Correspondent, "British Gas")
	eq(t, "date", a.DocDate, "2026-03-03")
	eq(t, "due", a.DueDate, "2026-03-24")
	eq(t, "amount", *a.Amount, 142.17)
	eq(t, "ref", a.Reference, "12345678")
	eq(t, "vat", a.Meta["vat_number"], "GB232877033")
	eq(t, "co", a.Meta["company_number"], "03078711")
}

func TestMOTWillBank(t *testing.T) {
	m := analyse(samples["mot"], "x.pdf", today)
	eq(t, "mot type", m.DocType, "MOT certificate")
	eq(t, "mot due", m.DueDate, "2027-06-01")
	eq(t, "mot date", m.DocDate, "2026-06-02")
	w := analyse(samples["will"], "x.pdf", today)
	eq(t, "will type", w.DocType, "Will / Power of attorney")
	eq(t, "will keep", retentionFor(w.DocType).Original, "keep")
	b := analyse(samples["bank"], "x.pdf", today)
	eq(t, "bank type", b.DocType, "Bank statement")
	eq(t, "bank corr", b.Correspondent, "Monzo")
	eq(t, "bank sens", hasSens(b, "Bank details"), true)
}

func TestNIValidation(t *testing.T) {
	ok := func(s string) bool {
		for _, m := range niRe.FindAllStringSubmatch(s, -1) {
			if !niBadPrefix[m[1]] {
				return true
			}
		}
		return false
	}
	eq(t, "valid", ok("AB123456C"), true)
	for _, bad := range []string{"BG123456C", "QQ123456C", "DQ123456C"} {
		eq(t, bad, ok(bad), false)
	}
}

func TestBTTowerVeto(t *testing.T) {
	eq(t, "BT", detectCorrespondent("BT Group plc bill"), "BT")
	eq(t, "tower", detectCorrespondent("Visit the BT Tower today"), "")
}

func TestKeepUntil(t *testing.T) {
	eq(t, "p60", keepUntil("P60", "", "2024/25", ""), "2031-04-05")
	eq(t, "will", keepUntil("Will / Power of attorney", "2020-01-09", "", ""), "")
}

func TestFinanceAgreementIsNotABankStatement(t *testing.T) {
	txt := "Hire Purchase Agreement regulated by the Consumer Credit Act 1974\nCash price £18,500.00  Deposit £2,000.00\nAmount of credit £16,500.00\nRepresentative APR 7.9%\nTotal amount payable £22,190.00\n48 monthly payments of £312.40\nDirect Debit mandate: Sort code 20-00-00 Account number 12345678\nVehicle registration AB12 CDE"
	if a := analyse(txt, "agreement.pdf", time.Now()); a.DocType != "Loan / finance agreement" {
		t.Fatalf("got %q", a.DocType)
	}
	// a real bank statement must stay a bank statement
	if a := analyse(samples["bank"], "s.pdf", time.Now()); a.DocType != "Bank statement" {
		t.Fatalf("bank statement became %q", a.DocType)
	}
}

func TestIDDocuments(t *testing.T) {
	today := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	has := func(a Analysis, s string) bool {
		l, _ := a.Meta["sensitive"].([]string)
		for _, x := range l {
			if x == s {
				return true
			}
		}
		return false
	}
	a := analyse("PASSPORT\nPassport No 123456789\nDate of expiry/Date d'expiration\n12 JUN / JUIN 31\nP<GBRSMITH<<JOHN", "p.jpg", today)
	if a.DocType != "Passport" || a.DueDate != "2031-06-12" || !has(a, "Passport number") || !has(a, "Identity document") {
		t.Fatalf("passport: %+v", a)
	}
	a = analyse("DRIVING LICENCE\n4a. 03.04.2021 4b. 02.04.2031\n5. SMITH851025JA9AB", "d.jpg", today)
	if a.DocType != "Driving licence" || a.DueDate != "2031-04-02" || !has(a, "Driving licence number") {
		t.Fatalf("licence: %+v", a)
	}
	a = analyse("Biometric Residence Permit\nValid until 30/09/2028\nBRP number: ZU1234567", "b.jpg", today)
	if !strings.HasPrefix(a.DocType, "Residence permit") || a.DueDate != "2028-09-30" || !has(a, "Residence permit number") {
		t.Fatalf("brp: %+v", a)
	}
	if analyse("DVLA\nVehicle tax reminder\nyour driving licence", "x", today).DocType != "DVLA letter" {
		t.Fatal("dvla letter misfiled")
	}
}
