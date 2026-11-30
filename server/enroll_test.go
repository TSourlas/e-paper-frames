package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlug(t *testing.T) {
	for in, want := range map[string]string{"Γονείς": "goneis", "Mum & Dad": "mum-dad", "  Brother!! ": "brother", "Θοδωρής": "thodoris", "???": ""} {
		if got := slug(in); got != want {
			t.Errorf("slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEnrolmentFlow(t *testing.T) {
	dir := t.TempDir()
	db, err := OpenDB(filepath.Join(dir, "f.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := db.UpsertFrame("me", "Me", "old-token-of-the-existing-frame-000000000"); err != nil {
		t.Fatal(err)
	}
	s, _ := NewServer(db, NewRenderer(db, dir, ""), Config{TZ: "UTC", Data: dir})
	h := s.PublicHandler()
	call := func(method, path, body, tok string) int {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if tok != "" {
			r.Header.Set("Authorization", "Bearer "+tok)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	tok := "brand-new-token-made-by-the-frame-xxxxxxx1"
	body := `{"hw_id":"e4b0631be76c","name":"Γονείς","token":"` + tok + `"}`
	if c := call("POST", "/v1/enroll", body, ""); c != 202 {
		t.Fatalf("enroll new: %d", c)
	}
	if c := call("GET", "/v1/frame/goneis/state", "", tok); c != http.StatusUnauthorized {
		t.Fatalf("pending frame must not get state: %d", c)
	}
	if c := call("POST", "/v1/enroll", body, ""); c != 202 {
		t.Fatalf("enroll again while pending: %d", c)
	}
	// accept it in place of the existing "me"
	if err := db.Accept("goneis", "me"); err != nil {
		t.Fatal(err)
	}
	if c := call("POST", "/v1/enroll", body, ""); c != 200 {
		t.Fatalf("enroll after accept: %d", c)
	}
	if c := call("GET", "/v1/frame/me/state", "", tok); c != http.StatusNoContent {
		t.Fatalf("accepted frame state: %d", c)
	}
	if c := call("GET", "/v1/frame/me/state", "", "old-token-of-the-existing-frame-000000000"); c != http.StatusUnauthorized {
		t.Fatalf("old token must stop working: %d", c)
	}
	// same hardware, wiped settings, new token: pending again
	body2 := `{"hw_id":"e4b0631be76c","name":"x","token":"another-new-token-after-a-wipe-xxxxxxxxx2"}`
	if c := call("POST", "/v1/enroll", body2, ""); c != 202 {
		t.Fatalf("re-register: %d", c)
	}
	if c := call("GET", "/v1/frame/me/state", "", tok); c != http.StatusUnauthorized {
		t.Fatalf("re-registered frame is pending again: %d", c)
	}
}
