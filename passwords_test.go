package main

import (
	"net/http"
	"testing"
)

func TestCommonPasswords(t *testing.T) {
	for _, p := range []string{"password123", "Password2026!", "P@ssw0rd2026", "p4ssw0rd!!", "qwertyuiop", "1q2w3e4r5t", "1qaz2wsx3edc", "1234567890", "07700900123", "24/12/1985",
		"iloveyou123", "Liverpool2020", "letmein12345", "aaaaaaaaaaaa", "abababab12", "abcdefghij", "Welcome2026!", "Letterbox2026", "SamJones1985", "sam.jones.99", "ilovearsenal"} {
		if !commonPassword(p, "sam", "Sam Jones") {
			t.Errorf("%s was accepted", p)
		}
	}
	for _, p := range []string{"copper-violin-teapot", "marmalade zebra ladder", "x7Gk2pQw9mRt", "Tr0ub4dour-ampersand", "ZÜRICH-gärten-krähe", "V3nq-81xz-LL0w"} {
		if msg := passwordProblem(p, "sam", "Sam Jones"); msg != "" {
			t.Errorf("%s: %s", p, msg)
		}
	}
}

// Every way of choosing a password refuses a common one, and people who already have one are told.
func TestCommonPasswordsAreRefusedEverywhere(t *testing.T) {
	anon := setup(t)
	eq(t, "first account", send(anon, "POST", "/api/setup", map[string]any{"username": "alex", "name": "Alex", "password": "password123"}).Code, 422)
	alex := signIn(t, anon, "/api/setup", map[string]any{"username": "alex", "name": "Alex", "password": "copper-violin-teapot"})
	eq(t, "add someone", send(alex, "POST", "/api/users", map[string]any{"username": "sam", "name": "Sam", "password": "liverpool2026"}).Code, 422)
	eq(t, "add someone well", send(alex, "POST", "/api/users", map[string]any{"username": "sam", "name": "Sam", "password": "marmalade-zebra-ladder"}).Code, 200)
	eq(t, "reset", send(alex, "PATCH", "/api/users/2", map[string]any{"password": "welcome2026"}).Code, 422)
	eq(t, "change", send(alex, "POST", "/api/account/password", map[string]any{"current": "copper-violin-teapot", "new": "alex123456"}).Code, 422)

	if _, err := DB.Exec("update users set pass_hash=? where username='sam'", hashPassword("password123")); err != nil {
		t.Fatal(err)
	}
	weak := func(as http.Handler) any {
		_, m := call(as, "GET", "/api/session", nil)
		return m["user"].(map[string]any)["weak_password"]
	}
	sam := signIn(t, anon, "/api/login", map[string]any{"username": "sam", "password": "password123"})
	eq(t, "sam is told", weak(sam), true)
	eq(t, "alex is not", weak(alex), false)
	_, l := callList(alex, "/api/users")
	for _, u := range l {
		if u["weak_password"] == true {
			t.Error("nobody else should learn that a password is weak")
		}
	}
	eq(t, "sam changes it", send(sam, "POST", "/api/account/password", map[string]any{"current": "password123", "new": "marmalade-zebra-ladder"}).Code, 200)
	eq(t, "no longer weak", weak(sam), false)
}
