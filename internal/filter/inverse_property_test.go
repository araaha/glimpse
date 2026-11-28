package filter

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/araaha/glimpse/internal/search"
)

// model is what a filter over text must show: the lines that match (or not)
// in order, with the numbers and offsets every mapping must give.
type model struct {
	contents string
	lines    []int64 // real line numbers shown, one-based
	starts   []int64 // real offset of each shown line
	vstarts  []int64 // virtual offset of each shown line, after its reset
	total    int64
}

func splitLines(text string) []string {
	var out []string
	for text != "" {
		i := strings.IndexByte(text, '\n')
		if i < 0 {
			out = append(out, text)
			break
		}
		out = append(out, text[:i+1])
		text = text[i+1:]
	}
	return out
}

func modelOf(text, needle string, invert bool) model {
	return modelSticky(text, needle, invert, nil)
}

// modelSticky is modelOf where the lines in sticky (one-based) are shown too:
// an inverse source never takes back an unfinished last line it has shown, even
// when the line has since grown into a match.
func modelSticky(text, needle string, invert bool, sticky map[int]bool) model {
	var m model
	var b strings.Builder
	real := int64(0)
	prev := false
	for i, line := range splitLines(text) {
		shown := strings.Contains(line, needle) != invert || sticky[i+1]
		if shown {
			if !prev {
				b.WriteString(reset)
			}
			m.lines = append(m.lines, int64(i+1))
			m.starts = append(m.starts, real)
			m.vstarts = append(m.vstarts, int64(b.Len()))
			b.WriteString(line)
		}
		prev = shown
		real += int64(len(line))
		m.total = int64(i + 1)
	}
	m.contents = b.String()
	return m
}

func checkAgainst(t *testing.T, s *Source, m model, text string) {
	t.Helper()
	if got := contents(t, s); got != m.contents {
		t.Fatalf("contents %q, want %q", got, m.contents)
	}
	if !s.Final() || s.Count() != int64(len(m.lines)) {
		t.Fatalf("final %v, count %d, want %d", s.Final(), s.Count(), len(m.lines))
	}
	if n := len(m.lines); n > 0 && s.LastLine() != m.lines[n-1] {
		t.Fatalf("LastLine %d, want %d", s.LastLine(), m.lines[n-1])
	}
	for k, line := range m.lines {
		if got := s.RealLine(int64(k + 1)); got != line {
			t.Fatalf("RealLine(%d) = %d, want %d", k+1, got, line)
		}
		if got := s.RealOffset(m.vstarts[k]); got != m.starts[k] {
			t.Fatalf("RealOffset(%d) = %d, want %d", m.vstarts[k], got, m.starts[k])
		}
		if got, ok := s.VirtualOffset(m.starts[k]); got != m.vstarts[k] || !ok {
			t.Fatalf("VirtualOffset(%d) = %d, %v, want %d", m.starts[k], got, ok, m.vstarts[k])
		}
		if shown, known := s.Shows(m.starts[k]); !shown || !known {
			t.Fatalf("Shows(%d) = %v, %v", m.starts[k], shown, known)
		}
	}
	// Every document line maps to the next line shown, or past the last.
	for line := int64(1); line <= m.total+1; line++ {
		want := int64(len(m.lines)) + 1
		for k, l := range m.lines {
			if l >= line {
				want = int64(k + 1)
				break
			}
		}
		if got, ok := s.VirtualLine(line); got != want || !ok {
			t.Fatalf("VirtualLine(%d) = %d, %v, want %d", line, got, ok, want)
		}
	}
	// Every document offset: shown exactly when inside a shown line.
	shownAt := make([]bool, len(text)+1)
	for k := range m.lines {
		end := m.starts[k] + int64(len(splitLines(text[m.starts[k]:])[0]))
		for o := m.starts[k]; o < end; o++ {
			shownAt[o] = true
		}
	}
	for o := 0; o < len(text); o++ {
		if shown, known := s.Shows(int64(o)); shown != shownAt[o] || !known {
			t.Fatalf("Shows(%d) = %v, %v, want %v", o, shown, known, shownAt[o])
		}
	}
}

// withWindow makes updates scan windows of about n bytes, to reach the paths
// that run when a window ends before the input does.
func withWindow(t *testing.T, n int64) {
	t.Helper()
	old := updateChunk
	updateChunk = n
	t.Cleanup(func() { updateChunk = old })
}

// checkGrowth checks that what is shown only grows: the contents before are a
// prefix of the contents after, and the length never shrinks.
func checkGrowth(t *testing.T, s *Source, before string) string {
	t.Helper()
	got := contents(t, s)
	if !strings.HasPrefix(got, before) || s.Len() < int64(len(before)) {
		t.Fatalf("contents %q do not extend %q", got, before)
	}
	return got
}

// checkStructure checks the segments are ordered and do not overlap, that the
// virtual offsets and lines run on without gaps, and that Len adds them up.
func checkStructure(t *testing.T, s *Source) {
	t.Helper()
	s.mu.RLock()
	defer s.mu.RUnlock()
	virtual, vline, real, line := int64(0), int64(1), int64(0), int64(0)
	for i, seg := range s.segments {
		if seg.length < 0 || seg.lines < 1 || seg.real < real || seg.line <= line {
			t.Fatalf("segment %d out of order or overlapping: %+v", i, s.segments)
		}
		if seg.virtual != virtual || seg.vline != vline {
			t.Fatalf("segment %d not contiguous: %+v", i, s.segments)
		}
		virtual += int64(len(reset)) + seg.length
		vline += seg.lines
		real, line = seg.realEnd(), seg.line+seg.lines-1
	}
	if s.length != virtual {
		t.Fatalf("length %d, segments add up to %d: %+v", s.length, virtual, s.segments)
	}
	if real > s.document.Len() {
		t.Fatalf("segments pass the end of the document: %+v", s.segments)
	}
}

// A line shown while it was unfinished is extended as it grows, even when a
// chunk ends on a newline that an escape hides: no bytes are shown twice.
func TestInverseOpenLineHiddenNewline(t *testing.T) {
	for size := int64(1); size <= 6; size++ {
		for workers := 1; workers <= 2; workers++ {
			d := &growing{}
			s := NewInverse(d, search.Query{Text: "a"}, search.Options{ChunkSize: size, Workers: workers}, 1<<30)
			d.append("x")
			scan(t, s, true)
			before := contents(t, s)
			d.append("b\x1b\nc\nd\n")
			scan(t, s, false)
			checkStructure(t, s)
			checkGrowth(t, s, before)
			scan(t, s, true)
			checkStructure(t, s)
			if got, want := strings.Count(contents(t, s), "d\n"), 1; got != want {
				t.Fatalf("size %d: line d shown %d times in %q", size, got, contents(t, s))
			}
		}
	}
}

// With escape sequences in the text, whatever the chunks and windows, the
// segments stay well formed and what is shown only grows.
func TestInverseEscapeStructure(t *testing.T) {
	r := rand.New(rand.NewSource(3))
	for iter := 0; iter < 1500; iter++ {
		text := randomText(r, true)
		opts := search.Options{ChunkSize: int64(1 + r.Intn(10)), Workers: 1 + r.Intn(3)}
		t.Run(fmt.Sprint(iter), func(t *testing.T) {
			withWindow(t, int64(1+r.Intn(5)))
			d := &growing{}
			s := NewInverse(d, search.Query{Text: "a"}, opts, 1<<30)
			before := ""
			for rest := text; ; {
				step := min(len(rest), r.Intn(9))
				d.append(rest[:step])
				rest = rest[step:]
				scan(t, s, rest == "" || r.Intn(3) == 0)
				before = checkGrowth(t, s, before)
				checkStructure(t, s)
				if rest == "" {
					break
				}
			}
		})
	}
}

var fragments = []string{"\x1b[31m", "\x1b[0m", "\x1b]8;;http://x\a", "\x1b", "\x1b", ""}

func randomText(r *rand.Rand, escapes bool) string {
	var b strings.Builder
	n := r.Intn(30)
	for i := 0; i < n; i++ {
		switch r.Intn(10) {
		case 0:
			// an empty line
		case 1:
			b.WriteString(strings.Repeat("xb", 1+r.Intn(40))) // longer than a chunk
			if r.Intn(2) == 0 {
				b.WriteString("a")
			}
		default:
			for j := r.Intn(6); j > 0; j-- {
				b.WriteByte("abx\r"[r.Intn(4)])
			}
		}
		if r.Intn(3) == 0 {
			b.WriteString("\r")
		}
		if escapes {
			b.WriteString(fragments[r.Intn(len(fragments))])
		}
		b.WriteString("\n")
	}
	text := b.String()
	if r.Intn(2) == 0 && text != "" {
		text = strings.TrimSuffix(text, "\n")
	}
	return text
}

// For random documents, chunk sizes and growth steps, the inverse source
// shows exactly the lines the normal one hides, and both map positions the
// way a direct computation does.
func TestInverseComplementProperty(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for iter := 0; iter < 1500; iter++ {
		text := randomText(r, false)
		opts := search.Options{ChunkSize: int64(1 + r.Intn(20)), Workers: 1 + r.Intn(3)}
		window := int64(search.DefaultChunkSize)
		if r.Intn(2) == 0 {
			window = int64(1 + r.Intn(5))
		}
		t.Run(fmt.Sprint(iter), func(t *testing.T) {
			withWindow(t, window)
			normal := New(&growing{}, search.Query{Text: "a"}, opts, 1<<30)
			inverse := NewInverse(&growing{}, search.Query{Text: "a"}, opts, 1<<30)
			nd, id := normal.document.(*growing), inverse.document.(*growing)
			sticky := map[int]bool{}
			before := ""
			for rest := text; ; {
				step := min(len(rest), r.Intn(25))
				nd.append(rest[:step])
				id.append(rest[:step])
				rest = rest[step:]
				done := rest == ""
				complete := done || r.Intn(3) == 0
				scan(t, normal, complete)
				scan(t, inverse, complete)
				before = checkGrowth(t, inverse, before)
				checkStructure(t, inverse)
				if complete {
					seen := text[:len(text)-len(rest)]
					checkAgainst(t, normal, modelOf(seen, "a", false), seen)
					// An unfinished last line that does not match is shown, and
					// stays shown as it grows.
					if lines := splitLines(seen); len(lines) > 0 && !strings.HasSuffix(seen, "\n") && !strings.Contains(lines[len(lines)-1], "a") {
						sticky[len(lines)] = true
					}
					checkAgainst(t, inverse, modelSticky(seen, "a", true, sticky), seen)
				}
				if done {
					break
				}
			}
			// Together they cover every line exactly once, in order.
			// except a sticky line that grew into a match, which is in both.
			m, n := modelOf(text, "a", false), modelSticky(text, "a", true, sticky)
			count := map[int64]int{}
			for _, l := range append(append([]int64{}, m.lines...), n.lines...) {
				count[l]++
			}
			for l := int64(1); l <= m.total; l++ {
				if count[l] < 1 || count[l] > 1 && !sticky[int(l)] || count[l] > 2 {
					t.Fatalf("normal %v and inverse %v do not partition %d lines", m.lines, n.lines, m.total)
				}
			}
		})
	}
}

// Growing without ever completing, and then finishing, gives the same result.
func TestInverseIncompleteThenComplete(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	for iter := 0; iter < 500; iter++ {
		text := randomText(r, false)
		opts := search.Options{ChunkSize: int64(1 + r.Intn(10)), Workers: 2}
		withWindow(t, int64(1+r.Intn(5)))
		d := &growing{}
		s := NewInverse(d, search.Query{Text: "a"}, opts, 1<<30)
		for rest := text; rest != ""; {
			step := min(len(rest), 1+r.Intn(7))
			d.append(rest[:step])
			rest = rest[step:]
			scan(t, s, false)
			checkStructure(t, s)
			// What is shown so far is a prefix of the final answer.
			got := contents(t, s)
			if want := modelOf(text, "a", true).contents; !strings.HasPrefix(want, got) {
				t.Fatalf("iter %d: %q is not a prefix of %q", iter, got, want)
			}
		}
		scan(t, s, true)
		checkAgainst(t, s, modelOf(text, "a", true), text)
	}
}
