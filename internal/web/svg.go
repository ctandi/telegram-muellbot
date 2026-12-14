package web

import (
	"fmt"
	"html"
	"html/template"
	"strings"
)

// bar is one column of a chart.
type bar struct {
	Label string // shown on hover and under some bars
	Value int
	Tick  string // short text under the bar, "" = none
}

// barsSVG draws a bar chart as inline SVG, so the page needs no JavaScript and no chart
// library. Colours come from the style sheet (class names), because the page's
// Content-Security-Policy forbids inline styles. Hovering a bar shows "label: value".
func barsSVG(bars []bar, unit string) template.HTML {
	const (
		w, h    = 600, 90 // viewBox size; the page scales it to the width
		top     = 8
		bottom  = 16 // room for the tick labels
		plotH   = h - top - bottom
		minBarW = 2
	)
	max := 0
	for _, b := range bars {
		if b.Value > max {
			max = b.Value
		}
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, `<svg class="chart" viewBox="0 0 %d %d" role="img" preserveAspectRatio="none">`, w, h)
	fmt.Fprintf(&sb, `<line class="axis" x1="0" y1="%d" x2="%d" y2="%d"/>`, top+plotH, w, top+plotH)
	if len(bars) > 0 {
		slot := float64(w) / float64(len(bars))
		bw := slot * 0.7
		if bw < minBarW {
			bw = minBarW
		}
		for i, b := range bars {
			x := float64(i)*slot + (slot-bw)/2
			bh := 0.0
			if max > 0 {
				bh = float64(plotH) * float64(b.Value) / float64(max)
			}
			if b.Value > 0 && bh < 1 {
				bh = 1
			}
			// html.EscapeString: labels are ours, but this keeps the function safe on its own.
			fmt.Fprintf(&sb, `<rect class="bar" x="%.1f" y="%.1f" width="%.1f" height="%.1f"><title>%s: %d%s</title></rect>`,
				x, float64(top+plotH)-bh, bw, bh, html.EscapeString(b.Label), b.Value, html.EscapeString(unit))
			if b.Tick != "" {
				fmt.Fprintf(&sb, `<text class="tick" x="%.1f" y="%d" text-anchor="middle">%s</text>`, x+bw/2, h-3, html.EscapeString(b.Tick))
			}
		}
	}
	if max > 0 {
		fmt.Fprintf(&sb, `<text class="tick" x="2" y="%d">%d</text>`, top+6, max)
	}
	sb.WriteString(`</svg>`)
	return template.HTML(sb.String())
}
