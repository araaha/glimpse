package search

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/araaha/glimpse/internal/content"
)

func TestFindNoWrapLongLineReadsEachByteOnce(t *testing.T) {
	data := strings.Repeat("x", 16<<20)
	source := &countingSource{benchmarkSource: benchmarkSource{strings.NewReader(data)}}
	origin := int64(len(data))
	start := time.Now()
	got, err := FindParallel(context.Background(), source, Query{Text: `^SECTION`}, origin, origin, true, false, Options{Workers: 4, NoWrap: true})
	if err != nil || got.Found {
		t.Fatalf("got %+v, %v", got, err)
	}
	if read := source.read.Load(); read > 4*int64(len(data)) {
		t.Fatalf("read %d bytes of a %d byte line, want at most 4x", read, len(data))
	}
	t.Logf("read %d of %d bytes in %v", source.read.Load(), len(data), time.Since(start))
}

func TestFindNoWrapStopsOnCancel(t *testing.T) {
	data := strings.Repeat("x", 8<<20)
	source := benchmarkSource{strings.NewReader(data)}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	origin := int64(len(data))
	if _, err := FindParallel(ctx, source, Query{Text: `^SECTION`}, origin, origin, true, false, Options{Workers: 4, NoWrap: true}); err == nil {
		t.Fatal("canceled search returned no error")
	}
}

// A raw newline inside an escape token is not a line start, so windows must
// not begin after it.
func TestFindNoWrapHiddenNewlines(t *testing.T) {
	hidden := []string{"\x1b\n", "\x1b[1\n", "\x1b(\n", "\x1b]0;title\n", "\x1bP1;2\n", "\x1b]0;a\nb"}
	for _, h := range hidden {
		var data strings.Builder
		for i := range 20 {
			data.WriteString("ordinary line\n")
			if i%5 == 0 {
				data.WriteString("junk" + h + "SECTION\n")
			}
			if i%7 == 0 {
				data.WriteString("SECTION\n")
			}
			data.WriteString("\x07\x1b\\\n")
		}
		source := benchmarkSource{strings.NewReader(data.String())}
		query := Query{Text: `^SECTION`}
		for _, size := range []int64{16, 40} {
			options := Options{ChunkSize: size, Workers: 2, NoWrap: true}
			for origin := int64(0); origin <= source.Len(); origin += 5 {
				for _, backward := range []bool{false, true} {
					want, err := FindFrom(context.Background(), source, query, origin, 0, backward, false)
					if err != nil {
						t.Fatal(err)
					}
					if want.Wrapped {
						want = Result{}
					}
					got, err := FindParallel(context.Background(), source, query, origin, 0, backward, false, options)
					if err != nil || got.Found != want.Found || got.Offset != want.Offset {
						t.Fatalf("%q size %d origin %d backward %v: got %+v, %v want %+v", h, size, origin, backward, got, err, want)
					}
				}
			}
		}
	}
}

func TestPrevLineStartSkipsHiddenNewline(t *testing.T) {
	data := "one\ntwo\x1b\nthree"
	source := benchmarkSource{strings.NewReader(data)}
	got, err := PrevLineStart(context.Background(), source, 0, int64(len(data)))
	if err != nil || got != 4 {
		t.Fatalf("got %d, %v, want 4 (the newline after ESC is hidden)", got, err)
	}
}

// A newline inside a long string escape stays hidden up to MaxEscapeBytes
// away; one past the cap is visible, because the escape ends at the cap.
func TestPrevLineStartLongStrings(t *testing.T) {
	for _, intro := range []string{"\x1b]8;;", "\x1bP", "\x1b_"} {
		for _, tt := range []struct {
			gap  int
			want int
		}{{10000, 4}, {content.MaxEscapeBytes - len(intro) + 1, 4}, {content.MaxEscapeBytes - len(intro) + 2, -1}, {content.MaxEscapeBytes + 8, -1}} {
			data := "one\ntwo" + intro + strings.Repeat("x", tt.gap) + "\nthree"
			source := benchmarkSource{strings.NewReader(data)}
			got, err := PrevLineStart(context.Background(), source, 0, int64(len(data)))
			want := int64(tt.want)
			if tt.want < 0 {
				want = int64(len(data)) - int64(len("three"))
			}
			if err != nil || got != want {
				t.Errorf("%q gap %d: got %d, %v, want %d", intro, tt.gap, got, err, want)
			}
		}
	}
}

// A token ending exactly at a boundary swallows the newline before it.
func TestSearchTokenEndingAtBoundarySwallowsNewline(t *testing.T) {
	input := strings.Repeat("filler line\n", 5) + "junk\x1b\nSECTION\n" + strings.Repeat("filler line\n", 5)
	source := benchmarkSource{strings.NewReader(input)}
	query := Query{Text: `^SECTION`}
	ctx := context.Background()
	for _, size := range []int64{8, 16, 24, 61, 67, 72} {
		from, err := FindFrom(ctx, source, query, 0, 0, false, true)
		if err != nil || from.Found {
			t.Fatalf("FindFrom: %+v, %v", from, err)
		}
		options := Options{ChunkSize: size, Workers: 3}
		par, err := FindParallel(ctx, source, query, 0, 0, false, true, options)
		if err != nil || par.Found {
			t.Fatalf("size %d FindParallel: %+v, %v", size, par, err)
		}
		options.NoWrap = true
		nw, err := FindParallel(ctx, source, query, source.Len(), source.Len(), true, true, options)
		if err != nil || nw.Found {
			t.Fatalf("size %d findNoWrap: %+v, %v", size, nw, err)
		}
		options.NoWrap, options.Query = false, query
		chunks, err := UpdateChunks(ctx, source, Chunks{}, 0, source.Len(), options)
		if err != nil || chunks.Total() != 0 {
			t.Fatalf("size %d UpdateChunks total %d, %v", size, chunks.Total(), err)
		}
	}
}

// An ESC with an intermediate byte reads through a C1 ST and a newline.
func TestPrevLineStartShortEscapeSwallowsNewline(t *testing.T) {
	data := "ab\x1b( \xc2\x9c\nXY"
	if ok, err := validStart(benchmarkSource{strings.NewReader(data)}, 0, 9); err != nil || ok {
		t.Fatalf("validStart = %v, %v, want false", ok, err)
	}
}
