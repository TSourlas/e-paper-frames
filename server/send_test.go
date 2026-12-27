package main

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// adminDo sends an admin request with a valid session.
func adminDo(t *testing.T, s *Server, method, path, contentType string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	s.cfg.SessionKey = strings.Repeat("k", 40)
	r := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	r.AddCookie(&http.Cookie{Name: sessionCookie, Value: s.sign(time.Now().Add(time.Hour).Unix())})
	w := httptest.NewRecorder()
	s.AdminHandler().ServeHTTP(w, r)
	return w
}

func form(t *testing.T, s *Server, path, body string) *httptest.ResponseRecorder {
	return adminDo(t, s, "POST", path, "application/x-www-form-urlencoded", []byte(body))
}

func rotationItems(s *Server) []int64 {
	var out []int64
	for _, d := range s.upcoming(mustChannel(s, "main")) {
		out = append(out, d.Item)
	}
	return out
}

func sameIDs(a []int64, b ...int64) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Words sent now show on the frames until the next change and stay out of the rotation.
func TestSendText(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 27, 10, 0, 0, 0, loc)}
	s, db, _ := newTestServer(t, clock)
	db.AddItem(&Item{Kind: "text", Name: "a", Params: []byte(`{}`)})
	s.saveRotation("main", []Slide{{Item: 1}})
	w := form(t, s, "/send/text", "body=Καλημέρα!&from=Θανάσης&size=l&to=")
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "Sent+to+all+frames") {
		t.Fatalf("send: %d %s", w.Code, w.Header().Get("Location"))
	}
	ch, _ := db.Channel("main")
	res, _ := s.resolveFor(ch, "parents", s.now())
	it, _ := db.Item(res.Item)
	if it == nil || it.Kind != "text" || it.Name != "Καλημέρα!" || !strings.Contains(string(it.Params), `"size":"l"`) {
		t.Fatalf("shown: %+v", it)
	}
	if !sameIDs(rotationItems(s), 1) {
		t.Fatalf("the rotation changed: %v", rotationItems(s))
	}
	clock.t = time.Date(2026, 12, 28, 3, 0, 0, 0, loc) // after the 02:55 change
	if res, _ := s.resolveFor(ch, "parents", s.now()); res.Item != 1 {
		t.Fatalf("next day: %d, want the rotation's 1", res.Item)
	}
	if w := form(t, s, "/send/text", "body=+&to="); !strings.Contains(w.Header().Get("Location"), "err=") {
		t.Fatal("empty words should be refused")
	}
	if w := form(t, s, "/send/text", "body=hi&to=nobody"); !strings.Contains(w.Header().Get("Location"), "no+such+frame") {
		t.Fatalf("unknown frame: %s", w.Header().Get("Location"))
	}
	if w := form(t, s, "/send/text/preview", "body=hi"); w.Code != 200 || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("preview: %d", w.Code)
	}
}

// A photo sent now opens in the crop editor in send mode, and is not added to the rotation.
func TestSendPhoto(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 27, 10, 0, 0, 0, loc)}
	s, db, _ := newTestServer(t, clock)
	img := image.NewRGBA(image.Rect(0, 0, 300, 200))
	for i := range img.Pix {
		img.Pix[i] = 200
	}
	img.Set(5, 5, color.Black)
	var jb bytes.Buffer
	jpeg.Encode(&jb, img, nil)
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", "beach.jpg")
	fw.Write(jb.Bytes())
	mw.WriteField("to", "parents")
	mw.Close()
	w := adminDo(t, s, "POST", "/send/photo", mw.FormDataContentType(), body.Bytes())
	loc1 := w.Header().Get("Location")
	if w.Code != http.StatusSeeOther || loc1 != "/items/1?send=1&to=parents" {
		t.Fatalf("send photo: %d %s", w.Code, loc1)
	}
	if len(rotationItems(s)) != 0 {
		t.Fatal("a one-off must not join the rotation")
	}
	page := adminDo(t, s, "GET", loc1, "", nil).Body.String()
	for _, want := range []string{"Send beach", `id="send"`, `value="parents" selected`, "/pictures/1/show"} {
		if !strings.Contains(page, want) {
			t.Errorf("send page: missing %q", want)
		}
	}
	if !strings.Contains(page, "Colour and name") || strings.Contains(page, "Delete the picture") {
		t.Error("send page: colour settings yes, delete no (Discard does that)")
	}
	// saving colour keeps the editor in send mode, for the same frame
	if w := form(t, s, "/items/1/update", "send=1&to=parents&name=beach&saturation=1.3&contrast=1&brightness=0&dither=atkinson"); !strings.HasPrefix(w.Header().Get("Location"), "/items/1?") ||
		!strings.Contains(w.Header().Get("Location"), "send=1") || !strings.Contains(w.Header().Get("Location"), "to=parents") {
		t.Fatalf("settings in send mode: %s", w.Header().Get("Location"))
	}
	w = form(t, s, "/pictures/1/show", "to=parents")
	ch, _ := db.Channel("main")
	if res, _ := s.resolveFor(ch, "parents", s.now()); res.Item != 1 {
		t.Fatalf("not shown on parents: %d (%s)", res.Item, w.Header().Get("Location"))
	}
	// discarding goes back to Pictures
	if w := form(t, s, "/items/1/delete", "back=/pictures"); !strings.HasPrefix(w.Header().Get("Location"), "/pictures?ok=Discarded") {
		t.Fatalf("discard: %s", w.Header().Get("Location"))
	}
}

// Dragging the rotation into a new order keeps today's picture and runs the rest in that order.
func TestPictureOrder(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	clock := &fakeClock{time.Date(2026, 12, 27, 10, 0, 0, 0, loc)}
	s, db, _ := newTestServer(t, clock)
	for _, n := range []string{"a", "b", "c", "d"} {
		db.AddItem(&Item{Kind: "text", Name: n, Params: []byte(`{}`)})
	}
	s.saveRotation("main", []Slide{{Item: 1}, {Item: 2}, {Item: 3}, {Item: 4}})
	clock.t = time.Date(2026, 12, 28, 10, 0, 0, 0, loc) // today is 2
	if !sameIDs(rotationItems(s), 2, 3, 4, 1) {
		t.Fatalf("start: %v", rotationItems(s))
	}
	if w := form(t, s, "/pictures/order", "ids=2,1,4,3"); w.Code != 200 || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("order: %d %s", w.Code, w.Body.String())
	}
	if !sameIDs(rotationItems(s), 2, 1, 4, 3) {
		t.Fatalf("after: %v", rotationItems(s))
	}
	clock.t = time.Date(2026, 12, 29, 10, 0, 0, 0, loc)
	if !sameIDs(rotationItems(s), 1, 4, 3, 2) {
		t.Fatalf("next day: %v", rotationItems(s))
	}
	// a list that no longer matches the rotation is refused, and changes nothing
	for _, bad := range []string{"1,4,3", "1,4,3,2,2", "1,4,3,9", "x"} {
		if w := form(t, s, "/pictures/order", "ids="+bad); w.Code != http.StatusConflict {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if !sameIDs(rotationItems(s), 1, 4, 3, 2) {
		t.Fatalf("changed by a refused order: %v", rotationItems(s))
	}
	// "Show it next"
	form(t, s, "/pictures/2/next", "")
	if !sameIDs(rotationItems(s), 1, 2, 4, 3) {
		t.Fatalf("show next: %v", rotationItems(s))
	}
	page := adminDo(t, s, "GET", "/pictures", "", nil).Body.String()
	for _, want := range []string{`["tomorrow","Thu 31 Dec","Fri 1 Jan"]`, "until tomorrow at 02:55", `data-id="2"`} {
		if !strings.Contains(page, want) {
			t.Errorf("page: missing %q", want)
		}
	}
}

func TestDayLabels(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Athens")
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, loc)
	at := func(d, h int) time.Time { return time.Date(2026, 12, d, h, 55, 0, 0, loc) }
	for _, c := range []struct {
		at   time.Time
		want string
	}{{time.Time{}, "today"}, {at(27, 2), "later today"}, {at(28, 2), "tomorrow"}, {at(29, 2), "Tue 29 Dec"}} {
		if got := dayLabel(now, c.at); got != c.want {
			t.Errorf("%v: %q, want %q", c.at, got, c.want)
		}
	}
	if got := changeLabel(now, 2*60+55); got != "02:55 today" {
		t.Errorf("before the change: %q", got)
	}
	if got := changeLabel(now.Add(3*time.Hour), 2*60+55); got != "tomorrow at 02:55" {
		t.Errorf("after the change: %q", got)
	}
}
