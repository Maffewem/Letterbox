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

func TestAmountPicking(t *testing.T) {
	today := time.Now()
	water := "Northumbria Living Water\nYour water bill\nAccount number 40190569\n26 October 2026\nFixed charge 182 days at £61.16 per year = £30.50\nUsage 54.00m3 at £1.6169 per m3 = £87.31\nFixed charge (foul only) 182 days at £45.05 per year = £22.46\nUsage 54.00m3 at £1.6121 per m3 = £87.05\nNew charges this bill £227.32\nYou don't pay VAT on your water charges.\nIf we miss a guaranteed standard we pay compensation of up to £30,000 under the scheme."
	a := analyse(water, "bill.pdf", today)
	if a.Amount == nil || *a.Amount != 227.32 {
		t.Fatalf("water bill: %v", a.Amount)
	}
	if lbl, _ := a.Meta["amount_label"].(string); !strings.Contains(strings.ToLower(lbl), "new charges") {
		t.Fatalf("label %q", lbl)
	}
	// finance agreement: the monthly payment is the amount; the total and the rest stay available
	fin := "Hire Purchase Agreement regulated by the Consumer Credit Act 1974\nCash price £18,500.00  Deposit £2,000.00\nAmount of credit £16,500.00\nRepresentative APR 7.9%\nTotal amount payable £22,190.00\n48 monthly payments of £312.40"
	a = analyse(fin, "a.pdf", today)
	if a.Amount == nil || *a.Amount != 312.40 {
		t.Fatalf("finance: %v", a.Amount)
	}
	if l, _ := a.Meta["amounts"].([]map[string]any); len(l) < 3 {
		t.Fatalf("other figures should be offered: %v", a.Meta["amounts"])
	}
	// payslip: net, not gross
	pay := "Payslip\nGross pay £3,200.00\nTax £540.00\nNational Insurance £210.00\nNet pay £2,450.00\nTax code 1257L"
	if a = analyse(pay, "p.pdf", today); a.Amount == nil || *a.Amount != 2450 {
		t.Fatalf("payslip: %v", a.Amount)
	}
	// bank statement: closing balance, not the overdraft limit
	bank := "Bank statement\nSort code 20-00-00 Account number 12345678\nOverdraft limit £1,500.00\nOpening balance £420.10\nPaid in £2,000.00 Paid out £1,100.00\nClosing balance £1,320.10"
	if a = analyse(bank, "b.pdf", today); a.Amount == nil || *a.Amount != 1320.10 {
		t.Fatalf("bank: %v", a.Amount)
	}
	// nothing marks any figure as the amount: leave it empty and offer the choices
	vague := "A letter about your account\nWe have noted £120.00 and also £45.00 and £9,000.00 for your information."
	a = analyse(vague, "v.pdf", today)
	if a.Amount != nil || a.Meta["amount_unsure"] != true {
		t.Fatalf("unsure: %v %v", a.Amount, a.Meta["amount_unsure"])
	}
	// a figure under its heading takes the heading as its label
	if a = analyse("Invoice\nAmount due\n£86.40\nVAT £14.40", "i.pdf", today); a.Amount == nil || *a.Amount != 86.40 {
		t.Fatalf("heading above: %v", a.Amount)
	}
}

func TestDealerCommissionPageIsFinanceNotMedical(t *testing.T) {
	txt := "Payment of Commission\nWe want to be sure you fully understand our relationship with your Dealer/Broker and the commission we pay them.\nWe'll pay CATHERINE MAGENNIS a commission.\nYour Dealer/Broker is a credit broker and not a lender. We'll lend you the money you need, and you'll enter into a legal agreement with us.\nThe patient and the impatient hospitality of our dealers.\nYour statement of understanding & permission to pay commission\nI agree to Northridge Finance paying commission of £0.00.\nNorthridge Finance is a trading name of Northridge Finance Limited. Northridge Finance, PO Box 1, Leeds LS1 1AA"
	a := analyse(txt, "agreement.pdf", time.Now())
	if a.DocType != "Loan / finance agreement" {
		t.Fatalf("type %q", a.DocType)
	}
	if a.Correspondent != "Northridge Finance" && a.Correspondent != "Northridge Finance Limited" {
		t.Fatalf("sender %q", a.Correspondent)
	}
	// a real NHS letter is still medical
	if a := analyse("NHS appointment letter\nLeeds Teaching Hospitals NHS Trust\nYour appointment is on 3 June 2026\nPatient name", "n.pdf", time.Now()); a.DocType != "Medical / NHS" {
		t.Fatalf("NHS letter became %q", a.DocType)
	}
	// six-figure figures in a car agreement do not become the amount
	if a := analyse("Hire Purchase Agreement\nCash price £18,500.00\nTotal amount payable £22,190.00\nReference ref 567,528.00 £567,528.00", "a.pdf", time.Now()); a.Amount == nil || *a.Amount != 22190 {
		t.Fatalf("amount %v", a.Amount)
	}
}

func TestPreContractCreditInformation(t *testing.T) {
	txt := "PRE-CONTRACT CREDIT INFORMATION 000501022197\n1. Contact details\nCreditor. NIIB Group Limited trading as Northridge Finance\n1 Donegall Square South Belfast BT1 5LR\nTelephone 0800 9170923 www.northridgefinance.com\nCredit intermediary. Not Applicable\n2. Key features of the credit product\nTotal amount payable £22,021.60\nRepresentative APR 8.9%"
	a := analyse(txt, "pcci.pdf", time.Now())
	if a.DocType != "Loan / finance agreement" || a.Correspondent != "Northridge Finance" {
		t.Fatalf("%q from %q", a.DocType, a.Correspondent)
	}
	if a.Amount == nil || *a.Amount != 22021.60 {
		t.Fatalf("amount %v", a.Amount)
	}
}

func TestSenderWithoutKeywordWords(t *testing.T) {
	now := time.Now()
	// no "Bank"/"Ltd" anywhere: the letterhead and the website say who it is
	a := analyse("Brightwell Heating\n12 High Street, Leeds LS1 4AB\nwww.brightwellheating.co.uk\nInvoice for boiler service\nAmount due £120.00", "i.pdf", now)
	if a.Correspondent != "Brightwell Heating" {
		t.Fatalf("letterhead: %q", a.Correspondent)
	}
	// a labelled line
	a = analyse("Tenancy agreement\nLandlord: Harcourt & Pyle Lettings\nTenant: A Smith\nassured shorthold tenancy", "t.pdf", now)
	if a.Correspondent != "Harcourt & Pyle Lettings" {
		t.Fatalf("labelled: %q", a.Correspondent)
	}
	// generic headings are not companies
	if a := analyse("Contact Details\nImportant Information\nPage 1 of 2\nplease keep this safe", "x.pdf", now); a.Correspondent != "" {
		t.Fatalf("junk sender %q", a.Correspondent)
	}
}

func TestSavedSendersAreRecognised(t *testing.T) {
	h := setup(t)
	first := upload(h, "a.txt", "Welcome pack\nYour Zebra Lending loan\nsome text about borrowing")
	id := itoa(int(first["id"].(float64)))
	call(h, "PATCH", "/api/documents/"+id, map[string]any{"correspondent": "Zebra Lending"})
	second := upload(h, "b.txt", "Annual summary\nZebra Lending wrote to you about your repayments of £90.00 a month")
	_, d := call(h, "GET", "/api/documents/"+itoa(int(second["id"].(float64))), nil)
	if d["correspondent"] != "Zebra Lending" {
		t.Fatalf("a sender you saved once should be recognised next time: %v", d["correspondent"])
	}
}
