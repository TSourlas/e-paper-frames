package main

// Email: a plain-text body plus an HTML version in the frames' look (templates/email.html):
// the picture a frame shows inside its Cocoa Brown bezel, its name and battery, then the
// message. Clients that do not show HTML get the text.

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	_ "image/png"
	"log/slog"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"os"
	"strings"
	"time"

	"golang.org/x/image/draw"
)

type Email struct {
	Subject, Text, HTML string
	Inline              []InlinePart
}

type InlinePart struct {
	CID, ContentType string
	Data             []byte
}

type mailView struct {
	Lang, Brand, Title, Preheader, When string
	Paras                               []string
	Picture                             bool
	PictureAlt                          string
	FrameName, Shows                    string
	HasBattery, Low                     bool
	Pct, MeterPx                        int
	Footer                              string
}

// composeEmail turns a notification into an Email. frame may be "" (then, for the test email,
// the first frame with a picture stands in as an example).
func (s *Server) composeEmail(kind, frame, subject, body string) Email {
	e := Email{Subject: subject, Text: body}
	lang := "en"
	switch kind { // the owners' emails are in Greek
	case "welcome", "low-battery", "low-battery-reminder", "offline", "charged", "test":
		lang = "el"
	}
	v := mailView{Lang: lang, Title: strings.TrimPrefix(subject, "[sample] "), Brand: "Frames"}
	for _, l := range strings.Split(body, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			v.Paras = append(v.Paras, l)
		}
	}
	if len(v.Paras) > 0 {
		v.Preheader = v.Paras[0]
	}
	now := s.now().In(s.loc)
	if lang == "el" {
		v.When = now.Format("2/1, 15:04")
		v.Footer = "Στάλθηκε αυτόματα από τις κορνίζες. Οι απαντήσεις σε αυτή τη διεύθυνση δεν διαβάζονται."
		v.Brand = "Κορνίζες"
	} else {
		v.When = now.Format("Mon 2 Jan, 15:04")
		v.Footer = "Sent automatically by the frames. Replies to this address are not read."
	}
	e.Text = strings.TrimRight(body, "\n") + "\n\n-- \n" + v.Footer + "\n"

	// the frame: its name, battery and the picture on it
	if frames, err := s.db.Frames(); err == nil {
		for i := range frames {
			f := &frames[i]
			if f.Status != "active" || (frame != "" && f.ID != frame) {
				continue
			}
			s.mu.Lock()
			st := *s.status(f.ID)
			s.mu.Unlock()
			if frame == "" && st.ShownHash == "" {
				continue // the test email: look for a frame with something to show
			}
			v.FrameName = f.Name
			if st.BatteryMV > 0 {
				v.HasBattery, v.Pct, v.Low = true, st.BatteryPct, st.BatteryPct < lowBelow
				v.MeterPx = max(2, min(40, st.BatteryPct*40/100))
			}
			hash := st.ShownHash
			if hash == "" { // a new frame: the picture it is about to show
				hash, _, _ = s.Intended(f)
			}
			if hash != "" {
				st.ShownHash = hash
				if _, item, ok := s.db.RenderSHA(st.ShownHash); ok && item > 0 {
					if lang == "el" {
						v.Shows = "Δείχνει: " + s.itemName(item)
					} else {
						v.Shows = "Showing " + s.itemName(item)
					}
				}
				if jpg, err := emailPicture(s.r.cachePath(st.ShownHash, ".png")); err == nil {
					e.Inline = append(e.Inline, InlinePart{CID: "picture", ContentType: "image/jpeg", Data: jpg})
					v.Picture, v.PictureAlt = true, "The picture on "+f.Name
				}
			}
			break
		}
	}
	var b bytes.Buffer
	if err := tmpl.ExecuteTemplate(&b, "email", v); err != nil {
		slog.Error("email template", "err", err)
		e.Inline = nil
		return e // text only
	}
	e.HTML = b.String()
	return e
}

// emailPicture: the panel's dithered render, smoothed down to 640 px wide as a JPEG (the
// dither dots average back into the colours the frame shows from a step away).
func emailPicture(pngPath string) ([]byte, error) {
	f, err := os.Open(pngPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	src, _, err := image.Decode(f)
	if err != nil {
		return nil, err
	}
	dst := image.NewRGBA(image.Rect(0, 0, 640, 384))
	draw.CatmullRom.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	var out bytes.Buffer
	err = jpeg.Encode(&out, dst, &jpeg.Options{Quality: 84})
	return out.Bytes(), err
}

// message builds the MIME message: text only, or multipart/alternative with the text and the
// HTML (multipart/related when it carries inline images).
func (m Mailer) message(to, cc []string, e Email) []byte {
	id := make([]byte, 8)
	randRead(id)
	domain := "frames"
	if i := strings.LastIndex(m.From, "@"); i >= 0 {
		domain = strings.Trim(m.From[i+1:], "> ")
	}
	var b bytes.Buffer
	fmt.Fprintf(&b, "From: %s\r\nTo: %s\r\n", m.From, strings.Join(to, ", "))
	if len(cc) > 0 {
		fmt.Fprintf(&b, "Cc: %s\r\n", strings.Join(cc, ", "))
	}
	fmt.Fprintf(&b, "Subject: %s\r\nDate: %s\r\nMessage-ID: <%x@%s>\r\nMIME-Version: 1.0\r\n",
		mime.QEncoding.Encode("utf-8", e.Subject), time.Now().Format(time.RFC1123Z), id, domain)
	if e.HTML == "" {
		b.WriteString("Content-Type: text/plain; charset=utf-8\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n")
		b.Write(qp(e.Text))
		return b.Bytes()
	}
	alt := multipart.NewWriter(&b)
	fmt.Fprintf(&b, "Content-Type: multipart/alternative; boundary=%q\r\n\r\n", alt.Boundary())
	writePart(alt, "text/plain; charset=utf-8", "quoted-printable", nil, qp(e.Text))
	if len(e.Inline) == 0 {
		writePart(alt, "text/html; charset=utf-8", "quoted-printable", nil, qp(e.HTML))
	} else {
		var rb bytes.Buffer
		rel := multipart.NewWriter(&rb)
		writePart(rel, "text/html; charset=utf-8", "quoted-printable", nil, qp(e.HTML))
		for _, p := range e.Inline {
			writePart(rel, p.ContentType, "base64", map[string]string{
				"Content-ID":          "<" + p.CID + ">",
				"Content-Disposition": `inline; filename="` + p.CID + `.jpg"`,
			}, b64(p.Data))
		}
		rel.Close()
		writePart(alt, fmt.Sprintf("multipart/related; boundary=%q", rel.Boundary()), "", nil, rb.Bytes())
	}
	alt.Close()
	return b.Bytes()
}

func writePart(w *multipart.Writer, ctype, enc string, extra map[string]string, body []byte) {
	h := textproto.MIMEHeader{"Content-Type": {ctype}}
	if enc != "" {
		h.Set("Content-Transfer-Encoding", enc)
	}
	for k, v := range extra {
		h.Set(k, v)
	}
	pw, _ := w.CreatePart(h)
	pw.Write(body)
}

func qp(s string) []byte {
	var b bytes.Buffer
	w := quotedprintable.NewWriter(&b)
	w.Write([]byte(strings.ReplaceAll(s, "\r\n", "\n")))
	w.Close()
	return b.Bytes()
}

// b64 wraps base64 at 76 characters, as MIME wants.
func b64(data []byte) []byte {
	enc := base64.StdEncoding.EncodeToString(data)
	var b bytes.Buffer
	for len(enc) > 76 {
		b.WriteString(enc[:76] + "\r\n")
		enc = enc[76:]
	}
	b.WriteString(enc + "\r\n")
	return b.Bytes()
}
