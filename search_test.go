package main

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"
)

func find(h interface{ get(string) map[string]any }, q string) ([]string, string) {
	r := h.get("/api/documents?q=" + url.QueryEscape(q))
	var out []string
	for _, i := range r["items"].([]any) {
		out = append(out, i.(map[string]any)["title"].(string))
	}
	return out, str(r["note"])
}

type getter func(string) map[string]any

func (g getter) get(p string) map[string]any { return g(p) }

const (
	motorText = "Aviva\nMotor policy schedule\nPolicy number: MP-88213\nVehicle: Ford Focus AB12 CDE\nRenewal date: 14 March 2027\nTotal premium £412.50\nDate of issue: 1 March 2026\n"
	motText   = "MOT test certificate\nVehicle testing station: Kerr Garage\nRegistration AB12CDE\nOdometer 51,022\nDate of issue: 2 May 2026\nExpiry date: 1 May 2027\n"
	gasText   = "British Gas\nYour energy statement\nStanding charge 12p\nInvoice date: 3 November 2026\nAmount due £84.20\nSort code 12-34-56\n"
	apptText  = "NHS\nLeeds General Infirmary\nDate: 9 November 2026\nDear Alex,\nYour appointment with the eye clinic has been booked.\nTuesday 12 January 2027 at 10:30am\nIf you cannot attend please call.\n"
)

func TestEverydaySearches(t *testing.T) {
	h := setup(t)
	for n, s := range map[string]string{"motor.txt": motorText, "mot.txt": motText, "gas.txt": gasText, "appt.txt": apptText} {
		upload(h, n, s)
	}
	g := getter(func(p string) map[string]any {
		var m map[string]any
		_ = json.Unmarshal(send(h, "GET", p, nil).Body.Bytes(), &m)
		return m
	})
	for _, c := range []struct{ q, want, note string }{
		{"car insurance", "Insurance", ""}, {"when does my MOT expire", "MOT certificate", ""}, {"when does my MOT expire?", "MOT certificate", ""},
		{"AB12CDE", "Insurance", ""}, {"ab12 cde", "MOT certificate", ""}, {"ab12cd", "Insurance", ""}, {"123456", "British Gas", ""},
		{"gas bill november", "British Gas", ""}, {"84.20", "British Gas", ""}, {"hospital appointment", "NHS", ""},
		{"brittish gas", "British Gas", "“british gas”"}, {"insurence", "Insurance", ""}, {"gass enrgy", "British Gas", "“gas energy”"}, {"aviva zebra", "Insurance", "“zebra”"},
		{"gas aviva", "British Gas", "closest"},
	} {
		got, note := find(g, c.q)
		if !strings.Contains(strings.Join(got, "|"), c.want) || (c.note == "") != (note == "") || !strings.Contains(note, c.note) {
			t.Errorf("%q: %v note %q", c.q, got, note)
		}
	}
	for _, q := range []string{"ZZ99 XYZ", "999.99", "zebra", "gas 1887", "* OR (", "NEAR(", "title:x"} {
		if got, note := find(g, q); len(got) > 0 {
			t.Errorf("%q should find nothing: %v %q", q, got, note)
		}
	}
}

// Suggestions must not give away words from papers this person cannot see.
func TestSpellingKeepsSecrets(t *testing.T) {
	_, alex, sam := household(t)
	upload(alex, "secret.txt", "Zanzibar Clinic Ltd\nInvoice\nTotal due £431.77\n")
	if b := send(alex, "GET", "/api/documents?q=zanzibaar", nil).Body.String(); !strings.Contains(b, "zanzibar") {
		t.Error("the owner should get a suggestion", b)
	}
	for _, q := range []string{"zanzibaar", "zanzibar", "zanzibaar+clinic"} {
		if b := send(sam, "GET", "/api/documents?q="+q, nil).Body.String(); !strings.Contains(b, `"total":0`) || strings.Contains(b, `"note":"S`) || strings.Contains(b, "nothing mentions") {
			t.Error(q, "tells Sam something:", b)
		}
	}
}

func TestSendersAreNames(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	for text, want := range map[string]string{
		"UNITED KINGDOM\nPASSPORT\nNationality BRITISH CITIZEN\nDate of expiry: 3 March 2036":                                                                    "HM Passport Office",
		"PASSPORT\nREPUBLIC OF IRELAND\nNationality IRISH\nDate of expiry: 3 March 2036":                                                                         "",
		"Assured shorthold tenancy agreement\nLandlord tenant deposit scheme rules apply\nLandlord: Mr J R Whitcombe\nTenant: A Smith\nTenant deposit £1,100.00": "Mr J R Whitcombe",
		"Assured shorthold tenancy agreement\nLandlord: Harcourt & Pyle Lettings\nTenant: A Smith":                                                               "Harcourt & Pyle Lettings",
	} {
		if got := analyse(text, "x.pdf", now).Correspondent; got != want {
			t.Errorf("%.40q: %q, want %q", text, got, want)
		}
	}
	a := analyse("Tenancy agreement\nassured shorthold tenancy\nThe rent is £950.00 per calendar month\nDeposit £1,100.00\n", "t.pdf", now)
	if a.Amount == nil || *a.Amount != 950 {
		t.Error("rent", a.Amount)
	}
}

func TestAppointments(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	for text, want := range map[string]string{
		apptText: "2027-01-12",
		"NHS\nDate: 9 November 2026\nOutpatient clinic\nAppointment date: 14/01/2027\nTime: 09:15":                   "2027-01-14",
		"NHS\nDate: 9 November 2026\nPatient\nWe look forward to seeing you. Please attend the clinic on 4 Jan 2027": "2027-01-04",
		"NHS\nDate: 9 November 2026\nPatient seen in clinic. Previous appointment: 2 October 2026":                   "",
		"NHS\nDate: 9 November 2026\nPatient\nPlease book your appointment before 1 February 2027":                   "",
		"NHS\nDate: 9 November 2026\nPatient\nYour prescription certificate\nExpires: 8 November 2027":               "2027-11-08",
	} {
		if a := analyse(text, "x.pdf", now); a.DueDate != want || a.DocDate != "2026-11-09" {
			t.Errorf("%.90q: due %q want %q, dated %q", text, a.DueDate, want, a.DocDate)
		}
	}
}

func TestCatchUp(t *testing.T) {
	h := setup(t)
	p, q, n := upload(h, "p.txt", passportText)["id"], upload(h, "q.txt", passportText+"2")["id"], upload(h, "n.txt", apptText)["id"]
	cid, _ := getOrCreate(DB, "correspondents", "UNITED KINGDOM")
	for _, x := range []string{"update documents set correspondent_id=? where doc_type='Passport'", "update documents set due_date=null where ?>0"} {
		if _, err := DB.Exec(x, cid); err != nil {
			t.Fatal(err)
		}
	}
	_, _ = DB.Exec("update documents set edited=1 where id=?", q)
	_, _ = DB.Exec("update documents set title=? where id=?", autoTitle(DB, int64(p.(float64))), p)
	_, _ = DB.Exec("delete from settings where key='senders_checked'")
	if err := catchUp(DB); err != nil {
		t.Fatal(err)
	}
	get := func(id any) map[string]any {
		return queryMaps(DB, "select d.title,d.due_date,c.name from documents d left join correspondents c on c.id=d.correspondent_id where d.id=?", id)[0]
	}
	eq(t, "sender", str(get(p)["name"]), "HM Passport Office")
	eq(t, "edited kept", str(get(q)["name"]), "UNITED KINGDOM")
	eq(t, "appointment", str(get(n)["due_date"]), "2027-01-12")
	if !strings.HasPrefix(str(get(p)["title"]), "HM Passport Office – Passport") {
		t.Error(get(p)["title"])
	}
}
