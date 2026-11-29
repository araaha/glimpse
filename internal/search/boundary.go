package search

import (
	"bytes"
	"context"
	"errors"
	"io"

	"github.com/araaha/glimpse/internal/content"
)

// validStart reports whether p, just after a raw newline, starts a token: no
// escape token that begins before p swallows the newline. The decoder can hide
// a newline inside a truncated or string escape, so a raw newline alone is not
// a safe restart point. base is the lowest offset that may be read.
func validStart(source Source, base, p int64) (bool, error) {
	lo := max(base, p-content.MaxEscapeBytes-2)
	if p-1 <= lo {
		return true, nil
	}
	buffer := make([]byte, p-lo)
	n, err := source.ReadAt(buffer, lo)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	buffer = buffer[:n]
	if bytes.IndexByte(buffer, 0x1b) < 0 && bytes.IndexByte(buffer, 0xc2) < 0 {
		return true, nil
	}
	for i, b := range buffer {
		e := lo + int64(i)
		if (b != 0x1b && b != 0xc2) || e >= p-1 {
			continue
		}
		token, err := content.NewPlainReader(source, e, p+1).Next()
		if err != nil {
			continue
		}
		if token.Start < p && token.End >= p {
			return false, nil
		}
	}
	return true, nil
}

// PrevLineStart returns the offset after the last validated raw newline in
// [base, from), or base if there is none. Each byte is read about once.
func PrevLineStart(ctx context.Context, source Source, base, from int64) (int64, error) {
	size := int64(4 << 10)
	buffer := make([]byte, size)
	for hi := from; hi > base; {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		lo := max(base, hi-size)
		n, err := source.ReadAt(buffer[:hi-lo], lo)
		if err != nil && !errors.Is(err, io.EOF) {
			return 0, err
		}
		if int64(n) < hi-lo {
			return 0, io.ErrUnexpectedEOF
		}
		for end := int(hi - lo); end > 0; {
			i := bytes.LastIndexByte(buffer[:end], '\n')
			if i < 0 {
				break
			}
			p := lo + int64(i) + 1
			if ok, err := validStart(source, base, p); err != nil {
				return 0, err
			} else if ok {
				return p, nil
			}
			end = i
		}
		hi = lo
		if size < 64<<10 {
			size <<= 2
			buffer = make([]byte, size)
		}
	}
	return base, nil
}

// nextLineStart is lineStart restricted to validated boundaries.
func nextLineStart(ctx context.Context, source Source, from, end int64) (int64, error) {
	base := sourceStart(source)
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		p, err := lineStart(source, from, end)
		if err != nil || p < 0 {
			return p, err
		}
		if ok, err := validStart(source, base, p); err != nil || ok {
			return p, err
		}
		from = p
	}
}
