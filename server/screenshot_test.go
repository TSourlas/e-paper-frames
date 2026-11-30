package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// SHOT_OUT=dir SHOT_PICS=dir go test -run TestScreenshotPages : writes overview.html and
// pictures.html with sample data, for looking at the design in a browser.
func TestScreenshotPages(t *testing.T) {
	out, pics := os.Getenv("SHOT_OUT"), os.Getenv("SHOT_PICS")
	if out == "" {
		t.Skip("set SHOT_OUT")
	}
	css, _ := filepath.Abs("static/app.css")
	pic := func(n string) string { return "file://" + filepath.Join(pics, n+".png") }
	write := func(name, tpl string, p page) {
		var b bytes.Buffer
		if err := tmpl.ExecuteTemplate(&b, tpl, p); err != nil {
			t.Fatal(err)
		}
		html := b.String()
		html = regexp.MustCompile(`/static/`).ReplaceAllString(html, "file://"+filepath.Dir(css)+"/")
		html = regexp.MustCompile(`/render/([a-z]+)\.png`).ReplaceAllStringFunc(html, func(m string) string {
			return pic(regexp.MustCompile(`/render/([a-z]+)\.png`).FindStringSubmatch(m)[1])
		})
		html = regexp.MustCompile(`/items/([a-z]+)/preview\.png`).ReplaceAllStringFunc(html, func(m string) string {
			return pic(regexp.MustCompile(`/items/([a-z]+)/preview\.png`).FindStringSubmatch(m)[1])
		})
		os.WriteFile(filepath.Join(out, name), []byte(html), 0o644)
	}
	cards := []OverviewCard{
		{ID: "me", Name: "Me", Shown: "amsterdam", Pct: 72, HasBattery: true, RSSI: -59, Signal: "good", Status: "asleep · next 21:00"},
		{ID: "parents", Name: "Γονείς", Shown: "birthday", Pct: 14, HasBattery: true, RSSI: -71, Signal: "weak", Status: "asleep · next 21:00", Problems: []string{"charge me"}},
		{ID: "brother", Name: "Αδερφός", Shown: "dinner", Pct: 96, HasBattery: true, Charging: true, RSSI: -52, Signal: "excellent", Status: "online"},
	}
	write("overview.html", "overview", page{"Page": "Overview", "Cards": cards, "Today": "amsterdam", "Next": "birthday", "NextAt": "02:55"})
	type pc struct {
		RotationDay
		When        string
		First, Last bool
	}
	names := []string{"amsterdam", "birthday", "dinner", "family", "selfie", "wall"}
	whens := []string{"today", "tomorrow", "Mon 23 Nov", "Tue 24 Nov", "Wed 25 Nov", "Thu 26 Nov"}
	var list []struct {
		Item               string
		Name, When         string
		Today, First, Last bool
	}
	for i, n := range names {
		list = append(list, struct {
			Item               string
			Name, When         string
			Today, First, Last bool
		}{n, n, whens[i], i == 0, i == 0, i == len(names)-1})
	}
	write("pictures.html", "pictures", page{"Page": "Pictures", "List": list, "ChangeAt": "02:55", "Targets": []struct{ ID, Name string }{{"me", "me"}, {"parents", "Γονείς"}, {"brother", "brother"}}, "TodayName": "amsterdam", "Instead": []struct {
		ID          int64
		Name, Where string
	}{{6, "tower_bridge", "all frames"}, {7, "dinner", "brother"}}})
	_ = time.Now
}

func TestScreenshotCrop(t *testing.T) {
	out, photo := os.Getenv("SHOT_OUT"), os.Getenv("SHOT_PHOTO")
	if out == "" || photo == "" {
		t.Skip("set SHOT_OUT and SHOT_PHOTO")
	}
	css, _ := filepath.Abs("static/app.css")
	var b bytes.Buffer
	p := ImageParams{FocusX: 0.5, FocusY: 0.45, Zoom: 1, Fit: "fit"}
	p.defaults()
	if err := tmpl.ExecuteTemplate(&b, "crop", page{"Page": "Pictures", "Item": &Item{ID: 7, Name: "birthday", Kind: "image"}, "Img": p}); err != nil {
		t.Fatal(err)
	}
	html := strings.ReplaceAll(b.String(), "/static/", "file://"+filepath.Dir(css)+"/")
	html = strings.ReplaceAll(html, "/items/7/photo.jpg", "file://"+photo)
	os.WriteFile(filepath.Join(out, "crop.html"), []byte(html), 0o644)
}
