package ordo

import (
	"fmt"
	"log/slog"
	"math"
	"strings"

	"github.com/luminyra/errs"
)

type encodingKind uint8

const (
	encodingBase32 encodingKind = iota
	encodingBase62
)

const (
	// base32Alphabet is lowercase Crockford Base32: 0-9 and a-z without i, l,
	// o and u. Characters are in strictly ascending ASCII order.
	base32Alphabet = "0123456789abcdefghjkmnpqrstvwxyz"
	base32Len      = 13

	// base62Alphabet is 0-9, A-Z, a-z in strictly ascending ASCII order.
	base62Alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	base62Len      = 11

	invalidDigit = 0xff

	maxBase62Mul = uint64(math.MaxInt64) / 62
	maxBase62Rem = uint64(math.MaxInt64) % 62
)

var (
	base32Decode = makeDecodeTable(base32Alphabet)
	base62Decode = makeDecodeTable(base62Alphabet)
)

func makeDecodeTable(alphabet string) [256]byte {
	var table [256]byte
	for i := range table {
		table[i] = invalidDigit
	}
	for i := range len(alphabet) {
		table[alphabet[i]] = byte(i)
	}
	return table
}

// Encoding encodes non-negative int64 IDs as fixed-width, URL-safe,
// lexicographically ordered strings and decodes them back. For any two IDs
// a and b in [0, math.MaxInt64], a < b if and only if Encode(a) < Encode(b).
//
// Two encodings are provided: [Base32] (13-character lowercase Crockford
// Base32, case-safe and free of ambiguous letters) and [Base62]
// (11-character alphanumeric 0-9A-Za-z, the shortest alphanumeric form).
// The zero value is [Base32].
//
// Use [Encoding.WithPrefix] to attach a resource prefix such as "msg",
// producing strings like "msg_03fsmcz800c07". Prefixed strings still sort
// in the same order as their IDs.
//
// An Encoding is a plain value and safe to copy and use concurrently.
type Encoding struct {
	kind   encodingKind
	prefix string
}

var (
	// Base32 encodes non-negative int64 IDs as 13-character lowercase
	// Crockford Base32 strings (0-9 and a-z without i, l, o, u). Strings
	// sort in the same order as their IDs and stay unambiguous in URLs and
	// case-insensitive contexts.
	Base32 = Encoding{kind: encodingBase32}

	// Base62 encodes non-negative int64 IDs as 11-character alphanumeric
	// strings (0-9, A-Z, a-z). Strings sort in the same order as their IDs
	// under case-sensitive ASCII order and are the shortest alphanumeric
	// form.
	Base62 = Encoding{kind: encodingBase62}
)

// WithPrefix returns a copy of e that prepends prefix and an underscore
// separator ("prefix_<encoded>") when encoding and requires the same prefix
// when decoding.
//
// A prefix must start with an ASCII letter, end with an ASCII letter or
// digit, and contain only ASCII letters, digits and underscores.
func (e Encoding) WithPrefix(prefix string) (Encoding, error) {
	if !validPrefix(prefix) {
		return Encoding{}, errs.New(fmt.Sprintf("ordo: invalid prefix %q", prefix))
	}
	return Encoding{kind: e.kind, prefix: prefix}, nil
}

// Prefix returns the encoding's prefix, or "" if unprefixed.
func (e Encoding) Prefix() string { return e.prefix }

// Len returns the byte length of every string produced by e, including the
// prefix and underscore separator when prefixed.
func (e Encoding) Len() int {
	n := e.rawLen()
	if e.prefix != "" {
		n += len(e.prefix) + 1
	}
	return n
}

func (e Encoding) rawLen() int {
	if e.kind == encodingBase62 {
		return base62Len
	}
	return base32Len
}

// Encode encodes id as a fixed-width string. It fails with [ErrInvalidID]
// if id is negative.
func (e Encoding) Encode(id int64) (string, error) {
	if id < 0 {
		return "", errs.Wrap(ErrInvalidID, "", slog.String("reason", "negative"), slog.Int64("id", id))
	}
	var b strings.Builder
	b.Grow(e.Len())
	if e.prefix != "" {
		b.WriteString(e.prefix)
		b.WriteByte('_')
	}
	var buf [base32Len]byte
	b.Write(buf[:encodeRaw(&buf, e.kind, uint64(id))])
	return b.String(), nil
}

// AppendEncode appends the encoded form of id to dst and returns the
// extended slice. It makes no allocations when dst has at least [Encoding.Len]
// bytes of spare capacity. It fails with [ErrInvalidID] and returns dst
// unchanged if id is negative.
func (e Encoding) AppendEncode(dst []byte, id int64) ([]byte, error) {
	if id < 0 {
		return dst, errs.Wrap(ErrInvalidID, "", slog.String("reason", "negative"), slog.Int64("id", id))
	}
	if e.prefix != "" {
		dst = append(dst, e.prefix...)
		dst = append(dst, '_')
	}
	var buf [base32Len]byte
	return append(dst, buf[:encodeRaw(&buf, e.kind, uint64(id))]...), nil
}

// Decode parses a string produced by e back into its non-negative int64 ID.
// Decoding is strict: it fails with [ErrInvalidID] if the prefix does not
// match, the length is wrong, any character is outside the canonical
// alphabet or the value exceeds the largest int64.
func (e Encoding) Decode(s string) (int64, error) {
	raw := s
	if e.prefix != "" {
		rest, ok := strings.CutPrefix(s, e.prefix)
		if !ok || len(rest) == 0 || rest[0] != '_' {
			return 0, errs.Wrap(ErrInvalidID, "", slog.String("reason", "prefix"), slog.String("prefix", e.prefix))
		}
		raw = rest[1:]
	}
	if len(raw) != e.rawLen() {
		return 0, errs.Wrap(ErrInvalidID, "", slog.String("reason", "length"), slog.Int("got", len(s)), slog.Int("want", e.Len()))
	}
	if e.kind == encodingBase62 {
		return decodeBase62(raw)
	}
	return decodeBase32(raw)
}

func encodeRaw(buf *[base32Len]byte, kind encodingKind, u uint64) int {
	if kind == encodingBase62 {
		for i := base62Len - 1; i >= 0; i-- {
			buf[i] = base62Alphabet[u%62]
			u /= 62
		}
		return base62Len
	}
	buf[0] = base32Alphabet[u>>60]
	buf[1] = base32Alphabet[(u>>55)&31]
	buf[2] = base32Alphabet[(u>>50)&31]
	buf[3] = base32Alphabet[(u>>45)&31]
	buf[4] = base32Alphabet[(u>>40)&31]
	buf[5] = base32Alphabet[(u>>35)&31]
	buf[6] = base32Alphabet[(u>>30)&31]
	buf[7] = base32Alphabet[(u>>25)&31]
	buf[8] = base32Alphabet[(u>>20)&31]
	buf[9] = base32Alphabet[(u>>15)&31]
	buf[10] = base32Alphabet[(u>>10)&31]
	buf[11] = base32Alphabet[(u>>5)&31]
	buf[12] = base32Alphabet[u&31]
	return base32Len
}

func decodeBase32(s string) (int64, error) {
	var v uint64
	for i := range base32Len {
		d := base32Decode[s[i]]
		if d == invalidDigit {
			return 0, errs.Wrap(ErrInvalidID, "", slog.String("reason", "character"), slog.Int("index", i))
		}
		if i == 0 && d > 7 {
			return 0, errs.Wrap(ErrInvalidID, "", slog.String("reason", "overflow"))
		}
		v = v<<5 | uint64(d)
	}
	return int64(v), nil
}

func decodeBase62(s string) (int64, error) {
	var v uint64
	for i := range base62Len {
		d := base62Decode[s[i]]
		if d == invalidDigit {
			return 0, errs.Wrap(ErrInvalidID, "", slog.String("reason", "character"), slog.Int("index", i))
		}
		if v > maxBase62Mul || (v == maxBase62Mul && uint64(d) > maxBase62Rem) {
			return 0, errs.Wrap(ErrInvalidID, "", slog.String("reason", "overflow"))
		}
		v = v*62 + uint64(d)
	}
	return int64(v), nil
}

func validPrefix(s string) bool {
	if len(s) == 0 || !isASCIILetter(s[0]) || !isASCIIAlnum(s[len(s)-1]) {
		return false
	}
	for i := 1; i < len(s)-1; i++ {
		c := s[i]
		if !isASCIIAlnum(c) && c != '_' {
			return false
		}
	}
	return true
}

func isASCIILetter(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isASCIIAlnum(c byte) bool {
	return isASCIILetter(c) || (c >= '0' && c <= '9')
}
