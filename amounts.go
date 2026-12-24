package main

// Picking "the" amount for a document. A bill or agreement shows many figures (total, VAT, deposit, limits,
// monthly payment...), so every £ figure is scored by the words next to it and by the kind of document, the
// best is used, and the others are kept so the right one is a click away in the document view.

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

type amountCand struct {
	Value float64
	Label string
	score int
	pence bool // written with pence, like a real bill figure
}

var (
	amountRe = regexp.MustCompile(`(?:£|GBP\s?)\s?(\d{1,3}(?:,\d{3})+|\d+)(?:\.(\d{2}))?`)

	// what a figure's label says about it
	amtStrong = regexp.MustCompile(`(?i)total amount (?:due|payable)|amount (?:due|payable|to pay)|balance due|total due|total to pay|please pay|pay this amount|grand total|invoice total|total \(?(?:inc|incl|including)\.? ?vat|net pay|take[- ]home|new balance|closing balance|statement balance|total premium|annual premium|new charges|charges (?:for )?this (?:bill|period)|this bill|current charges|bill total|total charges|amount for this (?:bill|period)`)
	amtWeak   = regexp.MustCompile(`(?i)total|payable|to pay|balance|premium|payment|amount`)
	amtSuffix = regexp.MustCompile(`(?i)^\s*(?:is |was )?(?:due|payable|to pay)`)
	amtBad    = regexp.MustCompile(`(?i)credit limit|overdraft|opening balance|previous balance|brought forward|paid in|paid out|money in|money out|interest|\bapr\b|\bfees?\b|deposit|saving|saved|\bwas\b|excess|sum insured|\bcover\b|\bvat\b|sub-?total|reading|cash price|amount of credit|cash ?back|minimum payment|last payment|previous payment|payment received|thank you for your payment|discount|allowance|tax[- ]free|up to|maximum|\bmax\b|compensation|worth|per claim|guarantee|standards?\b|at least|more than|\bover\b|\bfrom\b|scheme|redress|ombudsman|a year if|you could`)

	// per document type: the figure people actually mean
	amtByType = map[string]*regexp.Regexp{
		"Loan / finance agreement": regexp.MustCompile(`(?i)monthly payments?|regular payments?|monthly instalments?|monthly repayments?`),
		"Mortgage":                 regexp.MustCompile(`(?i)monthly payments?|monthly repayments?`),
		"Payslip":                  regexp.MustCompile(`(?i)net pay|take[- ]home|net payment`),
		"Bank statement":           regexp.MustCompile(`(?i)closing balance|new balance|statement balance|balance carried forward`),
		"Insurance":                regexp.MustCompile(`(?i)premium`),
		"Tenancy agreement":        regexp.MustCompile(`(?i)\brent(?:al)?\b`),
		"Utility bill":             regexp.MustCompile(`(?i)amount due|please pay`),
		"Council tax bill":         regexp.MustCompile(`(?i)total amount payable|amount payable for the year`),
	}
	amtBigOK  = map[string]bool{"Mortgage": true, "Title deeds": true, "Will / Power of attorney": true, "Pension statement": true, "Tenancy agreement": true}
	notLetter = regexp.MustCompile(`[^\p{L}]`)
	spaces    = regexp.MustCompile(`\s+`)
)

// amountLabel tidies the words in front of a figure for display.
func amountLabel(s string) string {
	s = spaces.ReplaceAllString(s, " ")
	s = strings.TrimFunc(s, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(":.-–—|*,;(", r) })
	if r := []rune(s); len(r) > 44 {
		s = string(r[len(r)-44:])
		if i := strings.Index(s, " "); i >= 0 && i < 14 {
			s = s[i+1:]
		}
	}
	if s != "" {
		s = strings.ToUpper(s[:1]) + s[1:]
	}
	return s
}

// findAmount returns the most likely amount (nil when nothing marks one figure as the amount) and every
// distinct figure found, best first.
func findAmount(text, docType string) (*amountCand, []amountCand) {
	var all []amountCand
	prevEnd, prevLineStart := -1, -1
	for _, m := range amountRe.FindAllStringSubmatchIndex(text, -1) {
		whole := strings.ReplaceAll(text[m[2]:m[3]], ",", "")
		frac := "00"
		if m[4] >= 0 {
			frac = text[m[4]:m[5]]
		}
		v, _ := strconv.ParseFloat(whole+"."+frac, 64)
		lineStart := strings.LastIndex(text[:m[0]], "\n") + 1
		from := lineStart
		if prevEnd >= 0 && prevLineStart == lineStart { // several figures on one line: each owns the words before it
			from = prevEnd
		}
		prevEnd, prevLineStart = m[1], lineStart
		label := text[from:m[0]]
		if strings.TrimSpace(notLetter.ReplaceAllString(label, "")) == "" && lineStart > 0 {
			// a figure under its heading: the label is on the line above
			prev := strings.TrimRight(text[:lineStart], "\n \t")
			if i := strings.LastIndex(prev, "\n"); i >= 0 {
				prev = prev[i+1:]
			}
			label = prev
		}
		end := m[1]
		for end < len(text) && end < m[1]+28 && text[end] != '\n' {
			end++
		}
		suffix := text[m[1]:end]

		score := 10
		strong := amtStrong.MatchString(label)
		switch {
		case strong:
			score = 100
		case amtWeak.MatchString(label):
			score = 50
		}
		if re := amtByType[docType]; re != nil && re.MatchString(label) {
			score += 60
		}
		if amtSuffix.MatchString(suffix) {
			score += 50
		}
		if !strong && amtBad.MatchString(label) {
			score -= 80
		}
		if v == 0 {
			score -= 40
		}
		if v > 250000 && !amtBigOK[docType] { // a six-figure bill is almost always a misread or small print
			score -= 60
		}
		pence := m[4] >= 0
		if pence {
			score += 5
		}
		all = append(all, amountCand{Value: v, Label: amountLabel(label), score: score, pence: pence})
	}
	if len(all) == 0 {
		return nil, nil
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].score != all[j].score {
			return all[i].score > all[j].score
		}
		return all[i].Value > all[j].Value
	})
	var out []amountCand
	seen := map[float64]bool{}
	for _, c := range all {
		if !seen[c.Value] && len(out) < 6 {
			seen[c.Value] = true
			if c.Label == "" {
				c.Label = "Figure on the page"
			}
			out = append(out, c)
		}
	}
	best := out[0]
	if best.score < 50 { // nothing says which figure is the amount: better empty than wrong
		return nil, out
	}
	return &best, out
}
