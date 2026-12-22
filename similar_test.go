package main

import (
	"os"
	"testing"
)

func TestPossibleDuplicates(t *testing.T) {
	h := setup(t)
	bill := samples["gas"]
	a := upload(h, "a.txt", bill)
	b := upload(h, "b.txt", bill+"\n(second photograph of the same letter)")
	next := upload(h, "c.txt", "British Gas\nYour energy statement\nStatement date: 3 April 2026\nElectricity 390 kWh used. Gas 900 kWh. Standing charge applies.\nTotal amount due: £118.40")
	get := func(r map[string]any) []any {
		_, d := call(h, "GET", "/api/documents/"+itoa(int(r["id"].(float64))), nil)
		l, _ := d["similar"].([]any)
		return l
	}
	if len(get(a)) != 1 || len(get(b)) != 1 {
		t.Fatalf("the two scans should point at each other: %v %v", get(a), get(b))
	}
	if len(get(next)) != 0 {
		t.Fatalf("next month's bill is not a copy: %v", get(next))
	}
}

func TestHEIC(t *testing.T) {
	if !have("sips") {
		t.Skip("needs sips (macOS) to make a sample HEIC")
	}
	h := setup(t)
	d := t.TempDir()
	if err := writeTestJPEG(d+"/p.jpg", 600, 800); err != nil {
		t.Fatal(err)
	}
	if _, err := run(60e9, "sips", "-s", "format", "heic", d+"/p.jpg", "--out", d+"/IMG_1.HEIC"); err != nil {
		t.Skip("this Mac cannot write HEIC: " + err.Error())
	}
	b, _ := os.ReadFile(d + "/IMG_1.HEIC")
	r := uploadBytes(h, "IMG_1.HEIC", b)
	if r["error"] != nil {
		t.Fatal(r["error"])
	}
	_, doc := call(h, "GET", "/api/documents/"+itoa(int(r["id"].(float64))), nil)
	if doc["mime"] != "image/jpeg" || doc["has_thumb"] != true {
		t.Fatalf("HEIC should be stored as a JPEG with a thumbnail: %v %v", doc["mime"], doc["has_thumb"])
	}
}
