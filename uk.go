package main

// UK-specific document intelligence: dd/mm/yyyy dates, £ amounts, the 6 April–5 April tax year,
// UK identifiers, well-known UK correspondents, document types and retention guidance.
// Retention guidance is a conservative rule of thumb, not legal advice.
//
// Go's regexp (RE2) has no lookahead, so the few patterns that used it are expressed as
// "match, then check" (National Insurance prefixes, "BT" not followed by "Tower").

import (
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var months = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}

const monRe = `(jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|june?|july?|aug(?:ust)?|sep(?:t(?:ember)?)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)`

var (
	dateText = regexp.MustCompile(`(?i)\b(\d{1,2})(?:st|nd|rd|th)?\s+(?:of\s+)?` + monRe + `\.?,?\s+(\d{4})\b`)
	dateNum  = regexp.MustCompile(`\b(\d{1,2})[/.\-](\d{1,2})[/.\-](\d{4})\b|\b(\d{1,2})/(\d{1,2})/(\d{2})\b`)
	dateISO  = regexp.MustCompile(`\b(\d{4})-(\d{2})-(\d{2})\b`)
)

type datePos struct {
	d time.Time
	p int
}

func mkDate(y, m, d int) (time.Time, bool) {
	if y < 1990 || y > 2100 || m < 1 || m > 12 || d < 1 {
		return time.Time{}, false
	}
	t := time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
	if t.Day() != d { // 31 Feb etc.
		return time.Time{}, false
	}
	return t, true
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// findDates returns every plausible date with its byte position. Numeric dates are day-first (UK).
func findDates(text string) []datePos {
	var out []datePos
	for _, m := range dateText.FindAllStringSubmatchIndex(text, -1) {
		g := func(i int) string { return text[m[2*i]:m[2*i+1]] }
		if d, ok := mkDate(atoi(g(3)), months[strings.ToLower(g(2))[:3]], atoi(g(1))); ok {
			out = append(out, datePos{d, m[0]})
		}
	}
	for _, m := range dateNum.FindAllStringSubmatchIndex(text, -1) {
		g := func(i int) string {
			if m[2*i] < 0 {
				return ""
			}
			return text[m[2*i]:m[2*i+1]]
		}
		var d time.Time
		var ok bool
		if g(1) != "" {
			d, ok = mkDate(atoi(g(3)), atoi(g(2)), atoi(g(1)))
		} else {
			d, ok = mkDate(2000+atoi(g(6)), atoi(g(5)), atoi(g(4)))
		}
		if ok {
			out = append(out, datePos{d, m[0]})
		}
	}
	for _, m := range dateISO.FindAllStringSubmatchIndex(text, -1) {
		if d, ok := mkDate(atoi(text[m[2]:m[3]]), atoi(text[m[4]:m[5]]), atoi(text[m[6]:m[7]])); ok {
			out = append(out, datePos{d, m[0]})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].p < out[j].p })
	return out
}

var (
	docKW  = regexp.MustCompile(`(?i)(date of issue|issue date|date issued|statement date|invoice date|date of invoice|tax point|issued|dated|date)\W{0,4}$`)
	notDoc = regexp.MustCompile(`(?i)(due|expir\w*|valid|renew\w*|birth|dob|until|ends?|start\w*|from|to)\W{0,4}$`)
	dueKW  = regexp.MustCompile(`(?i)(expir\w*(?: date)?|valid (?:until|to|till|through)|renewal(?: date)?|renews?(?: on)?|due(?: date| by| on)?|pay(?:ment)? (?:due|by)|end date|cover ends?|ends? on)\W{0,12}$`)
)

func before(text string, p, n int) string {
	lo := p - n
	if lo < 0 {
		lo = 0
	}
	return text[lo:p]
}

func dateOnly(t time.Time) string { return t.Format("2006-01-02") }

func pickDocDate(text string, today time.Time) (time.Time, bool) {
	limit := today.AddDate(0, 0, 7)
	var plausible []datePos
	for _, d := range findDates(text) {
		if !d.d.After(limit) {
			plausible = append(plausible, d)
		}
	}
	for _, d := range plausible {
		w := before(text, d.p, 35)
		if docKW.MatchString(w) && !notDoc.MatchString(w) {
			return d.d, true
		}
	}
	for _, d := range plausible {
		if !notDoc.MatchString(before(text, d.p, 35)) {
			return d.d, true
		}
	}
	if len(plausible) > 0 {
		return plausible[0].d, true
	}
	return time.Time{}, false
}

func pickDueDate(text string) (time.Time, bool) {
	for _, d := range findDates(text) {
		if dueKW.MatchString(before(text, d.p, 40)) {
			return d.d, true
		}
	}
	return time.Time{}, false
}

// taxYearFor: the UK personal tax year runs 6 April – 5 April ("2024/25").
func taxYearFor(d time.Time) string {
	y := d.Year()
	if d.Month() < 4 || (d.Month() == 4 && d.Day() < 6) {
		y--
	}
	return fmt.Sprintf("%d/%02d", y, (y+1)%100)
}

var taxYearRe = regexp.MustCompile(`^(\d{4})/(\d{2})$`)

func taxYearEnd(label string) (time.Time, bool) {
	m := taxYearRe.FindStringSubmatch(label)
	if m == nil {
		return time.Time{}, false
	}
	return time.Date(atoi(m[1])+1, 4, 5, 0, 0, 0, 0, time.UTC), true
}

var explicitTY = regexp.MustCompile(`\b(20\d{2})\s*(?:/|-|–|to)\s*(?:20)?(\d{2})\b`)

func explicitTaxYear(text string) string {
	for _, m := range explicitTY.FindAllStringSubmatch(text, -1) {
		a, b := atoi(m[1]), atoi(m[2])
		if b == (a+1)%100 {
			return fmt.Sprintf("%d/%s", a, m[2])
		}
	}
	return ""
}

func fmtDate(d time.Time) string { return fmt.Sprintf("%d %s", d.Day(), d.Format("Jan 2006")) }

// ---------------------------------------------------------------- identifiers
var (
	postcodeRe  = regexp.MustCompile(`\b([A-Z]{1,2}\d[A-Z\d]?)\s?(\d[A-Z]{2})\b`)
	vatRe       = regexp.MustCompile(`\bGB\s?(\d{3}\s?\d{4}\s?\d{2}(?:\s?\d{3})?)\b`)
	companyRe   = regexp.MustCompile(`(?i)company\s+(?:registration\s+)?(?:no\.?|number|reg\.?)\s*[:#]?\s*((?:SC|NI|OC|SO|R)?\d{6,8})`)
	niRe        = regexp.MustCompile(`\b([A-CEGHJ-PR-TW-Z][A-CEGHJ-NPR-TW-Z])\s?\d{2}\s?\d{2}\s?\d{2}\s?[A-D]\b`)
	niBadPrefix = map[string]bool{"BG": true, "GB": true, "NK": true, "KN": true, "TN": true, "NT": true, "ZZ": true}
	utrRe       = regexp.MustCompile(`(?i)(?:UTR|unique taxpayer reference)[^\d]{0,25}(\d{5}\s?\d{5})`)
	sortCodeRe  = regexp.MustCompile(`(?i)sort\s*code\W{0,5}\d{2}[- ]?\d{2}[- ]?\d{2}`)
	ibanRe      = regexp.MustCompile(`\bGB\d{2}\s?[A-Z]{4}(?:\s?\d{4}){3}\s?\d{2}\b`)
	refRe       = regexp.MustCompile(`(?i)(?:reference|ref\.?|policy (?:no\.?|number)|account (?:no\.?|number)|customer (?:no\.?|number)|invoice (?:no\.?|number)|claim (?:no\.?|number))\s*[:#.]?\s*([A-Za-z0-9][A-Za-z0-9/\-]{3,19})`)
	wsRe        = regexp.MustCompile(`\s`)
)

// Meta holds extracted identifiers (serialised to uk_meta JSON).
type Meta map[string]any

var (
	passportNoRe = regexp.MustCompile(`(?i)passport\s*(?:no\.?|number)\W{0,10}\d{9}\b|\bP<GBR`)
	drivingNoRe  = regexp.MustCompile(`\b[A-Z9]{5}\d[0156]\d[0-3]\d\d[A-Z9]{2}\d[A-Z]{2}\b`)
	brpNoRe      = regexp.MustCompile(`(?i)(?:BRP|permit|card)\s*(?:no\.?|number)\W{0,10}[A-Z]{2}\d{7}\b|share code\W{0,10}[A-Z0-9]{3}\s?[A-Z0-9]{3}\s?[A-Z0-9]{3}\b`)
	expKW        = regexp.MustCompile(`(?i)(?:expir\w*|valid (?:until|to|till|through)|\b4b\.?)[^\d]{0,45}$`)
	passportDate = regexp.MustCompile(`(\d{1,2})\s*([A-Za-z]{3})[A-Za-z]*\s*/\s*[A-Za-z]{3,5}\s*(\d{2})\b`)
)

// pickExpiry: expiry of an ID document ("Date of expiry", "Valid until", licence field 4b, passport "12 JUN / JUIN 31").
func pickExpiry(text string) (time.Time, bool) {
	for _, d := range findDates(text) {
		if expKW.MatchString(before(text, d.p, 60)) {
			return d.d, true
		}
	}
	for _, m := range passportDate.FindAllStringSubmatchIndex(text, -1) {
		mon, ok := months[strings.ToLower(text[m[4]:m[5]])]
		if !ok || !expKW.MatchString(before(text, m[0], 80)) {
			continue
		}
		y, _ := strconv.Atoi(text[m[6]:m[7]])
		dd, _ := strconv.Atoi(text[m[2]:m[3]])
		if t, ok := mkDate(2000+y, mon, dd); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

func metaFor(text, docType string) Meta {
	meta := findIdentifiers(text)
	if isIdentityType(docType) {
		sens, _ := meta["sensitive"].([]string)
		sens = append(sens, "Identity document")
		meta["sensitive"] = sens
	}
	if idTypes[docType] {
		meta["expires"] = true
	}
	return meta
}

func findIdentifiers(text string) Meta {
	meta := Meta{}
	var pcs []string
	seen := map[string]bool{}
	for _, m := range postcodeRe.FindAllStringSubmatch(text, -1) {
		pc := m[1] + " " + m[2]
		if !seen[pc] {
			seen[pc] = true
			pcs = append(pcs, pc)
		}
	}
	if len(pcs) > 0 {
		if len(pcs) > 3 {
			pcs = pcs[:3]
		}
		meta["postcodes"] = pcs
	}
	if m := vatRe.FindStringSubmatch(text); m != nil {
		meta["vat_number"] = "GB" + wsRe.ReplaceAllString(m[1], "")
	}
	if m := companyRe.FindStringSubmatch(text); m != nil {
		meta["company_number"] = m[1]
	}
	var sens []string
	for _, m := range niRe.FindAllStringSubmatch(text, -1) {
		if !niBadPrefix[m[1]] {
			sens = append(sens, "National Insurance number")
			break
		}
	}
	if utrRe.MatchString(text) {
		sens = append(sens, "UTR")
	}
	if sortCodeRe.MatchString(text) || ibanRe.MatchString(text) {
		sens = append(sens, "Bank details")
	}
	if passportNoRe.MatchString(text) {
		sens = append(sens, "Passport number")
	}
	if drivingNoRe.MatchString(text) {
		sens = append(sens, "Driving licence number")
	}
	if brpNoRe.MatchString(text) {
		sens = append(sens, "Residence permit number")
	}
	if len(sens) > 0 {
		meta["sensitive"] = sens
	}
	return meta
}

func findReference(text string) string {
	for _, m := range refRe.FindAllStringSubmatch(text, -1) {
		if strings.ContainsAny(m[1], "0123456789") {
			return strings.ToUpper(m[1])
		}
	}
	return ""
}

// ---------------------------------------------------------------- correspondents
func cs(s string) string { return `(?-i:` + s + `)` } // case-sensitive island inside a case-insensitive pattern

type namedPat struct {
	name string
	re   *regexp.Regexp
	veto *regexp.Regexp // match is ignored when this matches immediately after it
}

var correspondents = func() []namedPat {
	type c struct{ n, p string }
	list := []c{
		{"HMRC", `hm revenue|hmrc|her majesty'?s revenue`}, {"DVLA", `\bdvla\b|driver and vehicle licensing`},
		{"DVSA", `\bdvsa\b|driver and vehicle standards`}, {"DWP", `department for work and pensions|\bdwp\b`},
		{"NHS", cs(`\bNHS\b`)}, {"Companies House", `companies house`}, {"HM Land Registry", `land registry`},
		{"TV Licensing", `tv licen[cs]ing`}, {"Student Loans Company", `student loans? company`},
		{"Barclays", `\bbarclays\b`}, {"Lloyds Bank", `\blloyds\b`}, {"HSBC", cs(`\bHSBC\b`)},
		{"NatWest", `\bnatwest\b`}, {"Santander", `\bsantander\b`}, {"Nationwide", `\bnationwide\b`},
		{"Halifax", `\bhalifax\b`}, {"Monzo", `\bmonzo\b`}, {"Starling Bank", `\bstarling\b`},
		{"TSB", cs(`\bTSB\b`)}, {"Virgin Money", `virgin money`}, {"Metro Bank", `metro bank`},
		{"Co-operative Bank", `co-?operative bank`},
		{"British Gas", `british gas`}, {"Octopus Energy", `octopus energy`}, {"EDF Energy", cs(`\bEDF\b`)},
		{"E.ON Next", `e\.?on next`}, {"OVO Energy", cs(`\bOVO\b`)}, {"Scottish Power", `scottish\s?power`},
		{"SSE", cs(`\bSSE\b`)}, {"Thames Water", `thames water`}, {"Severn Trent", `severn trent`},
		{"United Utilities", `united utilities`}, {"Anglian Water", `anglian water`},
		{"Yorkshire Water", `yorkshire water`}, {"Southern Water", `southern water`},
		{"Welsh Water", `dŵr cymru|welsh water`},
		{"BT", cs(`\bBT\b`)}, {"Virgin Media", `virgin media`}, {"Sky", cs(`\bSky\b`)},
		{"EE", cs(`\bEE\b`)}, {"Vodafone", `\bvodafone\b`}, {"O2", cs(`\bO2\b`)}, {"Plusnet", `\bplusnet\b`},
		{"TalkTalk", `\btalktalk\b`},
		{"Aviva", `\baviva\b`}, {"Direct Line", `direct line`}, {"Admiral", `\badmiral\b`},
		{"Legal & General", `legal (?:&|and) general`}, {"Churchill", cs(`\bChurchill\b`)},
		{"Hastings Direct", `hastings direct`},
		{"Standard Life", `standard life`}, {"Scottish Widows", `scottish widows`},
		{"NEST Pensions", cs(`\bNEST\b`)}, {"Aegon", `\baegon\b`},
		{"Hargreaves Lansdown", `hargreaves lansdown`}, {"Vanguard", `\bvanguard\b`},
		{"Royal Mail", `royal mail`}, {"Post Office", cs(`\bPost Office\b`)},
		{"Amazon", cs(`\bAmazon\b`)}, {"John Lewis", `john lewis`}, {"Tesco", `\btesco\b`},
	}
	out := make([]namedPat, len(list))
	for i, e := range list {
		out[i] = namedPat{name: e.n, re: regexp.MustCompile(`(?i)` + e.p)}
	}
	for i := range out {
		if out[i].name == "BT" {
			out[i].veto = regexp.MustCompile(`^ Tower`)
		}
	}
	return out
}()

var councilRe = regexp.MustCompile(`\b([A-Z][a-z]+(?:[- ][A-Z][a-z]+){0,3} Council)\b`)

func detectCorrespondent(text string) string {
	head := text
	if len(head) > 3000 {
		head = head[:3000]
	}
	bestPos, best := -1, ""
	for _, c := range correspondents {
		for _, m := range c.re.FindAllStringIndex(head, -1) {
			if c.veto != nil && c.veto.MatchString(head[m[1]:]) {
				continue
			}
			if bestPos < 0 || m[0] < bestPos {
				bestPos, best = m[0], c.name
			}
			break
		}
	}
	if best != "" {
		return best
	}
	if m := councilRe.FindStringSubmatch(head); m != nil {
		return m[1]
	}
	return orgName(text)
}

// orgRe finds company names written the usual way: capitalised words ending in Finance, Bank, Energy, Ltd...
var orgRe = regexp.MustCompile(`\b((?:[A-Z][A-Za-z&'’\-]+ ){1,3}(?:Finance|Bank|Building Society|Insurance|Assurance|Energy|Water|Gas|Power|Telecom|Mobile|Broadband|Housing|Homes|Estates|Motors|Leasing|Credit Union|Healthcare|Solicitors|Limited|Ltd|LLP|PLC|plc))\b`)

// tradingAsRe: the name a lender or shop actually goes by.
var tradingAsRe = regexp.MustCompile(`(?i:trading as|t/a)\s+([A-Z][A-Za-z&'’\-]+(?: [A-Z][A-Za-z&'’\-]+){0,3})`)

var orgStop = map[string]bool{"The": true, "Your": true, "Our": true, "This": true, "That": true, "Any": true, "Each": true, "Dear": true,
	"Consumer": true, "Financial": true, "Citizens": true, "Trading": true, "Standards": true, "Credit": true, "With": true, "From": true, "And": true}

// orgName is the fallback sender: the company name the document mentions most (first one wins a tie).
func orgName(text string) string {
	if len(text) > 30000 {
		text = text[:30000]
	}
	if m := tradingAsRe.FindStringSubmatch(text); m != nil { // "NIIB Group Limited trading as Northridge Finance"
		return strings.TrimSpace(m[1])
	}
	count, first := map[string]int{}, map[string]int{}
	for _, m := range orgRe.FindAllStringSubmatchIndex(text, -1) {
		words := strings.Fields(text[m[2]:m[3]])
		for len(words) > 1 && orgStop[words[0]] {
			words = words[1:]
		}
		if len(words) < 2 || orgStop[words[0]] {
			continue
		}
		n := strings.Join(words, " ")
		count[n]++
		if _, ok := first[n]; !ok {
			first[n] = m[0]
		}
	}
	best := ""
	for n, c := range count {
		if best == "" || c > count[best] || c == count[best] && first[n] < first[best] {
			best = n
		}
	}
	return best
}

// ---------------------------------------------------------------- document types
type docType struct {
	name         string
	strong, weak []*regexp.Regexp
}

func dt(name string, strong, weak []string) docType {
	c := func(ps []string) []*regexp.Regexp {
		out := make([]*regexp.Regexp, len(ps))
		for i, p := range ps {
			out[i] = regexp.MustCompile(`(?is)` + p)
		}
		return out
	}
	return docType{name, c(strong), c(weak)}
}

var docTypes = []docType{
	dt("P60", []string{`\bP60\b`, `end of year certificate`}, []string{`tax year`, `pay and income tax`}),
	dt("P45", []string{`\bP45\b`, `details of employee leaving work`}, []string{`leaving date|date of leaving`}),
	dt("P11D", []string{`\bP11D\b`}, []string{`benefits in kind|expenses payments`}),
	dt("Payslip", []string{`payslip|pay slip|payment advice`}, []string{`gross pay`, `net pay`, `tax code`, `national insurance|\bNI\b`}),
	dt("Self Assessment", []string{`\bSA302\b`, `self assessment`, `tax calculation`}, []string{`tax return`, `unique taxpayer`}),
	dt("Tax code notice", []string{`notice of coding|your tax code`, `\bP2\d{0,2}\b.{0,200}coding`}, []string{`tax code`}),
	dt("Council tax bill", []string{`council tax`}, []string{`band [A-H]\b`, `instalments?`, `charge period`}),
	dt("Utility bill", []string{`\bkwh\b|standing charge|meter reading|your energy`}, []string{`electricity|gas supply|water supply|sewerage`, `\bunits? used`}),
	dt("Loan / finance agreement", []string{`credit agreement|hire purchase|conditional sale|personal contract purchase|\bPCP\b|loan agreement|finance agreement|consumer credit act|pre-contract credit|total amount payable|representative apr`,
		`credit broker|dealer\s*/\s*broker|motor finance|vehicle finance|commission (?:we|will be|to be) pa`},
		[]string{`\bcommission\b`, `\bdealer\b|\bbroker\b`, `\bfinance\b`, `interest rate|rate of interest`, `agree to pay`, `\bAPR\b`, `amount of credit|cash price`, `optional final payment|guaranteed minimum future value`, `settlement figure|early settlement`, `\blender\b|\bborrower\b`, `monthly payments?`}),
	dt("Bank statement", []string{`bank statement|statement of account|account statement`},
		[]string{`sort code`, `account (?:number|no)`, `opening balance|closing balance|balance (?:brought|carried) forward`, `paid (?:in|out)`}),
	dt("Mortgage", []string{`mortgage`}, []string{`redemption|outstanding balance`, `annual statement`, `monthly payment|interest rate`}),
	dt("Insurance", []string{`policy (?:number|no)|period of insurance|policy schedule|certificate of insurance`}, []string{`insurance|insurer`, `\bexcess\b`, `renewal|cover (?:starts|ends)`}),
	dt("MOT certificate", []string{`\bMOT\b (?:test|certificate|expiry)|vehicle testing station|mot test certificate`}, []string{`odometer|mileage`, `registration`}),
	dt("Vehicle V5C", []string{`\bV5C\b`, `registration certificate`, `registered keeper`}, nil),
	dt("Driving licence", []string{`driving licen[cs]e (?:number|no)`, `photocard`, `\b4b\.?\s*\d`}, []string{`driving licen[cs]e`, `categor(?:y|ies)`, `\b9\.\s*[ABCDE]`}),
	dt("DVLA letter", []string{`vehicle tax`, `\bdvla\b`}, []string{`driving licen[cs]e`}),
	dt("TV Licence", []string{`tv licen[cs]e`}, nil),
	dt("Passport", []string{`\bpassport\b`}, []string{`p<gbr`, `date of expiry`, `nationality`, `british citizen`, `authority`}),
	dt("Residence permit (BRP / eVisa)", []string{`biometric residence`, `\bBRP\b`, `residence permit`, `\be-?visa\b`}, []string{`share code`, `leave to remain|right to work`}),
	dt("ID / proof-of-age card", []string{`identity card|national identity|proof of age|\bpass card\b|citizencard`}, nil),
	dt("Birth / marriage / death certificate", []string{`certified copy of an entry`, `certificate of (?:birth|marriage|civil partnership|death)`, `birth certificate|marriage certificate`}, nil),
	dt("Will / Power of attorney", []string{`last will and testament|\bthis is the will\b`, `lasting power of attorney`}, nil),
	dt("Title deeds", []string{`title (?:number|deed)|conveyance|transfer deed|official copy of register`}, []string{`land registry`, `freehold|leasehold`}),
	dt("Tenancy agreement", []string{`tenancy agreement|assured shorthold`}, []string{`landlord`, `tenant`, `deposit protection`}),
	dt("EPC", []string{`energy performance certificate`}, []string{`\bEPC\b`}),
	dt("Education certificate", []string{`certificate of (?:achievement|qualification)|degree certificate|awarded the degree`}, []string{`university`}),
	dt("Medical / NHS", []string{`\bNHS\b`}, []string{`\b(?:prescription|patient|clinic|hospital|gp surgery|consultant|referral)\b`, `appointment`}),
	dt("Pension statement", []string{`pension (?:statement|scheme|plan)|retirement (?:fund|statement)`}, []string{`fund value|annual statement`}),
	dt("Warranty / Guarantee", []string{`warranty|guarantee`}, []string{`proof of purchase`}),
	dt("Invoice / Receipt", []string{`\binvoice\b|\breceipt\b`}, []string{`\bvat\b`, `\btotal\b`, `tax point`}),
}

var idTypes = map[string]bool{"Passport": true, "Driving licence": true, "Residence permit (BRP / eVisa)": true, "ID / proof-of-age card": true, "Passport / ID": true}

func isIdentityType(t string) bool { return idTypes[t] || t == "Birth / marriage / death certificate" }

var taxyTypes = map[string]bool{"P60": true, "P45": true, "P11D": true, "Payslip": true, "Self Assessment": true, "Tax code notice": true}

var allTypes = func() []string {
	out := make([]string, 0, len(docTypes)+1)
	for _, t := range docTypes {
		out = append(out, t.name)
	}
	return append(out, "Other")
}()

func detectDocType(text string) string {
	best, bestScore := "Other", 0
	for _, t := range docTypes {
		score := 0
		for _, p := range t.strong {
			if p.MatchString(text) {
				score += 3
			}
		}
		for _, p := range t.weak {
			if p.MatchString(text) {
				score++
			}
		}
		if score > bestScore {
			best, bestScore = t.name, score
		}
	}
	if bestScore >= 3 {
		return best
	}
	return "Other"
}

// ---------------------------------------------------------------- retention
type Retention struct {
	Years    *int   `json:"years"`
	Original string `json:"original"` // ok | keep | check
	Basis    string `json:"basis"`
}

func ret(years int, original, basis string) Retention {
	r := Retention{Original: original, Basis: basis}
	if years > 0 {
		r.Years = &years
	}
	return r
}

var retention = map[string]Retention{
	"P60":                                  ret(6, "ok", "Evidence of pay and tax; lenders and HMRC checks. Keep 6 years to be safe."),
	"P45":                                  ret(6, "ok", "Evidence of pay to date for that job. Keep 6 years."),
	"P11D":                                 ret(6, "ok", "Benefits-in-kind record. Keep 6 years."),
	"Payslip":                              ret(3, "ok", "Keep at least until your P60 arrives; 3 years is a sensible minimum."),
	"Self Assessment":                      ret(6, "ok", "Individuals: 22 months after the tax year; self-employed/landlords: 5 years after the 31 Jan deadline. 6 years covers both."),
	"Tax code notice":                      ret(3, "ok", "Useful if you later query tax paid. Keep 3 years."),
	"Council tax bill":                     ret(2, "ok", "Keep for 2 years (proof of address, disputes)."),
	"Utility bill":                         ret(2, "ok", "Proof of address / disputes. 6 years if it relates to a business or let property."),
	"Bank statement":                       ret(6, "ok", "6 years if needed to support tax records, otherwise at least 1–2 years."),
	"Loan / finance agreement":             ret(6, "keep", "Keep the signed agreement while you are paying it off and for 6 years after it is settled (Limitation Act). Keep the settlement letter."),
	"Mortgage":                             ret(0, "ok", "Keep for the life of the mortgage and about 12 years after it is redeemed."),
	"Insurance":                            ret(3, "ok", "Keep the policy schedule until it expires, then ~3 years for any claims."),
	"MOT certificate":                      ret(1, "ok", "Keep until the next MOT; the MOT history is also online at GOV.UK."),
	"Vehicle V5C":                          ret(0, "keep", "The V5C logbook is the keeper's document and is needed when selling. Keep the paper."),
	"DVLA letter":                          ret(2, "ok", "Keep 2 years."),
	"TV Licence":                           ret(2, "ok", "Keep 2 years."),
	"Passport / ID":                        ret(0, "keep", "Original identity documents must be kept; a scan is a backup only."),
	"Passport":                             ret(0, "keep", "Keep the original. A scan is a backup only. Renew before it expires; many countries need 6 months left."),
	"Driving licence":                      ret(0, "keep", "Keep the photocard. A scan is a backup only. Photocards are valid for 10 years."),
	"Residence permit (BRP / eVisa)":       ret(0, "keep", "Keep the original and note the expiry. Check your status on GOV.UK if you hold an eVisa."),
	"ID / proof-of-age card":               ret(0, "keep", "Keep the original card. A scan is a backup only."),
	"Birth / marriage / death certificate": ret(0, "keep", "Certified copies are issued by the GRO; keep the original certificate."),
	"Will / Power of attorney":             ret(0, "keep", "Probate and the OPG usually need the signed original. Never shred."),
	"Title deeds":                          ret(0, "keep", "Unregistered land: deeds are the proof of title. Registered land: check with your solicitor first."),
	"Tenancy agreement":                    ret(6, "ok", "Keep during the tenancy and 6 years after (Limitation Act)."),
	"EPC":                                  ret(10, "ok", "Valid for 10 years; also available on the national EPC register."),
	"Education certificate":                ret(0, "keep", "Replacement certificates can be slow or impossible. Keep originals."),
	"Medical / NHS":                        ret(0, "ok", "Keep digitally for your records."),
	"Pension statement":                    ret(0, "ok", "Keep indefinitely — useful for retirement planning and disputes."),
	"Warranty / Guarantee":                 ret(3, "ok", "Keep until the warranty ends, plus a year. Some retailers want the original receipt."),
	"Invoice / Receipt":                    ret(6, "ok", "HMRC: 6 years for business and tax-relevant records."),
	"Other":                                ret(0, "check", "Unrecognised document type — check whether the original has any legal value."),
}

func retentionFor(docType string) Retention {
	if r, ok := retention[docType]; ok {
		return r
	}
	return retention["Other"]
}

// keepUntil: suggested minimum retention date (ISO) or "" when indefinite / unknown.
func keepUntil(docType, docDate, taxYear, added string) string {
	r := retentionFor(docType)
	if r.Years == nil {
		return ""
	}
	var base time.Time
	ok := false
	if taxyTypes[docType] && taxYear != "" {
		base, ok = taxYearEnd(taxYear)
	}
	if !ok && docDate != "" {
		base, ok = parseDay(docDate)
	}
	if !ok && len(added) >= 10 {
		base, ok = parseDay(added[:10])
	}
	if !ok {
		return ""
	}
	t := time.Date(base.Year()+*r.Years, base.Month(), base.Day(), 0, 0, 0, 0, time.UTC)
	if t.Month() != base.Month() { // 29 Feb -> 28 Feb
		t = time.Date(base.Year()+*r.Years, base.Month(), 28, 0, 0, 0, 0, time.UTC)
	}
	return dateOnly(t)
}

func parseDay(s string) (time.Time, bool) {
	t, err := time.Parse("2006-01-02", s)
	return t, err == nil
}

// ---------------------------------------------------------------- all together
var stemRe = regexp.MustCompile(`[_\-]+`)

func buildTitle(corr, docType string, docDate time.Time, hasDate bool, taxYear, filename string) string {
	stem := ""
	if filename != "" {
		f := filename
		if i := strings.LastIndex(f, "."); i >= 0 {
			f = f[:i]
		}
		stem = strings.TrimSpace(stemRe.ReplaceAllString(f, " "))
	}
	var parts []string
	if corr != "" {
		parts = append(parts, corr)
	}
	if docType != "" && docType != "Other" {
		parts = append(parts, docType)
	}
	if taxyTypes[docType] && taxYear != "" {
		parts = append(parts, taxYear)
	} else if hasDate {
		parts = append(parts, fmtDate(docDate))
	}
	if len(parts) >= 2 {
		return strings.Join(parts, " – ")
	}
	if stem != "" {
		parts = append(parts, stem)
	}
	if len(parts) > 0 {
		return strings.Join(parts, " – ")
	}
	if stem != "" {
		return stem
	}
	return "Untitled"
}

const maxAnalyseChars = 60000 // key facts are on the first pages; bounds CPU on huge scans

// Analysis is the result of analyse().
type Analysis struct {
	Title, DocType         string
	DocDate, DueDate       string // ISO or ""
	Correspondent, TaxYear string
	Amount                 *float64
	Reference              string
	Meta                   Meta
}

func analyse(text, filename string, today time.Time) Analysis {
	if len(text) > maxAnalyseChars {
		text = text[:maxAnalyseChars]
	}
	docType := detectDocType(text)
	docDate, hasDate := pickDocDate(text, today)
	taxYear := ""
	if taxyTypes[docType] {
		taxYear = explicitTaxYear(text)
	}
	if taxYear == "" && hasDate {
		taxYear = taxYearFor(docDate)
	}
	corr := detectCorrespondent(text)
	due, hasDue := pickDueDate(text)
	if idTypes[docType] {
		if e, ok := pickExpiry(text); ok {
			due, hasDue = e, true
		}
	}
	if hasDue && hasDate && due.Equal(docDate) {
		hasDue = false
	}
	a := Analysis{Title: buildTitle(corr, docType, docDate, hasDate, taxYear, filename), DocType: docType,
		Correspondent: corr, TaxYear: taxYear, Reference: findReference(text), Meta: metaFor(text, docType)}
	if hasDate {
		a.DocDate = dateOnly(docDate)
	}
	if hasDue {
		a.DueDate = dateOnly(due)
	}
	best, cands := findAmount(text, docType)
	if best != nil {
		a.Amount = &best.Value
		a.Meta["amount_label"] = best.Label
	} else if len(cands) > 0 {
		a.Meta["amount_unsure"] = true // several figures, none clearly the amount: the user picks
	}
	if len(cands) > 1 || best == nil && len(cands) > 0 { // the other figures on the page, so the right one is a click away
		list := make([]map[string]any, 0, len(cands))
		for _, c := range cands {
			list = append(list, map[string]any{"label": c.Label, "value": c.Value})
		}
		a.Meta["amounts"] = list
	}
	return a
}
