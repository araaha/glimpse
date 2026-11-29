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
	// The last terminators in the window let a string escape be judged without
	// scanning to the newline, so a line of many introducers costs little.
	ends := terminators{
		st:  lastST(buffer, 0x1b, '\\'),
		c1:  lastST(buffer, 0xc2, 0x9c),
		bel: bytes.LastIndexByte(buffer, 7),
	}
	for _, lead := range [...]byte{0x1b, 0xc2} {
		for i := 0; i < len(buffer); i++ {
			skip := bytes.IndexByte(buffer[i:], lead)
			if skip < 0 {
				break
			}
			i += skip
			if lo+int64(i) >= p-1 {
				break
			}
			swallows, decode := swallowsNewline(buffer, i, ends)
			if decode {
				token, err := content.NewPlainReader(source, lo+int64(i), p+1).Next()
				if err != nil {
					continue
				}
				swallows = token.Start < p && token.End >= p
			}
			if swallows {
				return false, nil
			}
		}
	}
	return true, nil
}

// lastST returns the index of the last two-byte string terminator, lead then
// second, or -1.
func lastST(buffer []byte, lead, second byte) int {
	for end := len(buffer); end > 0; {
		j := bytes.LastIndexByte(buffer[:end], second)
		if j < 0 {
			return -1
		}
		if j > 0 && buffer[j-1] == lead {
			return j - 1
		}
		end = j
	}
	return -1
}

// terminators holds the index of the last ESC \, C1 ST and BEL in a window, or -1.
type terminators struct{ st, c1, bel int }

// swallowsNewline decides without a reader whether the escape that may begin at
// buffer[i] covers the final byte of buffer, the raw newline. CSI and string
// escapes, the only ones that can be long, are scanned directly, so SGR-heavy
// text costs a few bytes per sequence; decode reports any other introducer,
// which is short and left to the reader.
func swallowsNewline(buffer []byte, i int, ends terminators) (swallows, decode bool) {
	var introducer byte
	const skip = 2 // the introducer, ESC x or a two-byte C1
	if buffer[i] == 0x1b {
		if i+1 >= len(buffer) {
			return false, false
		}
		introducer = buffer[i+1]
	} else {
		if i+1 >= len(buffer) {
			return false, false
		}
		switch buffer[i+1] {
		case 0x9b:
			introducer = '['
		case 0x9d:
			introducer = ']'
		case 0x90:
			introducer = 'P'
		case 0x98:
			introducer = 'X'
		case 0x9e:
			introducer = '^'
		case 0x9f:
			introducer = '_'
		default:
			return false, false // a plain character
		}
	}
	last := len(buffer) - 1 // the newline
	body := i + skip
	switch introducer {
	case '[':
		// Token ends at the first byte that is not a parameter or
		// intermediate byte, or after MaxCSIBytes of them.
		if last-body >= content.MaxCSIBytes {
			return false, false
		}
		for k := body; k < last; k++ {
			if buffer[k] < 0x20 || buffer[k] > 0x3f {
				return false, false
			}
		}
		return true, false
	case ']', 'P', 'X', '^', '_':
		// Ends at ST (ESC \ or C1), or BEL for OSC, or after MaxEscapeBytes.
		if last-body >= content.MaxEscapeBytes {
			return false, false
		}
		// A terminator at or after body ends the escape before the newline.
		if ends.st >= body || ends.c1 >= body || introducer == ']' && ends.bel >= body {
			return false, false
		}
		return true, false
	}
	return false, len(buffer)-i <= 24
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
