package main

// Turning what people type into a search: "when does my MOT expire", "car insurance", "AB12CDE" and
// "brittish gas" should all find the right paper.

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

var (
	wordTok  = regexp.MustCompile(`[\p{L}\p{N}_]+`)
	plateRe  = regexp.MustCompile(`(?i)^(?:[A-Z]{2}\d{2} ?[A-Z]{3}|[A-Z]\d{1,3} ?[A-Z]{3}|[A-Z]{3} ?\d{1,3}[A-Z])$`)
	fullPost = regexp.MustCompile(`(?i)^[A-Z]{1,2}\d[A-Z\d]? ?\d[A-Z]{2}$`)
)

func wordSet(s string) map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(s) {
		m[w] = true
	}
	return m
}

// fillers are the words of a question rather than of a document.
var fillers = wordSet("a an and any are at by can did do does find for from have how i in is it me my of on or our out please show the there to was we were what whats when where which who whose with")

// sameThing lists words people use for each other. Anything typed from a row also finds the rest of it.
var sameThing = func() map[string][]string {
	out := map[string][]string{}
	for _, row := range []string{
		"car,cars,vehicle,vehicles,motor",
		"expire,expires,expired,expiry,expiration,valid until,renewal",
		"insurance,insurer,insured,insure",
		"licence,license,licences,licenses",
		"wages,wage,salary,pay slip,payslip,payslips",
		"broadband,internet,wifi",
		"phone,mobile,telephone",
		"tv,television",
		"electric,electricity",
		"doctor,doctors,gp,surgery",
		"hospital,clinic",
		"dentist,dental",
		"optician,opticians,optical,eye test",
		"logbook,log book,v5c",
		"rent,tenancy",
		"loan,finance agreement,credit agreement",
		"flat,apartment",
		"holiday,travel",
		"ni,national insurance",
		"bill,bills,invoice,invoices",
		"refund,rebate",
		"warranty,guarantee",
	} {
		words := strings.Split(row, ",")
		for _, w := range words {
			out[w] = words
		}
	}
	for from, to := range map[string]string{ // one way only
		"due": "expiry,renewal,payable", "energy": "gas,electricity", "january": "jan", "february": "feb", "march": "mar",
		"april": "apr", "august": "aug", "september": "sep", "october": "oct", "november": "nov", "december": "dec",
	} {
		out[from] = append([]string{from}, strings.Split(to, ",")...)
	}
	return out
}()

// term is one thing the document must mention, in any of several forms.
type term struct {
	word   string
	forms  []string // full-text expressions
	number bool     // contains a digit: never guessed at or left out
}

func (t term) expr() string { return "(" + strings.Join(t.forms, " OR ") + ")" }

func quoted(s string) string { return `"` + s + `"*` }

func newTerm(word string) term {
	w := strings.ToLower(word)
	t := term{word: word, forms: []string{quoted(w)}, number: strings.ContainsAny(w, "0123456789")}
	for _, s := range sameThing[w] {
		if s != w {
			t.forms = append(t.forms, `"`+s+`"`)
		}
	}
	if t.number { // AB12CDE is printed AB12 CDE; 123456 may be 12-34-56
		r := []rune(w)
		if len(r) >= 5 && len(r) <= 16 {
			for i := 2; i <= len(r)-2; i++ {
				t.forms = append(t.forms, quoted(string(r[:i])+" "+string(r[i:])))
			}
			for _, n := range []int{2, 3, 4} {
				if len(r) > 2*n {
					var parts []string
					for c := range slices.Chunk(r, n) {
						parts = append(parts, string(c))
					}
					t.forms = append(t.forms, quoted(strings.Join(parts, " ")))
				}
			}
		}
	}
	return t
}

func searchTerms(q string) []term {
	toks := wordTok.FindAllString(q, -1)
	if len(toks) > 24 {
		toks = toks[:24]
	}
	var out []term
	for i := 0; i < len(toks); i++ {
		if i+1 < len(toks) { // AB12 CDE may be printed AB12CDE
			if pair := toks[i] + " " + toks[i+1]; plateRe.MatchString(pair) || fullPost.MatchString(pair) {
				out = append(out, term{word: pair, number: true, forms: []string{quoted(strings.ToLower(pair)), quoted(strings.ToLower(toks[i] + toks[i+1]))}})
				i++
				continue
			}
		}
		if !fillers[strings.ToLower(toks[i])] {
			out = append(out, newTerm(toks[i]))
		}
	}
	if len(out) == 0 { // nothing but small words: look for those
		for _, t := range toks {
			out = append(out, newTerm(t))
		}
	}
	return out
}

func allOf(ts []term) string {
	es := make([]string, len(ts))
	for i, t := range ts {
		es[i] = t.expr()
	}
	return strings.Join(es, " AND ")
}

// anyOf needs every number, and at least one of the words.
func anyOf(ts []term) string {
	var must, words []string
	for _, t := range ts {
		if t.number {
			must = append(must, t.expr())
		} else {
			words = append(words, t.expr())
		}
	}
	if len(words) > 0 {
		must = append(must, "("+strings.Join(words, " OR ")+")")
	}
	return strings.Join(must, " AND ")
}

func ftsQuery(q string) string { return allOf(searchTerms(q)) }

// attempt is a looser reading of a search, with a sentence to say so.
type attempt struct{ fts, note string }

// looser lists what to try once nothing matched exactly. Only documents this person may see are
// consulted, so a suggestion can never give away what is in somebody else's.
func looser(q Q, typed string, uid int64) []attempt {
	ts := searchTerms(typed)
	var out []attempt
	var kept []term
	var shown, dropped []string
	fixed := false
	for _, t := range ts {
		if t.number || seen(q, t.expr(), uid) {
			kept, shown = append(kept, t), append(shown, t.word)
		} else if w := respell(q, t.word, uid); w != "" {
			kept, shown, fixed = append(kept, newTerm(w)), append(shown, w), true
		} else {
			dropped = append(dropped, "“"+t.word+"”")
		}
	}
	words := 0
	for _, t := range kept {
		if !t.number {
			words++
		}
	}
	if len(kept) == 0 || len(dropped) > 0 && words == 0 {
		return nil
	}
	note := ""
	if fixed {
		note = "Showing results for “" + strings.Join(shown, " ") + "”."
	}
	if len(dropped) > 0 {
		note = strings.TrimSpace(note + " Nothing mentions " + strings.Join(dropped, " or ") + ", so that was left out.")
	}
	if fixed || len(dropped) > 0 {
		out = append(out, attempt{allOf(kept), note})
	}
	if words > 1 {
		out = append(out, attempt{anyOf(kept), strings.TrimSpace(note + " Nothing here has all of those words, so these are the closest.")})
	}
	return out
}

func seen(q Q, fts string, uid int64) bool {
	var one int
	return q.QueryRow("select 1 from docs_fts f join documents d on d.id=f.rowid where docs_fts match ? and "+visibleSQL("d", uid)+" limit 1", fts).Scan(&one) == nil
}

func allowedSlips(n int) int {
	switch {
	case n < 4:
		return 0
	case n < 8:
		return 1
	}
	return 2
}

// respell finds the word in your documents that was probably meant, or "". The index holds word stems
// ("insur"), so a likely stem is found first and then the real word is read from a document.
func respell(q Q, word string, uid int64) string {
	w := []rune(strings.ToLower(word))
	slips := allowedSlips(len(w))
	if slips == 0 {
		return ""
	}
	type cand struct {
		stem string
		d    int
	}
	var cands []cand
	first := string(w[0])
	rows, err := q.Query("select term from docs_fts_words where term>=? and term<? and length(term) between 2 and ? order by doc desc", first, first+"\U0010FFFF", len(w)+slips)
	if err != nil {
		return ""
	}
	for rows.Next() {
		var s string
		if rows.Scan(&s) != nil {
			continue
		}
		r := []rune(s)
		if n := len(r); r[n-1] == 'i' { // the index stores "energy" as "energi"
			r[n-1] = 'y'
		}
		best := editDistance(w, r)
		for n := max(1, len(r)-1); n <= min(len(w), len(r)+1); n++ { // the typed word may have an ending the stem lacks
			best = min(best, editDistance(w[:n], r))
		}
		if best <= slips {
			cands = append(cands, cand{s, best})
		}
	}
	rows.Close()
	slices.SortStableFunc(cands, func(a, b cand) int { return a.d - b.d }) // then the commonest word first
	answer, best := "", slips+1
	for _, c := range cands[:min(len(cands), 40)] {
		text := ""
		for _, m := range []string{`"` + c.stem + `"`, quoted(c.stem)} { // that very entry, or failing that anything starting with it
			if q.QueryRow("select substr(f.title||' '||f.correspondent||' '||f.content||' '||f.notes,1,200000) from docs_fts f join documents d on d.id=f.rowid where docs_fts match ? and "+visibleSQL("d", uid)+" limit 1", m).Scan(&text) == nil {
				break
			}
		}
		root := string([]rune(c.stem)[:max(2, len([]rune(c.stem))-1)])
		for _, real := range wordTok.FindAllString(strings.ToLower(text), -1) {
			if !strings.HasPrefix(real, root) || strings.IndexFunc(real, unicode.IsDigit) >= 0 {
				continue
			}
			if d := editDistance(w, []rune(real)); d < best {
				answer, best = real, d
			}
		}
		if best <= 1 {
			break
		}
	}
	return answer
}

// editDistance counts the letters added, missed, changed or swapped between two words.
func editDistance(a, b []rune) int {
	if d := len(a) - len(b); d > 3 || d < -3 {
		return 9
	}
	var before []int
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				cur[j] = min(cur[j], before[j-2]+1)
			}
		}
		before, prev = prev, cur
	}
	return prev[len(b)]
}
