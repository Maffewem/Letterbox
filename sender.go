package main

// Finding the sender when it is not one of the well-known names in uk.go. Rather than guessing from
// words like "Bank" or "Motors", this looks at how a UK letter, bill or agreement is laid out:
//   * "NIIB Group Limited trading as Northridge Finance"  -> the trading name
//   * a labelled line: "Creditor.", "Lender:", "Landlord", "Insurer", "Payable to"
//   * a company name with a legal form (Ltd, PLC, LLP...) beside the registered-office or FCA footer
//   * a name that matches the website address (www.northridgefinance.com)
//   * a plain name line at the top of the first page (the letterhead)
//   * how often the name appears
// Senders you have already saved are matched first, so a lender you have set once is recognised after that.

import (
	"regexp"
	"strings"
)

const nameP = `[A-Z][A-Za-z0-9&'’\-]+(?:(?: &| and)? [A-Z][A-Za-z0-9&'’\-]+){0,4}`

var (
	tradingAsRe = regexp.MustCompile(`(?i:trading as|t/a)\s+(` + nameP + `)`)
	roleRe      = regexp.MustCompile(`(?m)^[ \t]*(?i:creditor|lender|landlord|insurer|issued by|supplier|employer|payable to|pay to|provider|company name|your (?:lender|insurer|supplier|provider|landlord))\b[ \t]*[:.\-–]?[ \t]*((?:(?:Mr|Mrs|Miss|Ms|Dr)\.? (?:[A-Z]\.? ){0,3})?` + nameP + `)`)
	legalRe     = regexp.MustCompile(`\b((?:[A-Z][A-Za-z0-9&'’\-]+ ){1,4}(?:Limited|Ltd|PLC|plc|LLP|LLC|CIC|Inc))\b`)
	footerRe    = regexp.MustCompile(`(?i)registered (?:in|office)|company (?:registration )?(?:no|number)|authori[sz]ed and regulated by|registered address`)
	domainRe    = regexp.MustCompile(`(?i)\b(?:www\.|@)([a-z0-9\-]{4,})\.(?:com|co\.uk|org\.uk|org|net|uk|io)\b`)
	plainLine   = regexp.MustCompile(`^(?:[A-Z][A-Za-z&'’\-]+)(?: [A-Z][A-Za-z&'’\-]+){1,3}$`)
	// words that make a first line a title ("Your Water Bill") rather than a company
	titleWords = regexp.MustCompile(`(?i)\b(?:bill|statement|invoice|letter|agreement|information|details|notice|policy|schedule|certificate|account|summary|form|receipt|contract|quotation|quote|reminder|your|our|dear|page|contact|important)\b`)
)

var orgStop = map[string]bool{"The": true, "Your": true, "Our": true, "This": true, "That": true, "Any": true, "Each": true, "Dear": true,
	"Consumer": true, "Financial": true, "Citizens": true, "Trading": true, "Standards": true, "Credit": true, "With": true, "From": true, "And": true}

func cleanOrg(s string) string {
	words := strings.Fields(s)
	for len(words) > 1 && orgStop[words[0]] {
		words = words[1:]
	}
	if len(words) == 0 || orgStop[words[0]] {
		return ""
	}
	n := strings.Join(words, " ")
	if notAName(n) {
		return ""
	}
	return n
}

// everyday are words that label a form or name a country. A "sender" made only of these is not one.
var everyday = wordSet(`address agreement amount and appointment assured authority balance bank branch britain british
	certificate citizen country customer date deposit details due employee employer end england european expiry fee first for
	given great holder identity in insurer ireland issue issuing kingdom landlord last lender licence monthly name names
	nationality no northern number of office passport patient payment pay period place policy postcode property provider
	reference registered rent scotland start sum supplier surname telephone tenancy tenant tenants term the title to total type
	uk union united wales your`)

func notAName(s string) bool {
	any := false
	for _, w := range wordTok.FindAllString(strings.ToLower(s), -1) {
		if any = true; !everyday[w] {
			return false
		}
	}
	return any
}

var britishRe = regexp.MustCompile(`(?i)\bbritish\b|united kingdom|\bGBR\b|\bUK\b|\bDVLA\b|great britain`)

// senderFor is who a document came from. Identity documents carry the holder's name and a country in
// large print, neither of which is the sender, so those go by who issues them.
func senderFor(text, docType string) string {
	switch docType {
	case "Passport", "Driving licence":
		if !britishRe.MatchString(text) {
			return ""
		}
		if docType == "Passport" {
			return "HM Passport Office"
		}
		return "DVLA"
	case "Residence permit (BRP / eVisa)":
		return "Home Office"
	}
	return detectCorrespondent(text)
}

// orgName is the fallback sender, or "" when nothing is convincing.
func orgName(text string) string {
	if len(text) > 30000 {
		text = text[:30000]
	}
	score, first := map[string]int{}, map[string]int{}
	add := func(raw string, pts, pos int) {
		n := cleanOrg(raw)
		if n == "" {
			return
		}
		score[n] += pts
		if _, ok := first[n]; !ok {
			first[n] = pos
		}
	}
	for _, m := range tradingAsRe.FindAllStringSubmatchIndex(text, -1) { // the name people know it by
		add(text[m[2]:m[3]], 130, m[0])
	}
	for _, m := range roleRe.FindAllStringSubmatchIndex(text, -1) {
		add(text[m[2]:m[3]], 80, m[0])
	}
	foot := footerRe.FindAllStringIndex(text, -1)
	for _, m := range legalRe.FindAllStringSubmatchIndex(text, -1) {
		pts := 60
		for _, f := range foot {
			if f[0] >= m[0]-300 && f[0] <= m[1]+300 {
				pts += 40
				break
			}
		}
		add(text[m[2]:m[3]], pts, m[0])
	}
	// the first plain name line near the top is usually the letterhead
	for i, line := range strings.Split(text[:minI(len(text), 600)], "\n") {
		if i > 6 {
			break
		}
		l := strings.TrimSpace(line)
		if len(l) >= 5 && len(l) <= 40 && plainLine.MatchString(l) && !titleWords.MatchString(l) {
			add(l, 45, 0)
		}
	}
	if len(score) == 0 {
		return ""
	}
	dom := map[string]bool{}
	for _, m := range domainRe.FindAllStringSubmatch(text, -1) {
		dom[strings.ToLower(m[1])] = true
	}
	best, bestScore := "", 0
	for n, sc := range score {
		flat := strings.ToLower(strings.NewReplacer(" ", "", "'", "", "’", "", "-", "", "&", "").Replace(n))
		for d := range dom { // www.northridgefinance.com backs up "Northridge Finance"
			if strings.Contains(d, flat) || len(d) >= 6 && strings.Contains(flat, strings.ReplaceAll(d, "-", "")) {
				sc += 40
				break
			}
		}
		sc += 10 * minI(strings.Count(text, n), 3) // names that keep coming up
		if sc > bestScore || sc == bestScore && first[n] < first[best] {
			best, bestScore = n, sc
		}
	}
	if bestScore < 55 {
		return ""
	}
	return best
}

// knownSender looks for a sender you have saved before in the top of the document (earliest mention wins).
func knownSender(q Q, text string) string {
	head := text
	if len(head) > 3000 {
		head = head[:3000]
	}
	best, bestPos := "", -1
	for _, r := range queryMaps(q, "select name from correspondents") {
		n := strings.TrimSpace(str(r["name"]))
		if len([]rune(n)) < 3 || notAName(n) {
			continue
		}
		if m := wordPat(n).FindStringIndex(head); m != nil && (bestPos < 0 || m[0] < bestPos || m[0] == bestPos && len(n) > len(best)) {
			best, bestPos = n, m[0]
		}
	}
	return best
}
