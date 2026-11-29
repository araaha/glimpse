package content

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
)

// linkTokens returns every visible token with its hyperlink.
func linkTokens(t *testing.T, input string) (runes string, linked []Link) {
	t.Helper()
	reader := NewReader(strings.NewReader(input), 0, int64(len(input)), 0, true)
	var text strings.Builder
	for {
		token, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return text.String(), linked
		}
		if err != nil {
			t.Fatal(err)
		}
		if token.Hidden {
			continue
		}
		link, _ := LookupLink(token.UnderlineColor.Link())
		text.WriteRune(token.Rune)
		linked = append(linked, link)
	}
}

func TestHyperlinkOpenAndClose(t *testing.T) {
	for _, st := range []string{"\a", "\x1b\\", "\xc2\x9c"} {
		for _, osc := range []string{"\x1b]", "\xc2\x9d"} {
			input := "a" + osc + "8;;file:///x" + st + "b" + osc + "8;;" + st + "c"
			text, links := linkTokens(t, input)
			if text != "abc" || links[0] != (Link{}) || links[1] != (Link{URI: "file:///x"}) || links[2] != (Link{}) {
				t.Errorf("%q: %q %+v", input, text, links)
			}
		}
	}
}

func TestHyperlinkIDParameter(t *testing.T) {
	_, links := linkTokens(t, "\x1b]8;foo=bar:id=abc;file:///f;g\x1b\\x\x1b]8;;u\x1b\\y")
	if links[0] != (Link{URI: "file:///f;g", ID: "abc"}) || links[1] != (Link{URI: "u"}) {
		t.Errorf("links = %+v", links)
	}
}

func TestHyperlinkSurvivesSGR(t *testing.T) {
	_, links := linkTokens(t, "\x1b]8;;u\x1b\\\x1b[1;31ma\x1b[mb\x1b[0;4mc\x1b[59md")
	for i, link := range links {
		if link.URI != "u" {
			t.Errorf("token %d lost the link: %+v", i, link)
		}
	}
}

func TestHyperlinkRejectsControls(t *testing.T) {
	for _, input := range []string{"\x1b]8;;a\x01b\x1b\\x", "\x1b]8;;a\xc2\x9bb\x1b\\x", "\x1b]8;;a\xffb\x1b\\x", "\x1b]8;nosemicolon\x1b\\x"} {
		if _, links := linkTokens(t, "\x1b]8;;ok\x1b\\"+input); links[len(links)-1] != (Link{}) {
			t.Errorf("%q: link %+v", input, links[len(links)-1])
		}
	}
}

// A reader that starts mid-file, or continues a chunk, is given the underline
// word of the token before it and keeps the link.
func TestHyperlinkAcrossReaders(t *testing.T) {
	input := "\x1b]8;id=k;file:///x\x1b\\abc\x1b]8;;\x1b\\def"
	var want []Link
	_, want = linkTokens(t, input)
	for split := 1; split < len(input); split++ {
		first := NewReader(strings.NewReader(input), 0, int64(split), 0, false)
		var style Style
		var underline Color
		var got []Link
		var offset int64
		for {
			token, err := first.Next()
			if err != nil {
				break
			}
			style, underline, offset = token.Style, token.UnderlineColor, token.End
			if !token.Hidden {
				link, _ := LookupLink(token.UnderlineColor.Link())
				got = append(got, link)
			}
		}
		second := NewReader(strings.NewReader(input), offset, int64(len(input)), style, true, underline)
		for {
			token, err := second.Next()
			if err != nil {
				break
			}
			if !token.Hidden {
				link, _ := LookupLink(token.UnderlineColor.Link())
				got = append(got, link)
			}
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("split %d: %+v, want %+v", split, got, want)
		}
	}
}

func TestPlainReaderIgnoresHyperlinks(t *testing.T) {
	input := "\x1b]8;;u\x1b\\a"
	reader := NewPlainReader(strings.NewReader(input), 0, int64(len(input)))
	for {
		token, err := reader.Next()
		if err != nil {
			break
		}
		if token.UnderlineColor != 0 {
			t.Fatalf("plain reader tracked a link: %+v", token)
		}
	}
}

// A string over the cap is hidden up to the cap, never shown as U+FFFD; what
// follows the cap is ordinary input.
func TestOverlongStringIsHidden(t *testing.T) {
	for _, intro := range []string{"\x1b]", "\x1bP", "\x1b_", "\x1b^", "\x1bX"} {
		input := intro + strings.Repeat("z", MaxEscapeBytes+5) + "\x1b\\"
		reader := NewReader(strings.NewReader(input), 0, int64(len(input)), 0, true)
		token, err := reader.Next()
		if err != nil || !token.Hidden || token.Rune != 0 || token.Unprintable || token.End != MaxEscapeBytes+2 {
			t.Fatalf("%q: %+v, %v", intro, token, err)
		}
	}
	input := "\x1b]8;;" + strings.Repeat("u", MaxEscapeBytes) + "\x1b\\x"
	if _, links := linkTokens(t, input); links[0].URI != "" {
		t.Errorf("an over-cap OSC 8 set a link: %+v", links[0])
	}
}

func TestLinkTableIsBounded(t *testing.T) {
	table := NewLinkTable(4, 1<<10)
	var ids []LinkID
	for i := range 20 {
		ids = append(ids, table.Intern(Link{URI: fmt.Sprint("u", i)}))
	}
	if table.Len() != 4 {
		t.Fatalf("len = %d", table.Len())
	}
	if _, ok := table.Lookup(ids[0]); ok {
		t.Error("oldest link still resolves")
	}
	if link, ok := table.Lookup(ids[19]); !ok || link.URI != "u19" {
		t.Errorf("newest = %+v, %v", link, ok)
	}
	if again := table.Intern(Link{URI: "u19"}); again != ids[19] {
		t.Errorf("re-interning gave %d, want %d", again, ids[19])
	}
	small := NewLinkTable(100, 10)
	for i := range 20 {
		small.Intern(Link{URI: fmt.Sprint("uri", i)})
	}
	if small.bytes > 10 || small.Len() > 3 {
		t.Errorf("bytes = %d, len = %d", small.bytes, small.Len())
	}
	if small.Intern(Link{URI: strings.Repeat("x", 11)}) != 0 {
		t.Error("a link over the byte bound was interned")
	}
}

// A long stream of distinct links, as under rolling retention, leaves the
// table bounded and the newest link intact.
func TestLinkTableBoundedWhileReading(t *testing.T) {
	var input strings.Builder
	total := maxLinks + 500
	for i := range total {
		fmt.Fprintf(&input, "\x1b]8;;file:///f%d\x1b\\n\x1b]8;;\x1b\\\n", i)
	}
	text := input.String()
	reader := NewReader(strings.NewReader(text), 0, int64(len(text)), 0, true)
	var last Link
	for {
		token, err := reader.Next()
		if err != nil {
			break
		}
		if token.Rune == 'n' {
			last, _ = LookupLink(token.UnderlineColor.Link())
		}
	}
	if last.URI != fmt.Sprintf("file:///f%d", total-1) {
		t.Errorf("last link = %+v", last)
	}
	if links.Len() > maxLinks {
		t.Errorf("table holds %d links, cap %d", links.Len(), maxLinks)
	}
}
