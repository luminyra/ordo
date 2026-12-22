package ordo

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func TestEncodingKnownVectors(t *testing.T) {
	for _, tc := range []struct {
		id     int64
		base32 string
		base62 string
	}{
		{0, "0000000000000", "00000000000"},
		{1, "0000000000001", "00000000001"},
		{31, "000000000000z", "0000000000V"},
		{32, "0000000000010", "0000000000W"},
		{61, "000000000001x", "0000000000z"},
		{62, "000000000001y", "00000000010"},
		{125876935065612295, "03fsmcz800c07", "09IW61wSHJ9"},
		{math.MaxInt64, "7zzzzzzzzzzzz", "AzL8n0Y58m7"},
	} {
		for _, enc := range []struct {
			name string
			e    Encoding
			want string
		}{
			{"zero", Encoding{}, tc.base32},
			{"base32", Base32, tc.base32},
			{"base62", Base62, tc.base62},
		} {
			got, err := enc.e.Encode(tc.id)
			if err != nil {
				t.Fatalf("%s.Encode(%d): %v", enc.name, tc.id, err)
			}
			if got != enc.want {
				t.Errorf("%s.Encode(%d) = %q, want %q", enc.name, tc.id, got, enc.want)
			}
			decoded, err := enc.e.Decode(got)
			if err != nil {
				t.Fatalf("%s.Decode(%q): %v", enc.name, got, err)
			}
			if decoded != tc.id {
				t.Errorf("%s.Decode(%q) = %d, want %d", enc.name, got, decoded, tc.id)
			}
		}
	}
}

func TestEncodingRoundTripAndOrder(t *testing.T) {
	msg32, err := Base32.WithPrefix("msg")
	if err != nil {
		t.Fatal(err)
	}
	msg62, err := Base62.WithPrefix("chat_msg")
	if err != nil {
		t.Fatal(err)
	}

	// Strictly ascending test values across the entire non-negative int64 range.
	ids := []int64{
		0, 1, 2, 7, 8, 31, 32, 33, 61, 62, 63,
		1023, 1024, 4095, 4096,
		1<<20 - 1, 1 << 20,
		1<<32 - 1, 1 << 32,
		1<<53 - 1, 1 << 53, 1<<53 + 1,
		125876935065612295,
		1<<60 - 1, 1 << 60,
		math.MaxInt64 - 62, math.MaxInt64 - 1, math.MaxInt64,
	}

	for _, enc := range []Encoding{Base32, Base62, msg32, msg62} {
		var prev string
		for i, id := range ids {
			s, err := enc.Encode(id)
			if err != nil {
				t.Fatalf("Encode(%d): %v", id, err)
			}
			if len(s) != enc.Len() {
				t.Fatalf("len(Encode(%d)) = %d, want %d", id, len(s), enc.Len())
			}
			if i > 0 && !(prev < s) {
				t.Fatalf("order violated: %q (for %d) >= %q (for %d)", prev, ids[i-1], s, id)
			}
			prev = s

			got, err := enc.Decode(s)
			if err != nil {
				t.Fatalf("Decode(%q): %v", s, err)
			}
			if got != id {
				t.Fatalf("Decode(%q) = %d, want %d", s, got, id)
			}

			buf, err := enc.AppendEncode([]byte("id="), id)
			if err != nil {
				t.Fatalf("AppendEncode(%d): %v", id, err)
			}
			if string(buf) != "id="+s {
				t.Fatalf("AppendEncode(%d) = %q, want %q", id, buf, "id="+s)
			}
		}
	}
}

func TestEncodingGeneratorOrder(t *testing.T) {
	gen := newTestGenerator(t, GeneratorConfig{})
	defer gen.Close(t.Context())

	msg32, err := Base32.WithPrefix("msg")
	if err != nil {
		t.Fatal(err)
	}
	var prev32, prev62, prevMsg string
	for i := range 500 {
		id, err := gen.Next()
		if err != nil {
			t.Fatal(err)
		}
		s32, err := Base32.Encode(id)
		if err != nil {
			t.Fatal(err)
		}
		s62, err := Base62.Encode(id)
		if err != nil {
			t.Fatal(err)
		}
		sMsg, err := msg32.Encode(id)
		if err != nil {
			t.Fatal(err)
		}
		if i > 0 {
			if !(prev32 < s32) || !(prev62 < s62) || !(prevMsg < sMsg) {
				t.Fatalf("step %d: order not preserved", i)
			}
		}
		prev32, prev62, prevMsg = s32, s62, sMsg
	}
}

func TestEncodingNegativeID(t *testing.T) {
	msg32, err := Base32.WithPrefix("msg")
	if err != nil {
		t.Fatal(err)
	}
	for _, enc := range []Encoding{Base32, Base62, msg32} {
		for _, id := range []int64{-1, -42, math.MinInt64} {
			if s, err := enc.Encode(id); !errors.Is(err, ErrInvalidID) || s != "" {
				t.Errorf("Encode(%d) = %q, %v; want ErrInvalidID", id, s, err)
			}
			dst := []byte("keep:")
			got, err := enc.AppendEncode(dst, id)
			if !errors.Is(err, ErrInvalidID) || string(got) != "keep:" {
				t.Errorf("AppendEncode(%d) = %q, %v; want unchanged dst and ErrInvalidID", id, got, err)
			}
		}
	}
}

func TestEncodingDecodeErrors(t *testing.T) {
	t.Run("base32", func(t *testing.T) {
		bad := []string{
			"",
			"0",
			"000000000000",   // 12 chars (too short)
			"00000000000000", // 14 chars (too long)
			"000000000000A",  // uppercase rejected
			"7ZZZZZZZZZZZZ",  // uppercase rejected
			"000000000000i",  // excluded Crockford letter
			"000000000000l",  // excluded Crockford letter
			"000000000000o",  // excluded Crockford letter
			"000000000000u",  // excluded Crockford letter
			"000000000000-",  // punctuation
			"000000000000_",  // underscore
			"000000000000 ",  // space
			"000000000000\x00",
			"00000000000\xc3\xa9", // non-ASCII UTF-8 (13 bytes)
			"8000000000000",       // MaxInt64 + 1 (overflow)
			"f000000000000",       // overflow
			"zzzzzzzzzzzzz",       // overflow
		}
		for _, s := range bad {
			if id, err := Base32.Decode(s); !errors.Is(err, ErrInvalidID) || id != 0 {
				t.Errorf("Base32.Decode(%q) = %d, %v; want 0, ErrInvalidID", s, id, err)
			}
		}
	})

	t.Run("base62", func(t *testing.T) {
		bad := []string{
			"",
			"0",
			"0000000000",   // 10 chars (too short)
			"000000000000", // 12 chars (too long)
			"0000000000-",  // punctuation
			"0000000000_",  // underscore
			"0000000000 ",  // space
			"0000000000\x00",
			"000000000\xc3\xa9", // non-ASCII UTF-8 (11 bytes)
			"AzL8n0Y58m8",       // MaxInt64 + 1 (exact overflow boundary)
			"AzL8n0Y58n0",       // v > maxBase62Mul
			"B0000000000",       // overflow
			"zzzzzzzzzzz",       // exceeds uint64
		}
		for _, s := range bad {
			if id, err := Base62.Decode(s); !errors.Is(err, ErrInvalidID) || id != 0 {
				t.Errorf("Base62.Decode(%q) = %d, %v; want 0, ErrInvalidID", s, id, err)
			}
		}
	})

	t.Run("prefixed", func(t *testing.T) {
		msg32, err := Base32.WithPrefix("msg")
		if err != nil {
			t.Fatal(err)
		}
		bad := []string{
			"",
			"msg",
			"msg_",
			"msg_000",
			"msg_00000000000000",
			"msg-0000000000000",
			"msg0000000000000",
			"usr_0000000000000",
			"MSG_0000000000000",
			"0000000000000",
			"msg_8000000000000",
			"msg_000000000000o",
		}
		for _, s := range bad {
			if id, err := msg32.Decode(s); !errors.Is(err, ErrInvalidID) || id != 0 {
				t.Errorf("msg32.Decode(%q) = %d, %v; want 0, ErrInvalidID", s, id, err)
			}
		}
		if _, err := Base32.Decode("msg_0000000000000"); !errors.Is(err, ErrInvalidID) {
			t.Errorf("unprefixed Base32 accepted prefixed string: %v", err)
		}
	})
}

func TestEncodingWithPrefix(t *testing.T) {
	for _, prefix := range []string{"m", "msg", "conv", "v2", "chat_msg", "Org_2", "a_b_c"} {
		e32, err := Base32.WithPrefix(prefix)
		if err != nil {
			t.Fatalf("Base32.WithPrefix(%q): %v", prefix, err)
		}
		if e32.Prefix() != prefix || e32.Len() != len(prefix)+1+13 {
			t.Errorf("Base32(%q): Prefix=%q Len=%d", prefix, e32.Prefix(), e32.Len())
		}
		e62, err := Base62.WithPrefix(prefix)
		if err != nil {
			t.Fatalf("Base62.WithPrefix(%q): %v", prefix, err)
		}
		if e62.Prefix() != prefix || e62.Len() != len(prefix)+1+11 {
			t.Errorf("Base62(%q): Prefix=%q Len=%d", prefix, e62.Prefix(), e62.Len())
		}
	}

	// Replacing a prefix preserves the base encoding and leaves the original unchanged.
	msg, err := Base62.WithPrefix("msg")
	if err != nil {
		t.Fatal(err)
	}
	usr, err := msg.WithPrefix("usr")
	if err != nil {
		t.Fatal(err)
	}
	if msg.Prefix() != "msg" || usr.Prefix() != "usr" || usr.Len() != 15 {
		t.Fatalf("msg=%q usr=%q len=%d", msg.Prefix(), usr.Prefix(), usr.Len())
	}

	for _, bad := range []string{"", "_", "_msg", "msg_", "1msg", "msg-1", "msg/1", "msg 1", "msg.1", "é"} {
		_, err := Base32.WithPrefix(bad)
		if err == nil || !strings.Contains(err.Error(), "invalid prefix") {
			t.Errorf("WithPrefix(%q) = %v, want invalid prefix error", bad, err)
		}
	}
}

func TestEncodingAllocs(t *testing.T) {
	msg32, err := Base32.WithPrefix("msg")
	if err != nil {
		t.Fatal(err)
	}
	msg62, err := Base62.WithPrefix("msg")
	if err != nil {
		t.Fatal(err)
	}
	const id int64 = 125876935065612295

	for _, enc := range []Encoding{Base32, Base62, msg32, msg62} {
		buf := make([]byte, 0, enc.Len())
		allocs := testing.AllocsPerRun(100, func() {
			var err error
			buf, err = enc.AppendEncode(buf[:0], id)
			if err != nil {
				t.Fatal(err)
			}
		})
		if allocs != 0 {
			t.Errorf("AppendEncode(prefix=%q) allocs = %v, want 0", enc.Prefix(), allocs)
		}

		allocs = testing.AllocsPerRun(100, func() {
			got, err := enc.Decode(string(buf))
			if err != nil || got != id {
				t.Fatalf("Decode = %d, %v", got, err)
			}
		})
		if allocs != 0 {
			t.Errorf("Decode(string(buf), prefix=%q) allocs = %v, want 0", enc.Prefix(), allocs)
		}
	}
}

func FuzzEncoding(f *testing.F) {
	f.Add(int64(0), "0000000000000")
	f.Add(int64(math.MaxInt64), "7zzzzzzzzzzzz")
	f.Add(int64(125876935065612295), "AzL8n0Y58m7")
	f.Add(int64(-1), "AzL8n0Y58m8")
	f.Add(int64(42), "msg_000000000001a")

	msg32, err := Base32.WithPrefix("msg")
	if err != nil {
		f.Fatal(err)
	}
	msg62, err := Base62.WithPrefix("msg")
	if err != nil {
		f.Fatal(err)
	}
	encodings := []Encoding{Base32, Base62, msg32, msg62}

	f.Fuzz(func(t *testing.T, id int64, s string) {
		for _, enc := range encodings {
			encoded, err := enc.Encode(id)
			if id < 0 {
				if !errors.Is(err, ErrInvalidID) {
					t.Fatalf("Encode(%d) = %v, want ErrInvalidID", id, err)
				}
			} else {
				if err != nil {
					t.Fatalf("Encode(%d): %v", id, err)
				}
				if len(encoded) != enc.Len() {
					t.Fatalf("len(Encode(%d)) = %d, want %d", id, len(encoded), enc.Len())
				}
				got, err := enc.Decode(encoded)
				if err != nil || got != id {
					t.Fatalf("round-trip %d -> %q -> %d, %v", id, encoded, got, err)
				}
			}

			// Canonical bijection: any string Decode accepts must encode back verbatim.
			if decoded, err := enc.Decode(s); err == nil {
				if decoded < 0 {
					t.Fatalf("Decode(%q) returned negative ID %d", s, decoded)
				}
				reencoded, err := enc.Encode(decoded)
				if err != nil || reencoded != s {
					t.Fatalf("Decode(%q) = %d, Encode = %q (%v)", s, decoded, reencoded, err)
				}
			} else if !errors.Is(err, ErrInvalidID) {
				t.Fatalf("Decode(%q) error %v does not wrap ErrInvalidID", s, err)
			}
		}
	})
}
