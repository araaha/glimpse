package content

import (
	"strings"
	"sync"
	"unicode/utf8"
)

// LinkID names an interned hyperlink; zero is no link. It lives in the upper
// 32 bits of a Color word, next to the underline color in the lower 32.
type LinkID uint32

const (
	linkShift = 32
	colorWord = Color(1)<<linkShift - 1
	linkMask  = ^colorWord
)

// Link returns the hyperlink recorded in the color word.
func (c Color) Link() LinkID { return LinkID(c >> linkShift) }

// WithLink returns c with its hyperlink replaced.
func (c Color) WithLink(id LinkID) Color { return c&colorWord | Color(id)<<linkShift }

// keepLink applies an SGR change to the color word without disturbing its
// hyperlink: SGR 0 and SGR 59 reset the underline color, not the link.
func keepLink(word Color, apply func(Color) (Style, Color)) (Style, Color) {
	style, underline := apply(word & colorWord)
	return style, underline&colorWord | word&linkMask
}

// Link is an OSC 8 hyperlink: its URI and the optional id= parameter.
type Link struct{ URI, ID string }

// Link table bounds. Ids are never reused, so the table is a FIFO window of the
// most recently interned links: when a bound is exceeded the oldest entries are
// evicted and a stale id simply resolves to no link. Under rolling retention
// the oldest links are those whose bytes were discarded anyway.
const (
	maxLinks     = 1 << 20
	maxLinkBytes = 8 << 20
)

// LinkTable interns links to small ids. It is safe for concurrent use.
type LinkTable struct {
	mu         sync.Mutex
	maxEntries int
	maxBytes   int
	bytes      int
	first      LinkID // id of entries[0]
	next       LinkID
	entries    []Link
	ids        map[Link]LinkID
}

func NewLinkTable(maxEntries, maxBytes int) *LinkTable {
	return &LinkTable{maxEntries: maxEntries, maxBytes: maxBytes, first: 1, next: 1, ids: map[Link]LinkID{}}
}

// Intern returns the id of l, adding it, evicting the oldest entries to stay
// within bounds. A link too large for the table gets no id (zero).
func (t *LinkTable) Intern(l Link) LinkID {
	size := len(l.URI) + len(l.ID)
	t.mu.Lock()
	defer t.mu.Unlock()
	if id, ok := t.ids[l]; ok {
		return id
	}
	if size > t.maxBytes || t.next == 0 {
		return 0
	}
	for len(t.entries) > 0 && (len(t.entries) >= t.maxEntries || t.bytes+size > t.maxBytes) {
		old := t.entries[0]
		t.entries[0] = Link{}
		t.entries = t.entries[1:]
		t.first++
		t.bytes -= len(old.URI) + len(old.ID)
		delete(t.ids, old)
	}
	if len(t.entries) == 0 {
		t.entries = nil // release the backing array of evicted entries
	}
	id := t.next
	t.next++
	t.entries = append(t.entries, l)
	t.bytes += size
	t.ids[l] = id
	return id
}

// Lookup returns the link for id, if it is still in the table.
func (t *LinkTable) Lookup(id LinkID) (Link, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if id < t.first || id >= t.next {
		return Link{}, false
	}
	return t.entries[id-t.first], true
}

// Len reports the number of interned links.
func (t *LinkTable) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.entries)
}

var links = NewLinkTable(maxLinks, maxLinkBytes)

// LookupLink resolves a hyperlink id from a decoded token's underline word.
func LookupLink(id LinkID) (Link, bool) {
	if id == 0 {
		return Link{}, false
	}
	return links.Lookup(id)
}

// setLink applies an OSC 8 payload after "8;": params;URI. An empty or unsafe
// URI closes the link.
func (r *Reader) setLink(payload []byte) {
	var id LinkID
	if params, uri, ok := strings.Cut(string(payload), ";"); ok && safeLinkText(uri) && safeLinkText(params) {
		if uri != "" {
			link := Link{URI: uri}
			for _, param := range strings.Split(params, ":") {
				if value, ok := strings.CutPrefix(param, "id="); ok {
					link.ID = value
				}
			}
			id = links.Intern(link)
		}
	}
	r.underlineColor = r.underlineColor.WithLink(id)
}

// safeLinkText rejects text that could act as a terminal control when written
// back out: C0 and C1 controls, DEL, and invalid UTF-8.
func safeLinkText(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r >= 0x7f && r <= 0x9f {
			return false
		}
	}
	return true
}
