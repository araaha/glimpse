package app

import (
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/color"
)

// snapshotScreen renders the first rows of screen as text with SGR styles, for
// printing to the normal screen after the alternate screen is left (no-clear).
// Trailing blank cells and rows are dropped, so a short file leaves no padding.
func snapshotScreen(screen tcell.Screen, rows int) string {
	width, _ := screen.Size()
	depth := screen.Colors()
	lines := make([]string, 0, rows)
	for y := 0; y < rows; y++ {
		type cell struct {
			text  string
			style tcell.Style
		}
		var cells []cell
		for x := 0; x < width; {
			text, style, w := screen.Get(x, y)
			if text == "" {
				text = " "
			}
			// Hyperlinks are dropped: only SGR may reach the normal screen.
			cells = append(cells, cell{text, style.Url("").UrlId("")})
			x += max(1, w)
		}
		for len(cells) > 0 && cells[len(cells)-1].text == " " && !visibleOnSpace(cells[len(cells)-1].style) {
			cells = cells[:len(cells)-1]
		}
		var b strings.Builder
		var current tcell.Style
		for _, c := range cells {
			if c.style != current {
				b.WriteString(sgr(c.style, depth))
				current = c.style
			}
			b.WriteString(c.text)
		}
		if current != tcell.StyleDefault {
			b.WriteString("\x1b[0m")
		}
		lines = append(lines, b.String())
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

// visibleOnSpace reports whether a space drawn in style can be seen.
func visibleOnSpace(style tcell.Style) bool {
	return style.GetBackground() != color.Default || style.HasReverse() || style.HasUnderline() || style.HasStrikeThrough()
}

// sgr returns the escape sequence that sets exactly style, for a terminal with
// the given number of colors.
func sgr(style tcell.Style, colors int) string {
	params := []string{"0"}
	for _, attr := range []struct {
		on   bool
		code string
	}{{style.HasBold(), "1"}, {style.HasDim(), "2"}, {style.HasItalic(), "3"}, {style.HasUnderline(), "4"},
		{style.HasBlink(), "5"}, {style.HasReverse(), "7"}, {style.HasStrikeThrough(), "9"}} {
		if attr.on {
			params = append(params, attr.code)
		}
	}
	params = append(params, colorParams(style.GetForeground(), colors, 30, 90, 38)...)
	params = append(params, colorParams(style.GetBackground(), colors, 40, 100, 48)...)
	return "\x1b[" + strings.Join(params, ";") + "m"
}

// colorParams encodes c with the given base codes for the 8 normal colors, the
// 8 bright colors, and the extended-color introducer. RGB colors are matched
// to the nearest palette color when the terminal has fewer than 1<<24 colors:
// to the cube and gray ramp of the 256-color palette, or to the basic colors.
func colorParams(c color.Color, colors, normal, bright, extended int) []string {
	switch {
	case !c.Valid():
		return nil
	case c.IsRGB() && colors < 1<<24:
		return colorParams(color.Find(c, paletteFor(colors)), colors, normal, bright, extended)
	case c.IsRGB():
		r, g, b := c.RGB()
		return []string{fmt.Sprint(extended), "2", fmt.Sprint(r), fmt.Sprint(g), fmt.Sprint(b)}
	}
	index := int(c &^ color.IsValid)
	switch {
	case index < 8:
		return []string{fmt.Sprint(normal + index)}
	case index < 16:
		return []string{fmt.Sprint(bright + index - 8)}
	case index < 256:
		return []string{fmt.Sprint(extended), "5", fmt.Sprint(index)}
	}
	return nil
}

// paletteFor lists the colors an RGB color may be replaced by. The first 16
// are the terminal's own theme colors, so the 256-color palette leaves them out
// and the cube and gray ramp stand in for true color.
func paletteFor(colors int) []color.Color {
	first, last := 0, min(colors, 16)
	if colors >= 256 {
		first, last = 16, 256
	}
	palette := make([]color.Color, 0, last-first)
	for i := first; i < last; i++ {
		palette = append(palette, color.PaletteColor(i))
	}
	return palette
}
