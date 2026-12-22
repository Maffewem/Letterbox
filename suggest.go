package main

// Suggested collections. Documents about one thing usually share something specific: a number
// plate, the address of a property, a policy, agreement or claim number. Those are kept in
// doc_keys, and documents that share one are offered as a collection. A shared sender alone is
// never enough. Nothing is grouped without the user saying yes.

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"sort"
	"strings"
)

type docKey struct{ Kind, Key, Label string }

var (
	plateNew      = regexp.MustCompile(`\b([A-HJ-PR-Y][A-HJ-PR-Y]\d{2})\s?([A-HJ-PR-Z]{3})\b`)
	plateLabelled = regexp.MustCompile(`(?i)(?:registration|\breg\b\.?|\bVRM\b|number plate)(?:\s+(?:mark|number|no\.?|plate))?\s*[:.\-]?\s*((?-i:[A-Z][A-Z0-9]{0,3}\s?[A-Z0-9]{1,4}))\b`)
	plateOld      = regexp.MustCompile(`^(?:[A-Z]\d{1,3}[A-Z]{3}|[A-Z]{3}\d{1,3}[A-Z]|[A-Z]{1,3}\d{1,4})$`) // prefix, suffix, Northern Ireland
	vehicleWords  = regexp.MustCompile(`(?i)\b(?:vehicles?|cars?|van|motor\w*|MOT|V5C|DVLA|odometer|mileage)\b`)
	propertyLabel = regexp.MustCompile(`(?i)\b(?:(?:address of (?:the )?)?property(?: address)?|(?:the )?premises|property to be (?:purchased|let|mortgaged))\s*(?::|\bat\b|\bis\b)\s*`)
	numberedRe    = regexp.MustCompile(`(?i)\b(policy|agreement|claim)\s+(?:no\.?|number|ref(?:erence)?\.?)\s*[:#.]?\s*([A-Z0-9][A-Z0-9/\-]{4,24})`)
	digitsRe      = regexp.MustCompile(`\d+`)
	notAlnum      = regexp.MustCompile(`[^A-Z0-9]`)
)

// startsSomething lists types where one document is reason enough to offer a collection.
var startsSomething = map[string]string{"Loan / finance agreement": "finance agreement", "Mortgage": "mortgage", "Tenancy agreement": "tenancy", "Vehicle V5C": "vehicle"}

func findKeys(text string) []docKey {
	var out []docKey
	seen := map[string]bool{}
	count := map[string]int{}
	add := func(kind, key, label string) {
		if key != "" && !seen[kind+key] && count[kind] < 5 { // a list of fifty policies is not about any of them
			seen[kind+key] = true
			count[kind]++
			out = append(out, docKey{kind, key, label})
		}
	}
	if vehicleWords.MatchString(text) {
		for _, m := range plateNew.FindAllStringSubmatch(text, -1) {
			add("vehicle", m[1]+m[2], m[1]+" "+m[2])
		}
		for _, m := range plateLabelled.FindAllStringSubmatch(text, -1) {
			if p := wsRe.ReplaceAllString(m[1], ""); plateOld.MatchString(p) {
				add("vehicle", p, strings.Join(strings.Fields(m[1]), " "))
			}
		}
	}
	for _, m := range propertyLabel.FindAllStringIndex(text, -1) {
		rest := text[m[1]:min(len(text), m[1]+160)]
		pc := postcodeRe.FindStringSubmatchIndex(rest)
		if pc == nil {
			continue
		}
		addr := rest[:pc[0]]
		parts := strings.FieldsFunc(addr, func(r rune) bool { return r == ',' || r == '\n' || r == '\r' })
		if len(parts) == 0 {
			continue
		}
		label := strings.Join(strings.Fields(parts[0]), " ")
		if l := strings.ToLower(label); len(parts) > 1 && (strings.HasPrefix(l, "flat") || strings.HasPrefix(l, "apartment") || digitsRe.FindString(l) == l) {
			label += ", " + strings.Join(strings.Fields(parts[1]), " ")
		}
		if label == "" || len(label) > 60 || label[0] >= 'a' && label[0] <= 'z' { // a sentence, not an address
			continue
		}
		id := strings.Join(digitsRe.FindAllString(addr, -1), ",")
		if id == "" {
			id = strings.ToUpper(label)
		}
		add("property", rest[pc[2]:pc[3]]+rest[pc[4]:pc[5]]+" "+id, label)
	}
	for _, m := range numberedRe.FindAllStringSubmatch(text, -1) {
		n := strings.ToUpper(strings.Trim(m[2], "/-"))
		if len(strings.Join(digitsRe.FindAllString(n, -1), "")) >= 4 {
			add(strings.ToLower(m[1]), notAlnum.ReplaceAllString(n, ""), n)
		}
	}
	return out
}

// indexKeys records what a document is about, and files it where the user asked for that.
func indexKeys(q Q, id int64) error {
	rows := queryMaps(q, "select content,sha256,coalesce(owner_id,0) owner from documents where id=?", id)
	if len(rows) == 0 {
		return nil
	}
	if _, err := q.Exec("delete from doc_keys where document_id=?", id); err != nil {
		return err
	}
	for _, k := range findKeys(str(rows[0]["content"])) {
		if _, err := q.Exec("insert or ignore into doc_keys(document_id,kind,key,label) values(?,?,?,?)", id, k.Kind, k.Key, k.Label); err != nil {
			return err
		}
		for _, c := range queryMaps(q, `select c.id from collection_keys ck join collections c on c.id=ck.collection_id
			where ck.auto=1 and ck.kind=? and ck.key=? and coalesce(c.owner_id,0)=?`, k.Kind, k.Key, rows[0]["owner"]) {
			cid, _ := c["id"].(int64)
			if len(queryMaps(q, "select 1 from suggestion_dismissed where id=?", dismissAdd(cid, str(rows[0]["sha256"])))) == 0 { // not if it was taken out before
				addToCollection(q, cid, id)
			}
		}
	}
	_, err := q.Exec("update documents set keys_v=1 where id=?", id)
	return err
}

// indexOldKeys covers documents stored before suggestions existed.
func indexOldKeys() {
	for _, r := range queryMaps(DB, "select id from documents where keys_v=0") {
		id, _ := r["id"].(int64)
		if err := tx(DB, func(t *sql.Tx) error { return indexKeys(t, id) }); err != nil {
			log.Printf("suggestions: document %d: %v", id, err)
		}
	}
}

func dismissAdd(cid int64, sha string) string { return fmt.Sprintf("add|%d|%s", cid, sha) }

func dismissSuggestion(q Q, uid int64, id string) {
	_, _ = q.Exec("insert or ignore into suggestion_dismissed(user_id,id) values(?,?)", uid, id)
}

// takenOut remembers that a document does not belong in a collection, so it is not offered again.
func takenOut(q Q, uid, cid, docID int64) {
	for _, r := range queryMaps(q, "select sha256 from documents where id=?", docID) {
		dismissSuggestion(q, uid, dismissAdd(cid, str(r["sha256"])))
	}
}

type sugDoc struct {
	ID    int64  `json:"id"`
	Title string `json:"title"`
	sha   string
	typ   string
	corr  string
}

type suggestion struct {
	ID         string   `json:"id"`
	Action     string   `json:"action"` // create | add
	Name       string   `json:"name"`
	Collection int64    `json:"collection,omitempty"`
	Why        string   `json:"why"`
	Docs       []sugDoc `json:"docs"`
	CanAuto    bool     `json:"can_auto"`
	kind, key  string
}

var kindOrder = map[string]int{"vehicle": 0, "property": 1, "claim": 2, "agreement": 3, "policy": 4, "start": 5}

func suggestName(kind, label string, docs []sugDoc) string {
	sender := ""
	for _, d := range docs {
		if d.corr != "" {
			sender = d.corr + " "
			break
		}
	}
	switch kind {
	case "vehicle":
		return "Vehicle " + label
	case "property":
		return label
	case "start":
		label = startsSomething[docs[0].typ]
	default:
		label = kind + " " + label
	}
	n := sender + label
	return strings.ToUpper(n[:1]) + n[1:]
}

// collectionSuggestions works out what to offer uid, from documents uid can see.
func collectionSuggestions(q Q, uid int64) []suggestion {
	docs := docsFor(uid)
	type group struct {
		kind, key, label string
		docs             []sugDoc
	}
	groups := map[string]*group{}
	var order []*group
	put := func(kind, key, label string, r map[string]any) {
		g := groups[kind+"|"+key]
		if g == nil {
			g = &group{kind: kind, key: key, label: label}
			groups[kind+"|"+key] = g
			order = append(order, g)
		}
		id, _ := r["id"].(int64)
		g.docs = append(g.docs, sugDoc{ID: id, Title: str(r["title"]), sha: str(r["sha256"]), typ: str(r["doc_type"]), corr: str(r["corr"])})
	}
	const cols = "d.id,d.title,d.sha256,d.doc_type,c.name corr"
	for _, r := range queryMaps(q, "select "+cols+",k.kind,k.key,k.label from doc_keys k join "+docs+` d on d.id=k.document_id
		left join correspondents c on c.id=d.correspondent_id where d.archived=0 order by d.id`) {
		put(str(r["kind"]), str(r["key"]), str(r["label"]), r)
	}
	for _, r := range queryMaps(q, "select "+cols+" from "+docs+` d left join correspondents c on c.id=d.correspondent_id
		where d.archived=0 and not exists(select 1 from doc_keys k where k.document_id=d.id) order by d.id`) {
		if startsSomething[str(r["doc_type"])] != "" {
			put("start", str(r["sha256"]), "", r)
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return kindOrder[order[i].kind] < kindOrder[order[j].kind] })

	dismissed := map[string]bool{}
	for _, r := range queryMaps(q, "select id from suggestion_dismissed where user_id=?", uid) {
		dismissed[str(r["id"])] = true
	}
	names := map[int64]string{}
	for _, c := range collectionList(q, uid) {
		if id, ok := c["id"].(int64); ok && str(c["kind"]) != "batch" {
			names[id] = str(c["name"])
		}
	}
	members := map[int64]map[int64]bool{} // collection -> documents
	for _, r := range queryMaps(q, "select x.collection_id c, x.document_id d from collection_documents x join "+docs+" d on d.id=x.document_id") {
		c, _ := r["c"].(int64)
		d, _ := r["d"].(int64)
		if members[c] == nil {
			members[c] = map[int64]bool{}
		}
		members[c][d] = true
	}
	about := map[string]int64{}
	for _, r := range queryMaps(q, "select collection_id,kind,key from collection_keys order by collection_id desc") {
		if c, _ := r["collection_id"].(int64); names[c] != "" {
			about[str(r["kind"])+"|"+str(r["key"])] = c
		}
	}

	out := []suggestion{}
	var covered []map[int64]bool // sets already offered or turned down: don't ask again in other words
	for _, g := range order {
		id := g.kind + "|" + g.key
		set, starts := map[int64]bool{}, false
		for _, d := range g.docs {
			set[d.ID] = true
			starts = starts || startsSomething[d.typ] != ""
		}
		target, most := about[id], 1
		together := false
		for c := range names {
			n := 0
			for d := range set {
				if members[c][d] {
					n++
				}
			}
			together = together || n == len(set)
			named := g.kind == "vehicle" && strings.Contains(notAlnum.ReplaceAllString(strings.ToUpper(names[c]), ""), g.key)
			if about[id] == 0 && (n > most || n == most && n > 1 && c < target || named && target == 0) {
				target, most = c, max(n, most)
			}
		}
		if target != 0 {
			var missing []sugDoc
			for _, d := range g.docs {
				if !members[target][d.ID] && !dismissed[dismissAdd(target, d.sha)] {
					missing = append(missing, d)
				}
			}
			covered = append(covered, set)
			if len(missing) > 0 {
				out = append(out, suggestion{ID: fmt.Sprintf("add|%d|%s", target, id), Action: "add", Name: names[target], Collection: target,
					Why: "Also mentions " + g.label, Docs: missing, kind: g.kind, key: g.key})
			}
			continue
		}
		if together || len(set) < 2 && !starts {
			continue
		}
		sub := false
		for _, c := range covered {
			all := true
			for d := range set {
				all = all && c[d]
			}
			sub = sub || all
		}
		if sub {
			continue
		}
		covered = append(covered, set)
		if dismissed[id] {
			continue
		}
		why := fmt.Sprintf("%d documents mention %s", len(set), g.label)
		if len(set) == 1 {
			why = "More paperwork usually follows one of these"
		}
		out = append(out, suggestion{ID: id, Action: "create", Name: suggestName(g.kind, g.label, g.docs), Why: why, Docs: g.docs,
			CanAuto: g.kind != "start", kind: g.kind, key: g.key})
	}
	return out
}

func (s *Server) listSuggestions(w http.ResponseWriter, r *http.Request) {
	all := collectionSuggestions(DB, uidOf(r))
	if id := qInt(r, "document", 0); id != 0 {
		one := []suggestion{}
		for _, g := range all {
			for _, d := range g.Docs {
				if d.ID == int64(id) {
					one = append(one, g)
					break
				}
			}
		}
		all = one
	}
	writeJSON(w, 200, all)
}

// answerSuggestion accepts or turns down one. The suggestion is worked out again here, so the
// browser can only ever accept something Letterbox is actually offering this person.
func (s *Server) answerSuggestion(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID     string `json:"id"`
		Accept bool   `json:"accept"`
		Name   string `json:"name"`
		Auto   bool   `json:"auto"`
	}
	if !readJSON(w, r, &in) {
		return
	}
	uid := uidOf(r)
	var g *suggestion
	for _, x := range collectionSuggestions(DB, uid) {
		if x.ID == in.ID {
			g = &x
			break
		}
	}
	if g == nil {
		httpErr(w, 404, "That suggestion is no longer needed")
		return
	}
	if !in.Accept {
		if g.Action == "add" {
			for _, d := range g.Docs {
				dismissSuggestion(DB, uid, dismissAdd(g.Collection, d.sha))
			}
		} else {
			dismissSuggestion(DB, uid, g.ID)
		}
		writeJSON(w, 200, map[string]any{"ok": true})
		return
	}
	cid, name := g.Collection, g.Name
	if g.Action == "create" {
		if n := strings.TrimSpace(in.Name); n != "" {
			name = n
		}
		for _, c := range collectionList(DB, uid) { // the name of one you already have: use that
			if strings.EqualFold(str(c["name"]), name) {
				cid, _ = c["id"].(int64)
			}
		}
	}
	err := tx(DB, func(t *sql.Tx) error {
		if cid == 0 {
			name = uniqueCollectionName(t, name)
			var err error
			if cid, err = createCollection(t, name, "collection", "", uid); err != nil {
				return err
			}
			logEventBy(t, uid, name, "collection created", "suggested")
		}
		for _, d := range g.Docs {
			addToCollection(t, cid, d.ID)
		}
		if g.Action == "create" && g.kind != "start" {
			_, err := t.Exec("insert or replace into collection_keys(collection_id,kind,key,auto) values(?,?,?,?)", cid, g.kind, g.key, b2i(in.Auto))
			return err
		}
		return nil
	})
	if err != nil {
		httpErr(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"id": cid, "name": name, "added": len(g.Docs)})
}
