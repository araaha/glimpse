package search

import (
	"context"
	"strings"
	"testing"
)

// ^ and $ anchor to the line, so a pattern that is a whole line never matches
// inside one.
func TestAnchoredPatternsMatchOnlyWholeLines(t *testing.T) {
	cases := []struct {
		pattern, text string
		want          []int64 // line-start offsets of the matches
	}{
		{`^SECTION$`, "junkSECTION\n", nil},
		{`^SECTION$`, "SECTIONjunk\n", nil},
		{`^SECTION$`, "junkSECTION\nSECTION\n", []int64{12}},
		{`^X$`, "aX\nXa\nX\n", []int64{6}},
		{`^(a|B C)$`, "see B C\nB C\nxa\na\n", []int64{8, 15}},
		{`^SECTION$`, "SECTION", []int64{0}},
	}
	for _, c := range cases {
		source := benchmarkSource{strings.NewReader(c.text)}
		query := Query{Text: c.pattern}
		var first int64 = -1
		if len(c.want) > 0 {
			first = c.want[0]
		}
		r, err := FindFrom(context.Background(), source, query, 0, 0, false, true)
		if err != nil || r.Found != (first >= 0) || r.Found && r.Offset != first {
			t.Errorf("%q on %q: FindFrom %+v, %v; want %d", c.pattern, c.text, r, err, first)
		}
		var walked []int64
		if err := Walk(context.Background(), source, query, 0, source.Len(), func(s, _ int64) bool {
			walked = append(walked, s)
			return true
		}); err != nil || len(walked) != len(c.want) {
			t.Errorf("%q on %q: Walk %v, %v; want %v", c.pattern, c.text, walked, err, c.want)
		}
		for _, workers := range []int{1, 3} {
			for _, noWrap := range []bool{false, true} {
				options := Options{ChunkSize: 4, Workers: workers, NoWrap: noWrap}
				r, err := FindParallel(context.Background(), source, query, 0, 0, false, true, options)
				if err != nil || r.Found != (first >= 0) || r.Found && r.Offset != first {
					t.Errorf("%q on %q: FindParallel workers=%d nowrap=%v %+v, %v; want %d", c.pattern, c.text, workers, noWrap, r, err, first)
				}
			}
			options := Options{ChunkSize: 4, Workers: workers, NoWrap: true}
			r, err := findNoWrap(context.Background(), source, query, 0, 0, false, true, options)
			if err != nil || r.Found != (first >= 0) || r.Found && r.Offset != first {
				t.Errorf("%q on %q: findNoWrap workers=%d %+v, %v; want %d", c.pattern, c.text, workers, r, err, first)
			}
			chunks, err := UpdateChunks(context.Background(), source, Chunks{}, 0, source.Len(), Options{Query: query, ChunkSize: 4, Workers: workers})
			if err != nil || chunks.Total() != int64(len(c.want)) {
				t.Errorf("%q on %q: UpdateChunks total %d, %v; want %d", c.pattern, c.text, chunks.Total(), err, len(c.want))
			}
		}
	}
}
