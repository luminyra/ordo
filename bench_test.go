package ordo_test

import (
	"context"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/luminyra/ordo"
)

func BenchmarkGeneratorNext(b *testing.B) {
	gen, err := ordo.NewGenerator(context.Background(), ordo.StaticNode(1), ordo.GeneratorConfig{})
	if err != nil {
		b.Fatal(err)
	}
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := gen.Next(); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkSequencerNext measures numbers served from memory. One key is the
// worst case for contention; many keys spread over shards and segments.
func BenchmarkSequencerNext(b *testing.B) {
	for _, keys := range []int{1, 1024} {
		b.Run("keys="+strconv.Itoa(keys), func(b *testing.B) {
			seqs, err := ordo.NewSequencer(&ordo.MemoryStore{}, ordo.SequencerConfig{})
			if err != nil {
				b.Fatal(err)
			}
			defer seqs.Close()
			names := make([]string, keys)
			for i := range names {
				names[i] = "conversation:" + strconv.Itoa(i)
			}
			var worker atomic.Int64
			ctx := context.Background()
			b.RunParallel(func(pb *testing.PB) {
				i := int(worker.Add(1)) * 7919
				for pb.Next() {
					if _, err := seqs.Next(ctx, names[i%keys]); err != nil {
						b.Fatal(err)
					}
					i++
				}
			})
		})
	}
}

func BenchmarkEncoding(b *testing.B) {
	msg32, err := ordo.Base32.WithPrefix("msg")
	if err != nil {
		b.Fatal(err)
	}
	const id int64 = 125876935065612295

	for _, tc := range []struct {
		name string
		enc  ordo.Encoding
	}{
		{"base32", ordo.Base32},
		{"base62", ordo.Base62},
		{"base32_prefix", msg32},
	} {
		encoded, err := tc.enc.Encode(id)
		if err != nil {
			b.Fatal(err)
		}
		b.Run(tc.name+"/Encode", func(b *testing.B) {
			for b.Loop() {
				if _, err := tc.enc.Encode(id); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(tc.name+"/AppendEncode", func(b *testing.B) {
			buf := make([]byte, 0, tc.enc.Len())
			for b.Loop() {
				if _, err := tc.enc.AppendEncode(buf[:0], id); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run(tc.name+"/Decode", func(b *testing.B) {
			for b.Loop() {
				if _, err := tc.enc.Decode(encoded); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
