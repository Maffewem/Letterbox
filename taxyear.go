package main

// Which documents have a tax year, and which are about money. A passport or a hospital letter has neither,
// so those are only ever filed by the ordinary year on them.

import (
	"database/sql"
	"slices"
)

// taxYearTypes are given a tax year automatically. Council tax is left out: its year starts on 1 April and
// it does not go on a tax return.
var taxYearTypes = []string{"P60", "P45", "P11D", "Payslip", "Self Assessment", "Tax code notice", "Bank statement",
	"Loan / finance agreement", "Mortgage", "Pension statement", "Utility bill", "Insurance", "Invoice / Receipt"}

// moneyTypes are documents where an amount is worth asking for.
var moneyTypes = append(slices.Clone(taxYearTypes), "Council tax bill", "TV Licence", "Tenancy agreement")

// autoTaxYear is the tax year a document of this type and date gets when nothing on it says otherwise.
func autoTaxYear(docType, docDate string) string {
	if d, ok := parseDay(docDate); ok && slices.Contains(taxYearTypes, docType) {
		return taxYearFor(d)
	}
	return ""
}

// syncTaxYear keeps the tax year in step after a document's type or date has changed. A tax year that
// differs from the one its old date would give was read from the page or typed in, and is left alone.
func syncTaxYear(q Q, id int64, oldType, oldDate string) error {
	var typ, date, ty sql.NullString
	if err := q.QueryRow("select doc_type,doc_date,tax_year from documents where id=?", id).Scan(&typ, &date, &ty); err != nil {
		return err
	}
	if typ.String == oldType && date.String == oldDate {
		return nil
	}
	if ty.String != "" {
		if d, ok := parseDay(oldDate); !ok || ty.String != taxYearFor(d) {
			return nil
		}
	}
	_, err := q.Exec("update documents set tax_year=nullif(?,'') where id=?", autoTaxYear(typ.String, date.String), id)
	return err
}

// dropOldTaxYears runs once, for libraries from before 1.4.0, when every dated document was given a tax year.
func dropOldTaxYears(db *sql.DB) error {
	return tx(db, func(t *sql.Tx) error {
		if getSetting(t, "tax_years_tidied") != "" {
			return nil
		}
		for _, d := range queryMaps(t, "select id,doc_type,doc_date,edited from documents where tax_year is not null and doc_date is not null") {
			date, ok := parseDay(str(d["doc_date"]))
			if !ok || slices.Contains(taxYearTypes, str(d["doc_type"])) {
				continue
			}
			// Untouched details were all filled in by Letterbox. Otherwise only the year it would have chosen goes.
			if _, err := t.Exec("update documents set tax_year=null where id=? and (edited=0 or tax_year=?)", d["id"], taxYearFor(date)); err != nil {
				return err
			}
		}
		return setSetting(t, "tax_years_tidied", "1")
	})
}
