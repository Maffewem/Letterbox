package main

import (
	"database/sql"
	"regexp"
	"strings"
)

// User-defined auto-tagging rules: "if the document mentions X, tag it Y / set sender / set type".
// Whole-word, case-insensitive. Go's RE2 has no lookbehind, so word edges use explicit boundary classes.

const maxHay = 60000

type Rule struct {
	ID            int64
	Name          string
	Pats          []*regexp.Regexp
	All           bool
	Tags          []string
	Correspondent string
	DocType       string
	Collection    string
}

var splitTerms = regexp.MustCompile(`[,\n]`)

func terms(s string) []string {
	var out []string
	for _, t := range splitTerms.Split(s, -1) {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// wordPat: whole word/phrase, any case. (?:^|[^\p{L}\p{N}_]) / (?:$|...) replace \b-style lookarounds.
func wordPat(term string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}_])` + regexp.QuoteMeta(term) + `(?:$|[^\p{L}\p{N}_])`)
}

func loadRules(q Q, ruleID int64) []Rule {
	query, args := "select id,name,keywords,match_all,tags,correspondent,doc_type,coalesce(collection,'') from rules where enabled=1 order by id", []any(nil)
	if ruleID != 0 {
		query, args = "select id,name,keywords,match_all,tags,correspondent,doc_type,coalesce(collection,'') from rules where id=?", []any{ruleID}
	}
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []Rule
	for rows.Next() {
		var id int64
		var name, kw string
		var all int
		var tags, corr, dtype, coll sql.NullString
		if rows.Scan(&id, &name, &kw, &all, &tags, &corr, &dtype, &coll) != nil {
			continue
		}
		ts := terms(kw)
		if len(ts) == 0 {
			continue
		}
		r := Rule{ID: id, Name: name, All: all != 0, Tags: terms(tags.String),
			Correspondent: strings.TrimSpace(corr.String), DocType: strings.TrimSpace(dtype.String), Collection: strings.TrimSpace(coll.String)}
		for _, t := range ts {
			r.Pats = append(r.Pats, wordPat(t))
		}
		out = append(out, r)
	}
	return out
}

func haystack(title, filename, content string) string {
	if len(content) > maxHay {
		content = content[:maxHay]
	}
	return title + "\n" + filename + "\n" + content
}

type RuleResult struct {
	Tags          []string
	Correspondent string
	DocType       string
	Collections   []string
	Matched       []string
}

func (r Rule) matches(hay string) bool {
	hits := 0
	for _, p := range r.Pats {
		if p.MatchString(hay) {
			hits++
		}
	}
	if r.All {
		return hits == len(r.Pats)
	}
	return hits > 0
}

func evaluate(rules []Rule, hay string) RuleResult {
	var res RuleResult
	seen, seenColl := map[string]bool{}, map[string]bool{}
	for _, r := range rules {
		if !r.matches(hay) {
			continue
		}
		res.Matched = append(res.Matched, r.Name)
		for _, t := range r.Tags {
			if !seen[t] {
				seen[t] = true
				res.Tags = append(res.Tags, t)
			}
		}
		if r.Collection != "" && !seenColl[strings.ToLower(r.Collection)] {
			seenColl[strings.ToLower(r.Collection)] = true
			res.Collections = append(res.Collections, r.Collection)
		}
		if res.Correspondent == "" { // first matching rule wins
			res.Correspondent = r.Correspondent
		}
		if res.DocType == "" {
			res.DocType = r.DocType
		}
	}
	return res
}

type ApplyResult struct {
	Matched  int      `json:"matched"`
	Changed  int      `json:"changed"`
	Examples []string `json:"examples"`
}

// applyExisting runs rules over stored documents. Tags are always added; sender/type are only set when
// the document has none (or "Other"), unless overwrite is true.
func applyExisting(q Q, ruleID int64, dryRun, overwrite bool, docID int64) ApplyResult {
	return applyRulesFor(q, 0, ruleID, dryRun, overwrite, docID)
}

// applyRulesFor limits a run to the documents uid can see (0: all of them).
func applyRulesFor(q Q, uid, ruleID int64, dryRun, overwrite bool, docID int64) ApplyResult {
	res := ApplyResult{Examples: []string{}}
	rs := loadRules(q, ruleID)
	if len(rs) == 0 {
		return res
	}
	sqlq := "select id,title,coalesce(original_name,''),substr(content,1,?),coalesce(doc_type,'Other'),correspondent_id from documents where " + visibleSQL("documents", uid)
	args := []any{maxHay}
	if docID != 0 {
		sqlq += " and id=?"
		args = append(args, docID)
	}
	type row struct {
		id                            int64
		title, orig, content, doctype string
		corrID                        sql.NullInt64
	}
	var docs []row
	rows, err := q.Query(sqlq, args...)
	if err != nil {
		return res
	}
	for rows.Next() {
		var r row
		if rows.Scan(&r.id, &r.title, &r.orig, &r.content, &r.doctype, &r.corrID) == nil {
			docs = append(docs, r)
		}
	}
	rows.Close()
	for _, d := range docs {
		ev := evaluate(rs, haystack(d.title, d.orig, d.content))
		if len(ev.Matched) == 0 {
			continue
		}
		res.Matched++
		if len(res.Examples) < 8 {
			res.Examples = append(res.Examples, d.title)
		}
		have := map[string]bool{}
		trs, _ := q.Query("select t.name from tags t join document_tags x on x.tag_id=t.id where x.document_id=?", d.id)
		for trs != nil && trs.Next() {
			var n string
			if trs.Scan(&n) == nil {
				have[strings.ToLower(n)] = true
			}
		}
		if trs != nil {
			trs.Close()
		}
		var newColls []string
		for _, c := range ev.Collections {
			if !inCollectionNamed(q, d.id, c) {
				newColls = append(newColls, c)
			}
		}
		var newTags []string
		for _, t := range ev.Tags {
			if !have[strings.ToLower(t)] {
				newTags = append(newTags, t)
			}
		}
		setCorr := ev.Correspondent != "" && (overwrite || !d.corrID.Valid)
		setType := ev.DocType != "" && (overwrite || d.doctype == "" || d.doctype == "Other")
		if len(newTags) > 0 || len(newColls) > 0 || setCorr || setType {
			res.Changed++
		}
		if dryRun {
			continue
		}
		for _, t := range newTags {
			_ = addTag(q, d.id, t)
		}
		for _, c := range newColls {
			fileInCollection(q, d.id, c)
		}
		if setCorr {
			if cid, err := getOrCreate(q, "correspondents", ev.Correspondent); err == nil {
				_, _ = q.Exec("update documents set correspondent_id=? where id=?", cid, d.id)
			}
		}
		if setType {
			var date sql.NullString
			_ = q.QueryRow("select doc_date from documents where id=?", d.id).Scan(&date)
			_, _ = q.Exec("update documents set doc_type=? where id=?", ev.DocType, d.id)
			_ = syncTaxYear(q, d.id, d.doctype, date.String)
		}
		if setCorr {
			_ = reindex(q, d.id)
		}
	}
	return res
}

// inCollectionNamed reports whether the document is already in the collection with this name.
func inCollectionNamed(q Q, docID int64, name string) bool {
	return len(queryMaps(q, `select 1 from collections c join collection_documents x on x.collection_id=c.id
		where x.document_id=? and c.name=? collate nocase`, docID, name)) > 0
}

// fileInCollection adds the document to the collection called name, creating a plain collection if there is none yet.
func fileInCollection(q Q, docID int64, name string) {
	name = strings.TrimSpace(name)
	if name == "" {
		return
	}
	var cid int64
	if rows := queryMaps(q, "select id from collections where name=? collate nocase", name); len(rows) > 0 {
		cid, _ = rows[0]["id"].(int64)
	} else if id, err := createCollection(q, name, "collection", "Filled by a rule", ownerOf(q, docID)); err == nil {
		cid = id
	}
	if cid != 0 {
		addToCollection(q, cid, docID)
	}
}

func ownerOf(q Q, docID int64) int64 {
	var id int64
	_ = q.QueryRow("select coalesce(owner_id,0) from documents where id=?", docID).Scan(&id)
	return id
}
