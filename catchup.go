package main

import (
	"database/sql"
	"encoding/json"
)

// catchUp runs once, for documents read before 1.6.0: it clears senders that were never names ("UNITED
// KINGDOM", "Tenant deposit") and fills in missing appointment dates. Anything a person has edited stays.
func catchUp(db *sql.DB) error {
	return tx(db, func(t *sql.Tx) error {
		if getSetting(t, "senders_checked") != "" {
			return nil
		}
		for _, d := range queryMaps(t, `select d.id,d.title,d.content,d.doc_type,d.doc_date,d.due_date,d.uk_meta,c.name corr from documents d
			left join correspondents c on c.id=d.correspondent_id where d.edited=0`) {
			id, typ, text := d["id"].(int64), str(d["doc_type"]), str(d["content"])
			wasAuto, changed := str(d["title"]) == autoTitle(t, id), false
			if c := str(d["corr"]); c != "" && notAName(c) {
				var corr any
				if n := senderFor(text, typ); n != "" {
					cid, err := getOrCreate(t, "correspondents", n)
					if err != nil {
						return err
					}
					corr = cid
				}
				if _, err := t.Exec("update documents set correspondent_id=? where id=?", corr, id); err != nil {
					return err
				}
				changed = true
			}
			if str(d["due_date"]) == "" && typ == "Medical / NHS" {
				day, has := parseDay(str(d["doc_date"]))
				if a, ok := pickAppointment(text, day, has); ok {
					meta := Meta{}
					_ = json.Unmarshal([]byte(str(d["uk_meta"])), &meta)
					meta["appointment"] = dateOnly(a)
					b, _ := json.Marshal(meta)
					if _, err := t.Exec("update documents set due_date=?,uk_meta=? where id=?", dateOnly(a), string(b), id); err != nil {
						return err
					}
				}
			}
			if changed {
				if wasAuto {
					if _, err := t.Exec("update documents set title=? where id=?", autoTitle(t, id), id); err != nil {
						return err
					}
				}
				if err := reindex(t, id); err != nil {
					return err
				}
			}
		}
		return setSetting(t, "senders_checked", "1")
	})
}
