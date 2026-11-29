package search

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
)

type countingSource struct {
	benchmarkSource
	read atomic.Int64
}

func (s *countingSource) ReadAt(p []byte, off int64) (int, error) {
	n, err := s.benchmarkSource.ReadAt(p, off)
	s.read.Add(int64(n))
	return n, err
}

func TestFindNoWrapMatchesFindFrom(t *testing.T) {
	var data strings.Builder
	for i := range 400 {
		if i%37 == 0 {
			data.WriteString("SECTION\n")
		}
		data.WriteString("ordinary line of text\n")
	}
	source := benchmarkSource{strings.NewReader(data.String())}
	query := Query{Text: `^SECTION$`}
	for _, workers := range []int{1, 3} {
		options := Options{ChunkSize: 64, Workers: workers, NoWrap: true}
		for origin := int64(0); origin <= source.Len(); origin += 7 {
			for _, backward := range []bool{false, true} {
				want, err := FindFrom(context.Background(), source, query, origin, 0, backward, false)
				if err != nil {
					t.Fatal(err)
				}
				if want.Wrapped {
					want = Result{}
				}
				got, err := FindParallel(context.Background(), source, query, origin, 0, backward, false, options)
				if err != nil || got != want {
					t.Fatalf("origin %d backward=%v workers=%d: got %+v, %v want %+v", origin, backward, workers, got, err, want)
				}
			}
		}
	}
}

// A backward search near the end of a large input must not scan the prefix.
func TestFindNoWrapBackwardScansOnlyNearOrigin(t *testing.T) {
	const lines = 1500000
	line := "ordinary line of text\n"
	data := strings.Repeat(line, lines) + "SECTION\n" + strings.Repeat(line, 100)
	source := &countingSource{benchmarkSource: benchmarkSource{strings.NewReader(data)}}
	origin := int64(len(data)) - 10
	got, err := FindParallel(context.Background(), source, Query{Text: `^SECTION$`}, origin, origin, true, false, Options{Workers: 4, NoWrap: true})
	if err != nil || !got.Found || got.Wrapped || got.Offset != int64(lines*len(line)) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if read, limit := source.read.Load(), int64(len(data)/4); read > limit {
		t.Fatalf("read %d of %d bytes, want under %d", read, len(data), limit)
	}
	// With nothing before origin it ends at the start without wrapping.
	got, err = FindParallel(context.Background(), source, Query{Text: `^NOPE$`}, origin, origin, true, false, Options{Workers: 4, NoWrap: true})
	if err != nil || got.Found {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func BenchmarkFindSectionBackward(b *testing.B) {
	data := strings.Repeat("some ordinary text for a long line number x\n", 6<<20) // about 260 MB
	data += "SECTION\n" + strings.Repeat("tail\n", 100)
	source := benchmarkSource{strings.NewReader(data)}
	origin := source.Len() - 3
	query := Query{Text: `^SECTION$`}
	for name, options := range map[string]Options{
		"wrapping": {Workers: 7},
		"nowrap":   {Workers: 7, NoWrap: true},
	} {
		b.Run(name, func(b *testing.B) {
			for range b.N {
				// A match before the section forces the old search to scan the prefix.
				if _, err := FindParallel(context.Background(), source, query, origin-10, origin-10, true, false, options); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
