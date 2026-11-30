package main

import (
	"fmt"
	"html/template"
)

// Small inline icons for the overview: a battery that fills with its charge and four signal
// bars. Drawn in currentColor so they follow the text colour.

func batteryIcon(pct int, charging bool) template.HTML {
	w := 16 * float64(max(0, min(100, pct))) / 100
	fill := "currentColor"
	if pct < 20 && !charging {
		fill = "var(--bad)"
	}
	bolt := ""
	if charging {
		bolt = `<path d="M11 1.5 7.5 6.5h3L9 10.5l4-5.2h-3z" fill="var(--bg)" stroke="var(--bg)" stroke-width=".4"/>`
	}
	return template.HTML(fmt.Sprintf(`<svg class="ico" viewBox="0 0 24 12" width="24" height="12" aria-hidden="true">`+
		`<rect x=".5" y=".5" width="20" height="11" rx="2.5" fill="none" stroke="currentColor" opacity=".55"/>`+
		`<rect x="21.5" y="4" width="1.8" height="4" rx=".8" fill="currentColor" opacity=".55"/>`+
		`<rect x="2.5" y="2.5" width="%.1f" height="7" rx="1.2" fill="%s"/>%s</svg>`, w, fill, bolt))
}

func signalIcon(rssi int) template.HTML {
	n := 0
	switch {
	case rssi == 0:
		n = 0
	case rssi > -60:
		n = 4
	case rssi > -70:
		n = 3
	case rssi > -80:
		n = 2
	default:
		n = 1
	}
	out := `<svg class="ico" viewBox="0 0 16 12" width="16" height="12" aria-hidden="true">`
	for i := 0; i < 4; i++ {
		h := 3 + i*3
		op := "1"
		if i >= n {
			op = ".22"
		}
		out += fmt.Sprintf(`<rect x="%d" y="%d" width="2.6" height="%d" rx=".8" fill="currentColor" opacity="%s"/>`, i*4, 12-h, h, op)
	}
	return template.HTML(out + `</svg>`)
}
