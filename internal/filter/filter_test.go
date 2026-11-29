package filter

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/araaha/glimpse/internal/search"
)

// growing is a document that input is appended to.
type growing struct {
	mu   sync.Mutex
	data []byte
}

func (g *growing) append(text string) { g.mu.Lock(); g.data = append(g.data, text...); g.mu.Unlock() }
func (g *growing) Len() int64         { g.mu.Lock(); defer g.mu.Unlock(); return int64(len(g.data)) }
func (g *growing) ReadAt(p []byte, off int64) (int, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if off >= int64(len(g.data)) {
		return 0, io.EOF
	}
	n := copy(p, g.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func contents(t *testing.T, s *Source) string {
	t.Helper()
	data := make([]byte, s.Len())
	if _, err := s.ReadAt(data, 0); err != nil && err != io.EOF {
		t.Fatal(err)
	}
	return string(data)
}

func scan(t *testing.T, s *Source, complete bool) {
	t.Helper()
	s.complete.Store(complete)
	if err := s.update(context.Background()); err != nil {
		t.Fatal(err)
	}
}

var options = search.Options{ChunkSize: 8, Workers: 2}

func TestSourceContents(t *testing.T) {
	document := &growing{}
	document.append("a1\nb\na2\na3\nc\na4")
	s := New(document, search.Query{Text: "a"}, options, 1<<20)
	scan(t, s, false)
	if got, want := contents(t, s), reset+"a1\n"+reset+"a2\na3\n"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
	if s.Final() {
		t.Fatal("final before the input ended")
	}
	scan(t, s, true)
	if got, want := contents(t, s), reset+"a1\n"+reset+"a2\na3\n"+reset+"a4"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
	if !s.Final() || s.Count() != 4 || s.LastLine() != 6 {
		t.Fatalf("final %v, count %d, last line %d", s.Final(), s.Count(), s.LastLine())
	}
	for vline, line := range map[int64]int64{1: 1, 2: 3, 3: 4, 4: 6} {
		if got := s.RealLine(vline); got != line {
			t.Errorf("RealLine(%d) = %d, want %d", vline, got, line)
		}
	}
	for line, vline := range map[int64]int64{1: 1, 2: 2, 3: 2, 5: 4, 6: 4, 7: 5} {
		if got, ok := s.VirtualLine(line); got != vline || !ok {
			t.Errorf("VirtualLine(%d) = %d, %v, want %d", line, got, ok, vline)
		}
	}
	// "b\n" is hidden: offsets in it map to the next matching line, "a2".
	a2 := int64(strings.Index(contents(t, s), "a2"))
	if got, _ := s.VirtualOffset(3); got != a2-int64(len(reset)) {
		t.Errorf("VirtualOffset(3) = %d, want %d", got, a2-int64(len(reset)))
	}
	if got, _ := s.VirtualOffset(6); got != a2+1 {
		t.Errorf("VirtualOffset(6) = %d, want %d", got, a2+1)
	}
	if got := s.RealOffset(a2 + 1); got != 6 {
		t.Errorf("RealOffset(%d) = %d, want 6", a2+1, got)
	}
}

// A final line without a newline grows as more input arrives, without
// running into the next line shown.
func TestSourceOpenLine(t *testing.T) {
	document := &growing{}
	document.append("x\na")
	s := New(document, search.Query{Text: "a"}, options, 1<<20)
	scan(t, s, true)
	if got := contents(t, s); got != reset+"a" {
		t.Fatalf("contents %q", got)
	}
	document.append("bc\nd\nab\n")
	scan(t, s, true)
	if got, want := contents(t, s), reset+"abc\n"+reset+"ab\n"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
	if got := s.RealLine(2); got != 4 {
		t.Fatalf("RealLine(2) = %d, want 4", got)
	}
}

func TestSourceUndecided(t *testing.T) {
	document := &growing{}
	document.append("a\nb\nlong")
	s := New(document, search.Query{Text: "zzz"}, options, 1<<20)
	scan(t, s, false)
	if _, ok := s.VirtualOffset(6); ok {
		t.Fatal("an unfinished line was decided")
	}
	if _, ok := s.VirtualLine(3); ok {
		t.Fatal("an unfinished line was decided")
	}
	if got, ok := s.VirtualOffset(1); got != 0 || !ok {
		t.Fatalf("VirtualOffset(1) = %d, %v", got, ok)
	}
}

func TestSourceQuota(t *testing.T) {
	document := &growing{}
	document.append("a\nb\na\nb\na\n")
	s := New(document, search.Query{Text: "a"}, options, 2*segmentBytes)
	s.complete.Store(true)
	if err := s.update(context.Background()); err == nil {
		t.Fatal("the quota was not enforced")
	}
	if got, want := contents(t, s), reset+"a\n"+reset+"a\n"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
}

func TestInverseSourceContents(t *testing.T) {
	document := &growing{}
	document.append("a1\nb\nc\na2\nd\na3")
	s := NewInverse(document, search.Query{Text: "a"}, options, 1<<20)
	scan(t, s, false)
	if got, want := contents(t, s), reset+"b\nc\n"+reset+"d\n"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
	if s.Final() {
		t.Fatal("final before the input ended")
	}
	scan(t, s, true)
	if got, want := contents(t, s), reset+"b\nc\n"+reset+"d\n"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
	if !s.Final() || s.Count() != 3 || s.LastLine() != 5 {
		t.Fatalf("final %v, count %d, last line %d", s.Final(), s.Count(), s.LastLine())
	}
	for vline, line := range map[int64]int64{1: 2, 2: 3, 3: 5} {
		if got := s.RealLine(vline); got != line {
			t.Errorf("RealLine(%d) = %d, want %d", vline, got, line)
		}
	}
	for line, vline := range map[int64]int64{1: 1, 2: 1, 3: 2, 4: 3, 5: 3, 6: 4} {
		if got, ok := s.VirtualLine(line); got != vline || !ok {
			t.Errorf("VirtualLine(%d) = %d, %v, want %d", line, got, ok, vline)
		}
	}
	if shown, known := s.Shows(0); shown || !known {
		t.Errorf("Shows(0) = %v, %v", shown, known)
	}
	if shown, known := s.Shows(3); !shown || !known {
		t.Errorf("Shows(3) = %v, %v", shown, known)
	}
}

// The unfinished last line is shown while the input is complete, and stays
// shown as it grows, even into a match: the source only ever grows.
func TestInverseSourceOpenLine(t *testing.T) {
	document := &growing{}
	document.append("a\nx")
	s := NewInverse(document, search.Query{Text: "a"}, options, 1<<20)
	scan(t, s, true)
	if got := contents(t, s); got != reset+"x" {
		t.Fatalf("contents %q", got)
	}
	length := s.Len()
	document.append("y\nz")
	scan(t, s, true)
	if got, want := contents(t, s), reset+"xy\nz"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
	if s.Len() < length {
		t.Fatalf("length shrank from %d to %d", length, s.Len())
	}
	length = s.Len()
	document.append("a\nw\n")
	scan(t, s, true)
	if got, want := contents(t, s), reset+"xy\nza\nw\n"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
	if s.Len() < length || s.Count() != 3 || s.RealLine(3) != 4 || s.LastLine() != 4 {
		t.Fatalf("length %d, count %d, RealLine(3) %d", s.Len(), s.Count(), s.RealLine(3))
	}
	// A shown line that was not matching stays out of the way of later lines.
	document.append("q")
	scan(t, s, true)
	document.append("a\nr\n")
	scan(t, s, true)
	if got, want := contents(t, s), reset+"xy\nza\nw\nqa\nr\n"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
	if s.Count() != 5 || !s.Final() {
		t.Fatalf("count %d, final %v", s.Count(), s.Final())
	}
}

// A matching unfinished line is not shown, and a later line is not mistaken
// for the open one.
func TestInverseSourceOpenMatchingLine(t *testing.T) {
	document := &growing{}
	document.append("b\nax")
	s := NewInverse(document, search.Query{Text: "a"}, options, 1<<20)
	scan(t, s, true)
	document.append("\nc")
	scan(t, s, true)
	if got, want := contents(t, s), reset+"b\n"+reset+"c"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
}

func TestInverseSourceGrowth(t *testing.T) {
	document := &growing{}
	document.append("a\nb\nlong")
	s := NewInverse(document, search.Query{Text: "a"}, options, 1<<20)
	scan(t, s, false)
	if got := contents(t, s); got != reset+"b\n" {
		t.Fatalf("contents %q", got)
	}
	if _, ok := s.VirtualLine(3); ok {
		t.Fatal("an unfinished line was decided")
	}
	document.append("er\nc\n")
	scan(t, s, false)
	if got, want := contents(t, s), reset+"b\nlonger\nc\n"; got != want {
		t.Fatalf("contents %q, want %q", got, want)
	}
}

func TestInverseSourceEmptyAndAll(t *testing.T) {
	document := &growing{}
	document.append("a\nab\nba\n")
	s := NewInverse(document, search.Query{Text: "a"}, options, 1<<20)
	scan(t, s, true)
	if !s.Final() || s.Count() != 0 || s.Len() != 0 {
		t.Fatalf("final %v, count %d, length %d", s.Final(), s.Count(), s.Len())
	}
	none := NewInverse(document, search.Query{Text: "zzz"}, options, 1<<20)
	scan(t, none, true)
	if got, want := contents(t, none), reset+"a\nab\nba\n"; got != want || none.Count() != 3 {
		t.Fatalf("contents %q, count %d", got, none.Count())
	}
}

func TestSourceSnapshotAndDecided(t *testing.T) {
	document := &growing{}
	document.append("a1\nb\na2\na3\nc\na4")
	s := New(document, search.Query{Text: "a"}, options, 1<<20)
	if n, _ := s.Snapshot(); n != 0 || s.Decided() != 0 {
		t.Fatalf("before the scan: %d segments, decided %d", n, s.Decided())
	}
	scan(t, s, false)
	// The unfinished last line is not decided yet.
	if n, last := s.Snapshot(); n != 2 || last != int64(len("a2\na3\n")) || s.Decided() != int64(len("a1\nb\na2\na3\nc\n")) {
		t.Fatalf("segments %d, last %d, decided %d", n, last, s.Decided())
	}
	if real, length := s.Segment(0); real != 0 || length != 3 {
		t.Fatalf("segment 0 = %d, %d", real, length)
	}
	scan(t, s, true)
	if n, last := s.Snapshot(); n != 3 || last != int64(len("a4")) || s.Decided() != document.Len() {
		t.Fatalf("after: %d segments, last %d, decided %d", n, last, s.Decided())
	}
}
