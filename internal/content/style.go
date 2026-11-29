// Package content decodes a bounded, safe subset of terminal-styled input.
// Decoded text never contains executable terminal control sequences.
package content

import (
	"strconv"
	"strings"
)

// Style packs foreground/background colors plus attributes into a fixed-size index
// record. Zero is the terminal default, not black.
type Style uint64

// Color stores RGB+1 or a tagged terminal palette index; zero is terminal default.
// Underline colors are independent of text colors and stored separately from Style.
// The upper 32 bits carry the active hyperlink (see LinkID), so the underline
// color word is the one place that records it wherever styles are saved.
type Color uint64

const indexedColorBase Color = 0x1000001

// Index reports a terminal palette entry, whose appearance is theme-dependent.
func (c Color) Index() (int, bool) {
	c &= colorWord
	return int(c - indexedColorBase), c >= indexedColorBase
}

// RGB returns the explicit RGB value, or the conventional palette approximation.
// Renderers must check Index first to preserve terminal-theme colors.
func (c Color) RGB() (uint32, bool) {
	if index, ok := c.Index(); ok {
		return palette(index), true
	}
	c &= colorWord
	return uint32(c) - 1, c != 0
}

func indexedColor(index int) Color { return indexedColorBase + Color(index) }

const (
	Bold Style = 1 << (50 + iota)
	Dim
	Italic
	Underline
	Reverse
	Strike
)
const colorMask Style = (1 << 25) - 1

// UnderlineShape selects how an underline is drawn, from SGR 4:2 to 4:5.
// Zero is a single line, so 4 and 4:1 store the same style.
type UnderlineShape uint8

const (
	UnderlineSingle UnderlineShape = iota
	_
	UnderlineDouble
	UnderlineCurly
	UnderlineDotted
	UnderlineDashed
)

const shapeShift = 56
const shapeMask Style = 7 << shapeShift

// UnderlineShape is meaningful only while Underline is set.
func (s Style) UnderlineShape() UnderlineShape { return UnderlineShape(s & shapeMask >> shapeShift) }

func (s Style) underline(shape UnderlineShape) Style {
	if shape == 1 {
		shape = UnderlineSingle
	}
	return s&^shapeMask | Underline | Style(shape)<<shapeShift
}

func (s Style) Foreground() (uint32, bool) {
	return s.ForegroundColor().RGB()
}
func (s Style) Background() (uint32, bool) {
	return s.BackgroundColor().RGB()
}
func (s Style) ForegroundColor() Color { return Color(s & colorMask) }
func (s Style) BackgroundColor() Color { return Color((s >> 25) & colorMask) }

func (s Style) color(value Color, background bool) Style {
	shift := uint(0)
	if background {
		shift = 25
	}
	return s & ^(colorMask<<shift) | Style(value)<<shift
}

func palette(index int) uint32 {
	colors := [...]uint32{0x000000, 0x800000, 0x008000, 0x808000, 0x000080, 0x800080, 0x008080, 0xc0c0c0, 0x808080, 0xff0000, 0x00ff00, 0xffff00, 0x0000ff, 0xff00ff, 0x00ffff, 0xffffff}
	if index < 16 {
		return colors[index]
	}
	if index >= 232 {
		v := uint32(8 + 10*(index-232))
		return v<<16 | v<<8 | v
	}
	index -= 16
	level := func(n int) uint32 {
		if n == 0 {
			return 0
		}
		return uint32(55 + 40*n)
	}
	return level(index/36)<<16 | level(index/6%6)<<8 | level(index%6)
}

func sgr(style Style, underline Color, parameters string) (Style, Color) {
	if parameters == "" {
		return 0, 0
	}
	var single [1]int
	var values []int
	if len(parameters) <= 3 && !strings.ContainsAny(parameters, ";:") {
		n, err := strconv.Atoi(parameters)
		if err != nil || n < 0 {
			return style, underline
		}
		single[0], values = n, single[:]
	} else {
		var valid bool
		values, valid = sgrValues(parameters)
		if !valid {
			return style, underline
		}
	}
	for i := 0; i < len(values); i++ {
		value := values[i]
		if value < 0 { // 4:N, see sgrValues
			if shape := UnderlineShape(-1 - value); shape == 0 {
				style &^= Underline | shapeMask
			} else {
				style = style.underline(shape)
			}
			continue
		}
		if value != 38 && value != 48 && value != 58 {
			style, underline = sgrBasic(style, underline, value)
			continue
		}
		applyColor := func(color Color) {
			if value == 58 {
				underline = color
			} else {
				style = style.color(color, value == 48)
			}
		}
		if i+2 < len(values) && values[i+1] == 5 {
			if values[i+2] <= 255 {
				applyColor(indexedColor(values[i+2]))
			}
			i += 2
		} else if i+4 < len(values) && values[i+1] == 2 {
			r, g, b := values[i+2], values[i+3], values[i+4]
			if r <= 255 && g <= 255 && b <= 255 {
				applyColor(Color(r<<16|g<<8|b) + 1)
			}
			i += 4
		} else {
			return style, underline
		}
	}
	return style, underline
}

func sgrBytes(style Style, underline Color, parameters []byte) (Style, Color) {
	if len(parameters) == 0 {
		return 0, 0
	}
	if len(parameters) <= 3 {
		value := 0
		for _, b := range parameters {
			if b < '0' || b > '9' {
				return sgr(style, underline, string(parameters))
			}
			value = value*10 + int(b-'0')
		}
		return sgrBasic(style, underline, value)
	}
	return sgr(style, underline, string(parameters))
}

func sgrBasic(style Style, underline Color, value int) (Style, Color) {
	switch {
	case value == 0:
		style, underline = 0, 0
	case value == 1:
		style |= Bold
	case value == 2:
		style |= Dim
	case value == 3:
		style |= Italic
	case value == 4:
		style = style.underline(UnderlineSingle)
	case value == 7:
		style |= Reverse
	case value == 9:
		style |= Strike
	case value == 22:
		style &^= Bold | Dim
	case value == 23:
		style &^= Italic
	case value == 24:
		style &^= Underline | shapeMask
	case value == 27:
		style &^= Reverse
	case value == 29:
		style &^= Strike
	case value == 39:
		style &^= colorMask
	case value == 49:
		style &^= colorMask << 25
	case value == 59:
		underline = 0
	case value >= 30 && value <= 37:
		style = style.color(indexedColor(value-30), false)
	case value >= 40 && value <= 47:
		style = style.color(indexedColor(value-40), true)
	case value >= 90 && value <= 97:
		style = style.color(indexedColor(value-90+8), false)
	case value >= 100 && value <= 107:
		style = style.color(indexedColor(value-100+8), true)
	}
	return style, underline
}

// Extended color atoms may use semicolons or ISO-style colon subparameters.
// Keep colon groups intact, so unsupported groups cannot accidentally become
// unrelated attributes (e.g. 4:3 must not be interpreted as italic). An
// underline shape 4:N becomes the value -1-N, which input cannot produce.
func sgrValues(parameters string) ([]int, bool) {
	var values []int
	for _, atom := range strings.Split(parameters, ";") {
		parts := []string{atom}
		if strings.Contains(atom, ":") {
			parts = strings.Split(atom, ":")
			if len(parts) == 2 && parts[0] == "4" {
				shape, err := strconv.Atoi(parts[1])
				if err != nil || shape < 0 || shape > int(UnderlineDashed) {
					return nil, false
				}
				if values = append(values, -1-shape); len(values) > 64 {
					return nil, false
				}
				continue
			}
			if len(parts) < 3 || parts[0] != "38" && parts[0] != "48" && parts[0] != "58" {
				return nil, false
			}
			switch parts[1] {
			case "5":
				if len(parts) != 3 {
					return nil, false
				}
			case "2":
				if len(parts) == 6 && (parts[2] == "" || parts[2] == "0") {
					parts = append(parts[:2], parts[3:]...)
				}
				if len(parts) != 5 {
					return nil, false
				}
			default:
				return nil, false
			}
			for _, part := range parts {
				if part == "" {
					return nil, false
				}
			}
		}
		for _, part := range parts {
			n := 0
			if part != "" {
				var err error
				n, err = strconv.Atoi(part)
				if err != nil || n < 0 {
					return nil, false
				}
			}
			values = append(values, n)
			if len(values) > 64 {
				return nil, false
			}
		}
	}
	return values, true
}
