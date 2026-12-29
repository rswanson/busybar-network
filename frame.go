package main

import (
	"fmt"
	"math"

	"github.com/lxdb/busylib-go"
)

const (
	// expiry is the time in seconds after which the bar removes the display if the app stops.
	expiry = 15
	// The script of the app uses the same priority. A higher value is free for short alerts of
	// other programs. A BUSY timer always has the display.
	priority = 60

	colorDown     = "#40C8FFFF"
	colorUp       = "#FFA030FF"
	colorGrey     = "#909090FF"
	colorBaseline = "#303030FF"

	// The graph is at the right of the 72x16 display. Each column is one new pair of rates
	// from the router, which gives them every 5 to 30 seconds.
	graphX        = 41
	graphWidth    = 31
	displayWidth  = 72
	displayHeight = 16
	// The black background hides the text of the script. It needs its own layer, because the bar
	// does not keep the order of the elements in one layer.
	backgroundLayer = 100
	layer           = 101
	// graphMinScale is the lowest rate in Mbps that can fill the graph, so that idle traffic stays low.
	graphMinScale = 1.0
)

// rates holds the WAN rates in Mbps.
type rates struct{ down, up float64 }

// formatRate returns the value and the unit that give up to three useful digits.
func formatRate(mbps float64) (value, unit string) {
	switch {
	case mbps < 0.9995:
		return fmt.Sprintf("%.0f", mbps*1000), "Kb"
	case mbps < 9.995:
		return fmt.Sprintf("%.2f", mbps), "Mb"
	case mbps < 99.95:
		return fmt.Sprintf("%.1f", mbps), "Mb"
	case mbps < 999.5:
		return fmt.Sprintf("%.0f", mbps), "Mb"
	default:
		return fmt.Sprintf("%.2f", mbps/1000), "Gb"
	}
}

func base(id string, x, y int, align busylib.DisplayAlign) busylib.BaseDisplayElement {
	timeout, layer := expiry, layer
	return busylib.BaseDisplayElement{
		ID: id, X: &x, Y: &y, Align: align, Timeout: &timeout, ZIndex: &layer, Display: busylib.DisplayFront,
	}
}

func box(id string, x, y, width, height int, color string) busylib.DisplayElement {
	noBorder := 0
	return busylib.RectangleElement{
		BaseDisplayElement: base(id, x, y, busylib.DisplayAlignTopLeft),
		Width:              width, Height: height,
		Fill: busylib.RectangleFillSolid, FillColors: []string{color}, BorderWidth: &noBorder,
	}
}

func text(id, value string, x, y int, align busylib.DisplayAlign, font busylib.Font, color string) busylib.DisplayElement {
	return busylib.TextElement{BaseDisplayElement: base(id, x, y, align), Text: value, Font: font, Color: color}
}

// arrow is 5x7 pixels. It is made of rectangles because the bar fonts are ASCII only.
func arrow(name string, y int, color string, up bool) []busylib.DisplayElement {
	tip, middle, wide, shaft := 6, 5, 4, 0
	if up {
		tip, middle, wide, shaft = 0, 1, 2, 3
	}
	return []busylib.DisplayElement{
		box(name+"-arrow-tip", 2, y+tip, 1, 1, color),
		box(name+"-arrow-middle", 1, y+middle, 3, 1, color),
		box(name+"-arrow-wide", 0, y+wide, 5, 1, color),
		box(name+"-arrow-shaft", 2, y+shaft, 1, 4, color),
	}
}

// graph returns one bar for each column, with the newest rate at the right. The highest
// rate in view has the full height. A nil rate is a gap.
//
// All columns are always sent, because the bar keeps an element until the same ID replaces it.
func graph(history []*rates) []busylib.DisplayElement {
	scale := graphMinScale
	for _, r := range history {
		if r != nil {
			scale = max(scale, r.down)
		}
	}
	elements := make([]busylib.DisplayElement, 0, graphWidth)
	for column := range graphWidth {
		height := 1
		if i := column - (graphWidth - len(history)); i >= 0 && history[i] != nil {
			height = max(1, int(math.Round(history[i].down/scale*displayHeight)))
		}
		color := colorDown
		if height == 1 {
			color = colorBaseline
		}
		elements = append(elements,
			box(fmt.Sprintf("graph-%d", column), graphX+column, displayHeight-height, 1, height, color))
	}
	return elements
}

// buildFrame returns the draw request for the front display. current is nil if there is no data.
func buildFrame(current *rates, history []*rates) busylib.DisplayElements {
	background := box("background", 0, 0, displayWidth, displayHeight, "#000000FF").(busylib.RectangleElement)
	z := backgroundLayer
	background.ZIndex = &z
	elements := append([]busylib.DisplayElement{background}, graph(history)...)
	row := func(name string, y int, color string, up bool) {
		value, unit := "--", "Mb"
		switch {
		case current == nil:
			color = colorGrey
		case up:
			value, unit = formatRate(current.up)
		default:
			value, unit = formatRate(current.down)
		}
		elements = append(elements, arrow(name, y, color, up)...)
		elements = append(elements,
			// The bar draws two blank rows above the text, so the text starts higher than its row.
			text(name+"-value", value, 29, y-2, busylib.DisplayAlignTopRight, busylib.FontNormal, color),
			text(name+"-unit", unit, 30, y, busylib.DisplayAlignTopLeft, busylib.FontSmall, colorGrey))
	}
	row("down", 0, colorDown, false)
	row("up", 8, colorUp, true)
	return busylib.DisplayElements{ApplicationName: appID, Priority: priority, Elements: elements}
}
