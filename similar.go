package main

// Possible duplicates: the same letter scanned or photographed twice is a different file, so the exact
// copy check does not catch it. This compares the details and the wording, and only ever warns.

import (
	"strings"
	"unicode"
)

func shingles(s string) map[string]bool {
	w := strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	if len(w) > 1500 {
		w = w[:1500]
	}
	out := map[string]bool{}
	for i := 0; i+2 < len(w); i++ {
		out[w[i]+" "+w[i+1]+" "+w[i+2]] = true
	}
	return out
}

func overlap(a, b map[string]bool) float64 {
	if len(a) < 12 || len(b) < 12 { // too little text to judge
		return 0
	}
	n := 0
	for k := range a {
		if b[k] {
			n++
		}
	}
	return float64(n) / float64(len(a)+len(b)-n)
}

// similarDocs lists documents that look like copies of this one (at most three).
func similarDocs(q Q, id, uid int64) []map[string]any {
	out := []map[string]any{}
	const cols = "id,title,doc_type,doc_date,amount,reference,correspondent_id,content"
	me := queryMaps(q, "select "+cols+" from documents where id=?", id)
	if len(me) == 0 {
		return out
	}
	m := me[0]
	rows := queryMaps(q, "select "+cols+` from documents where id!=? and `+visibleSQL("documents", uid)+` and (doc_date=? or amount=? or reference=? or correspondent_id=?)
		order by id desc limit 200`, id, m["doc_date"], m["amount"], m["reference"], m["correspondent_id"])
	mine := shingles(str(m["content"]))
	for _, r := range rows {
		differs := func(k string) bool { return m[k] != nil && r[k] != nil && m[k] != r[k] }
		if differs("doc_date") || differs("amount") || differs("reference") { // next month's bill is not a copy
			continue
		}
		same := func(k string) bool { return m[k] != nil && m[k] == r[k] }
		details := same("correspondent_id") && same("doc_date") && same("amount") && same("doc_type")
		if details || overlap(mine, shingles(str(r["content"]))) >= 0.6 {
			out = append(out, map[string]any{"id": r["id"], "title": r["title"]})
			if len(out) == 3 {
				break
			}
		}
	}
	return out
}
