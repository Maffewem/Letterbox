package main

// Titles that Letterbox writes itself, such as "Acme Ltd – Payslip – 28 Nov 2026".

import (
	"database/sql"
	"strings"
)

// yearInTitle are the documents people look for by tax year. They show their date as well.
var yearInTitle = map[string]bool{"P60": true, "P11D": true, "Self Assessment": true, "Tax code notice": true}

// autoTitle is the title a document's current details would give it.
func autoTitle(q Q, id int64) string {
	rows := queryMaps(q, `select c.name corr,d.doc_type,d.doc_date,d.tax_year,d.original_name from documents d
		left join correspondents c on c.id=d.correspondent_id where d.id=?`, id)
	if len(rows) == 0 {
		return ""
	}
	d := rows[0]
	date, has := parseDay(str(d["doc_date"]))
	return buildTitle(str(d["corr"]), str(d["doc_type"]), date, has, str(d["tax_year"]), str(d["original_name"]))
}

// dateOldTitles runs once: before 1.5.0 every payslip in a tax year had the same title. Titles that
// someone has changed are left alone.
func dateOldTitles(db *sql.DB) error {
	return tx(db, func(t *sql.Tx) error {
		if getSetting(t, "titles_dated") != "" {
			return nil
		}
		for _, d := range queryMaps(t, `select d.id,d.title,c.name corr,d.doc_type,d.tax_year from documents d
			left join correspondents c on c.id=d.correspondent_id where d.tax_year is not null and d.doc_date is not null`) {
			typ, id := str(d["doc_type"]), d["id"].(int64)
			parts := []string{typ, str(d["tax_year"])}
			if c := str(d["corr"]); c != "" {
				parts = append([]string{c}, parts...)
			}
			if !taxyTypes[typ] || str(d["title"]) != strings.Join(parts, " – ") {
				continue
			}
			if _, err := t.Exec("update documents set title=? where id=?", autoTitle(t, id), id); err != nil {
				return err
			}
			if err := reindex(t, id); err != nil {
				return err
			}
		}
		return setSetting(t, "titles_dated", "1")
	})
}
