package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const (
	insureCar = "Aviva\nMotor insurance certificate\nPolicy number: MOT/448812\nVehicle AB12CDE\nPeriod of insurance from 1 May 2026"
	serviceIt = "Kwik Fit\nInvoice\nInvoice date 4 June 2026\nCar: AB12 CDE\nTotal £189.00"
	financeIt = "Northridge Finance\nHire Purchase Agreement regulated by the Consumer Credit Act\nAgreement number: 77120045\nMonthly payment £210.00"
)

func suggestions(h http.Handler, query string) []suggestion {
	var out []suggestion
	_ = json.Unmarshal(send(h, "GET", "/api/collections/suggestions"+query, nil).Body.Bytes(), &out)
	return out
}

func answer(t *testing.T, h http.Handler, body map[string]any) map[string]any {
	t.Helper()
	rec := send(h, "POST", "/api/collections/suggestions", body)
	if rec.Code != 200 {
		t.Fatalf("%v: %d %s", body, rec.Code, rec.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return out
}

func TestFindKeys(t *testing.T) {
	for text, want := range map[string]string{
		samples["mot"]:     "vehicle AB12CDE",
		samples["council"]: "property LS62QR 5",
		insureCar:          "vehicle AB12CDE,policy MOT448812",
		"Vehicle registration mark: K123 ABC, mileage 90,000":              "vehicle K123ABC",
		"Tenancy\nProperty: Flat 2, 5 Park Lane\nLeeds LS6 2QR":            "property LS62QR 2,5",
		"The property is lovely and warm. Write to us at Leeds LS1 4AB":    "",
		"British Gas Trading Ltd, Company registration number: 03078711":   "",
		"Ref AB12 CDE for your energy account":                             "",
		"Vehicle parts supplier. Company registration number SC123456 Ltd": "",
		samples["gas"]: "", samples["p60"]: "", samples["bank"]: "", samples["will"]: "",
	} {
		var got []string
		for _, k := range findKeys(text) {
			got = append(got, k.Kind+" "+k.Key)
		}
		if g := strings.Join(got, ","); g != want {
			t.Errorf("%.40q: got %q, want %q", text, g, want)
		}
	}
}

func TestSuggestAndKeepFiling(t *testing.T) {
	h := setup(t)
	upload(h, "mot.txt", samples["mot"])
	upload(h, "gas.txt", samples["gas"])
	upload(h, "gas2.txt", strings.ReplaceAll(samples["gas"], "March", "June")) // same sender, twice: not a reason
	if s := suggestions(h, ""); len(s) != 0 {
		t.Fatalf("too eager: %+v", s)
	}
	ins := upload(h, "ins.txt", insureCar)
	s := suggestions(h, "")
	if len(s) != 1 || s[0].Name != "Vehicle AB12 CDE" || len(s[0].Docs) != 2 {
		t.Fatalf("%+v", s)
	}
	if one := suggestions(h, "?document="+itoa(int(ins["id"].(float64)))); len(one) != 1 {
		t.Fatalf("in the document: %+v", one)
	}
	r := answer(t, h, map[string]any{"id": s[0].ID, "accept": true, "name": "The Golf", "auto": true})
	if s := suggestions(h, ""); len(s) != 0 {
		t.Fatalf("still asking: %+v", s)
	}
	svc := upload(h, "service.txt", serviceIt) // filed by itself
	cid := r["id"].(float64)
	if _, l := call(h, "GET", "/api/documents?collection="+itoa(int(cid)), nil); l["total"].(float64) != 3 {
		t.Fatalf("not filed automatically: %v", l["total"])
	}
	send(h, "POST", "/api/collections/"+itoa(int(cid))+"/documents", map[string]any{"ids": []any{svc["id"]}, "remove": true})
	if s := suggestions(h, ""); len(s) != 0 {
		t.Fatalf("asked again after being taken out: %+v", s)
	}
	if err := indexKeys(DB, int64(svc["id"].(float64))); err != nil { // as a later deep read would
		t.Fatal(err)
	}
	if _, l := call(h, "GET", "/api/documents?collection="+itoa(int(cid)), nil); l["total"].(float64) != 2 {
		t.Fatal("put back after being taken out")
	}
}

func TestSuggestAddToExistingAndNo(t *testing.T) {
	h := setup(t)
	a, b := upload(h, "mot.txt", samples["mot"]), upload(h, "ins.txt", insureCar)
	_, c := call(h, "POST", "/api/collections", map[string]any{"name": "My car"})
	send(h, "POST", "/api/collections/"+itoa(int(c["id"].(float64)))+"/documents", map[string]any{"ids": []any{a["id"], b["id"]}})
	upload(h, "service.txt", serviceIt)
	s := suggestions(h, "")
	if len(s) != 1 || s[0].Action != "add" || s[0].Name != "My car" || len(s[0].Docs) != 1 {
		t.Fatalf("%+v", s)
	}
	answer(t, h, map[string]any{"id": s[0].ID, "accept": false})
	upload(h, "finance.txt", financeIt) // one of these is enough
	s = suggestions(h, "")
	if len(s) != 1 || s[0].Action != "create" || !strings.Contains(s[0].Name, "77120045") {
		t.Fatalf("%+v", s)
	}
	answer(t, h, map[string]any{"id": s[0].ID, "accept": false})
	if s := suggestions(h, ""); len(s) != 0 {
		t.Fatalf("asked again: %+v", s)
	}
}

func TestSuggestionsRespectPrivacy(t *testing.T) {
	_, alex, sam := household(t)
	upload(alex, "mot.txt", samples["mot"])
	upload(alex, "ins.txt", insureCar)
	upload(sam, "service.txt", serviceIt)
	if s := suggestions(sam, ""); len(s) != 0 {
		t.Fatalf("sam is told about alex's documents: %+v", s)
	}
	s := suggestions(alex, "")
	if len(s) != 1 || len(s[0].Docs) != 2 {
		t.Fatalf("alex: %+v", s)
	}
	if rec := send(sam, "POST", "/api/collections/suggestions", map[string]any{"id": s[0].ID, "accept": true}); rec.Code != 404 {
		t.Fatalf("sam accepted alex's: %d", rec.Code)
	}
	answer(t, alex, map[string]any{"id": s[0].ID, "accept": true, "auto": true})
	upload(sam, "service2.txt", serviceIt+"\nPaid by card")
	for _, x := range suggestions(sam, "") {
		if x.Action != "create" || len(x.Docs) != 2 {
			t.Errorf("sam: %+v", x)
		}
	}
	if b := send(sam, "GET", "/api/collections", nil).Body.String(); strings.Contains(b, "AB12") {
		t.Errorf("sam's document went into alex's collection: %s", b)
	}
}
