package main

// Send now: a one-off photo or a few words for all frames or one, until the next daily change.
// Unlike "Add pictures" it is not added to the rotation; it stays in the library (More).

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// POST /send/photo: file, to. The photo is kept out of the rotation and opens in the crop
// editor, which sends it.
func (s *Server) postSendPhoto(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		back(w, r, "/pictures", "", fmt.Errorf("upload: %w", err))
		return
	}
	files := r.MultipartForm.File["file"]
	if len(files) == 0 {
		back(w, r, "/pictures", "", errors.New("choose a photo"))
		return
	}
	fh := files[0] // one at a time: each one-off replaces the last
	if fh.Size > 30<<20 {
		back(w, r, "/pictures", "", fmt.Errorf("%s is over 30 MB", fh.Filename))
		return
	}
	f, err := fh.Open()
	if err != nil {
		back(w, r, "/pictures", "", err)
		return
	}
	data, err := io.ReadAll(io.LimitReader(f, 30<<20))
	f.Close()
	if err != nil {
		back(w, r, "/pictures", "", err)
		return
	}
	id, err := s.addImage(fh.Filename, data)
	if err != nil {
		back(w, r, "/pictures", "", fmt.Errorf("%s: %w", fh.Filename, err))
		return
	}
	q := url.Values{"send": {"1"}, "to": {r.FormValue("to")}}
	http.Redirect(w, r, fmt.Sprintf("/items/%d?%s", id, q.Encode()), http.StatusSeeOther)
}

// POST /send/text: body, from, to. Written, saved as a message and shown at once.
func (s *Server) postSendText(w http.ResponseWriter, r *http.Request) {
	p := sendTextParams(s, r)
	if p.Body == "" {
		back(w, r, "/pictures", "", errors.New("write a few words first"))
		return
	}
	name := strings.Join(strings.Fields(p.Body), " ")
	if len([]rune(name)) > 40 {
		name = string([]rune(name)[:40]) + "…"
	}
	params, _ := json.Marshal(p)
	it := &Item{Kind: "text", Name: name, Params: params}
	if err := s.db.AddItem(it); err != nil {
		back(w, r, "/pictures", "", err)
		return
	}
	where, err := s.showNow(it.ID, r.FormValue("to"))
	if err != nil {
		back(w, r, "/pictures", "", err)
		return
	}
	back(w, r, "/pictures", fmt.Sprintf("Sent to %s, until %s. Frames on battery pick it up at their next check-in.",
		where, changeLabel(s.now(), s.db.RotationMinute("main"))), nil)
}

// sendTextParams: the Send now form's few fields; the rest as a message on white paper.
func sendTextParams(s *Server, r *http.Request) TextParams {
	size := r.FormValue("size")
	if size != "s" && size != "l" {
		size = "m"
	}
	return TextParams{Body: strings.TrimSpace(r.FormValue("body")), From: strings.TrimSpace(r.FormValue("from")),
		Size: size, Background: "white", ShowDate: true, Date: todayLabel(s.now()), Align: "center"}
}

// POST /send/text/preview: the message as the panel will draw it.
func (s *Server) postSendTextPreview(w http.ResponseWriter, r *http.Request) {
	params, _ := json.Marshal(sendTextParams(s, r))
	png, err := s.r.PreviewPNG(&Item{Kind: "text", Params: params})
	if err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Write(png)
}
