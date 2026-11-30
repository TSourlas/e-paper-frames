package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime"
	"mime/multipart"
	"net/mail"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The low-battery email: text and HTML, the HTML in the frame's colours with the picture the
// frame shows attached inline.
func TestLowBatteryEmail(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 1, 10, 0, 0, 0, loc)}
	s, _, tok := newTestServer(t, clock)
	// the frame shows a picture: put a render in the cache under its hash
	hash := "0123456789abcdef01234567"
	img := image.NewRGBA(image.Rect(0, 0, 800, 480))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	img.Set(10, 10, color.RGBA{255, 0, 0, 255})
	var pb bytes.Buffer
	png.Encode(&pb, img)
	os.MkdirAll(filepath.Dir(s.r.cachePath(hash, ".png")), 0o755)
	os.WriteFile(s.r.cachePath(hash, ".png"), pb.Bytes(), 0o644)
	checkin(t, s, tok, `{"power":"battery","battery_mv":3700,"battery_pct":15}`)
	s.mu.Lock()
	s.status("parents").ShownHash = hash
	s.mu.Unlock()

	e := s.composeEmail("low-battery", "parents", "«Γονείς»: η μπαταρία είναι 15%", "Η κορνίζα «Γονείς» έχει 15% μπαταρία.\nΣύνδεσέ τη με ένα καλώδιο USB-C.\n")
	if e.HTML == "" || len(e.Inline) != 1 {
		t.Fatalf("html %d bytes, %d inline parts", len(e.HTML), len(e.Inline))
	}
	for _, want := range []string{"#6f5034", "cid:picture", "Γονείς", "15%", "#a8322a", "Σύνδεσέ τη", `lang="el"`} {
		if !strings.Contains(e.HTML, want) {
			t.Errorf("HTML lacks %q", want)
		}
	}
	if !strings.Contains(e.Text, "USB-C") || !strings.Contains(e.Text, "-- \n") {
		t.Errorf("text: %q", e.Text)
	}

	// the MIME message: alternative(text, related(html, jpeg))
	raw := Mailer{From: "Frames <e-frames@example.com>"}.message([]string{"a@example.com"}, nil, e)
	for _, line := range strings.Split(string(raw), "\r\n") {
		if len(line) > 998 {
			t.Fatalf("line of %d characters", len(line))
		}
	}
	msg, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if subj, _ := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject")); subj != e.Subject {
		t.Errorf("subject %q", subj)
	}
	mt, params, _ := mime.ParseMediaType(msg.Header.Get("Content-Type"))
	if mt != "multipart/alternative" {
		t.Fatalf("top type %s", mt)
	}
	mr := multipart.NewReader(msg.Body, params["boundary"])
	text, _ := mr.NextPart()
	tb, _ := io.ReadAll(text) // the reader decodes quoted-printable itself
	if !strings.Contains(string(tb), "USB-C") {
		t.Errorf("text part: %q", tb)
	}
	rel, _ := mr.NextPart()
	rt, rp, _ := mime.ParseMediaType(rel.Header.Get("Content-Type"))
	if rt != "multipart/related" {
		t.Fatalf("second part %s", rt)
	}
	rr := multipart.NewReader(rel, rp["boundary"])
	html, _ := rr.NextPart()
	hb, _ := io.ReadAll(html)
	if strings.ReplaceAll(string(hb), "\r\n", "\n") != e.HTML {
		t.Error("HTML part does not decode back to the HTML")
	}
	pic, _ := rr.NextPart()
	if pic.Header.Get("Content-ID") != "<picture>" {
		t.Errorf("content id %q", pic.Header.Get("Content-ID"))
	}
	pd, _ := io.ReadAll(pic) // multipart.Reader decodes quoted-printable only; base64 is ours to decode
	dec, err := jpeg.Decode(newB64Reader(pd))
	if err != nil || dec.Bounds().Dx() != 640 {
		t.Fatalf("picture: %v", err)
	}
}

func newB64Reader(b []byte) io.Reader {
	return strings.NewReader(mustB64(string(b)))
}

func mustB64(s string) string {
	d, _ := base64Std.DecodeString(strings.NewReplacer("\r", "", "\n", "").Replace(s))
	return string(d)
}

var base64Std = base64.StdEncoding

// SHOT_OUT=dir SHOT_PIC=x.png go test -run TestEmailShots : the three emails as HTML files to look at.
func TestEmailShots(t *testing.T) {
	out, pic := os.Getenv("SHOT_OUT"), os.Getenv("SHOT_PIC")
	if out == "" || pic == "" {
		t.Skip("set SHOT_OUT and SHOT_PIC")
	}
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 11, 24, 18, 5, 0, 0, loc)}
	s, db, tok := newTestServer(t, clock)
	db.SetAlert("parents", Alert{WelcomedAt: 1})
	hash := "0123456789abcdef01234567"
	data, _ := os.ReadFile(pic)
	os.MkdirAll(filepath.Dir(s.r.cachePath(hash, ".png")), 0o755)
	os.WriteFile(s.r.cachePath(hash, ".png"), data, 0o644)
	checkin(t, s, tok, `{"power":"battery","battery_mv":3700,"battery_pct":16}`)
	s.mu.Lock()
	s.status("parents").ShownHash = hash
	st := *s.status("parents")
	s.mu.Unlock()
	f := &Frame{ID: "parents", Name: "Γονείς", Channel: "main"}
	jpg := filepath.Join(out, "email_pic.jpg")
	write := func(name, kind, subject, body string) {
		e := s.composeEmail(kind, "parents", subject, body)
		if len(e.Inline) > 0 {
			os.WriteFile(jpg, e.Inline[0].Data, 0o644)
		}
		os.WriteFile(filepath.Join(out, name), []byte(strings.ReplaceAll(e.HTML, "cid:picture", "file://"+jpg)), 0o644)
	}
	subj, body := s.welcomeText(f)
	write("email_welcome.html", "welcome", subj, body)
	subj, body = s.lowBatteryText(f, 16)
	write("email_low.html", "low-battery", subj, body)
	st.LastSeen = clock.t.Add(-25 * time.Hour).Unix()
	subj, body = s.offlineText(f, st)
	write("email_offline.html", "offline", subj, body)
}
