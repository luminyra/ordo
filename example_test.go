package ordo_test

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"time"

	"github.com/luminyra/ordo"
)

func Example() {
	ctx := context.Background()
	store := &ordo.MemoryStore{} // use an ordo.SQLStore in production
	seqs, err := ordo.NewSequencer(store, ordo.SequencerConfig{})
	if err != nil {
		log.Fatal(err)
	}
	defer seqs.Close()

	for range 3 {
		seq, err := seqs.Next(ctx, "conversation:42")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println("conversation:42", seq)
	}
	seq, _ := seqs.Next(ctx, "conversation:7")
	fmt.Println("conversation:7", seq)
	// Output:
	// conversation:42 1
	// conversation:42 2
	// conversation:42 3
	// conversation:7 1
}

func ExampleGenerator() {
	ctx := context.Background()
	gen, err := ordo.NewGenerator(ctx, ordo.StaticNode(3), ordo.GeneratorConfig{})
	if err != nil {
		log.Fatal(err)
	}
	defer gen.Close(ctx)

	a, _ := gen.Next()
	b, _ := gen.Next()
	parts := gen.Layout().Decompose(b)
	fmt.Println(a < b, parts.Node, time.Since(parts.Time) < time.Minute)
	// Output: true 3 true
}

func ExampleLayout_Decompose() {
	var layout ordo.Layout // the default layout
	p := layout.Decompose(125876935065612295)
	fmt.Println(p.Time.Format(time.RFC3339Nano), p.Node, p.Seq)

	// The IDs created since a time are those at or above FirstAt.
	since := time.Date(2026, time.December, 14, 0, 0, 0, 0, time.UTC)
	fmt.Println(125876935065612295 >= layout.FirstAt(since))
	// Output:
	// 2026-12-14T08:30:00Z 3 7
	// true
}

func ExampleEncoding() {
	const id int64 = 125876935065612295

	b32, err := ordo.Base32.Encode(id)
	if err != nil {
		log.Fatal(err)
	}
	b62, err := ordo.Base62.Encode(id)
	if err != nil {
		log.Fatal(err)
	}
	got, err := ordo.Base32.Decode(b32)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(b32, b62, got == id)
	// Output: 03fsmcz800c07 09IW61wSHJ9 true
}

func ExampleEncoding_WithPrefix() {
	msgID, err := ordo.Base32.WithPrefix("msg")
	if err != nil {
		log.Fatal(err)
	}
	a, _ := msgID.Encode(125876935065612295)
	b, _ := msgID.Encode(125876935065612296)
	decoded, err := msgID.Decode(a)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(a, a < b, decoded)
	// Output: msg_03fsmcz800c07 true 125876935065612295
}

func ExampleStaticNode() {
	_, err := ordo.NewGenerator(context.Background(), ordo.StaticNode(1024), ordo.GeneratorConfig{})
	fmt.Println(err)
	// Output: ordo: acquire node: ordo: static node 1024 outside [0, 1023]
}

func ExampleNodeSource() {
	// A lease-based source closes Done when it loses the lease, so the
	// generator stops before another process can take the same node ID.
	lost := make(chan struct{})
	lease := func(ctx context.Context, maxNode int64) (ordo.Lease, error) {
		// Claim a free node ID in a shared store here.
		return ordo.Lease{
			Node: 17,
			Done: lost,
			Release: func(context.Context) error {
				fmt.Println("released node 17")
				return nil
			},
		}, nil
	}
	ctx := context.Background()
	gen, err := ordo.NewGenerator(ctx, lease, ordo.GeneratorConfig{})
	if err != nil {
		log.Fatal(err)
	}
	close(lost)
	_, err = gen.Next()
	fmt.Println(err)
	gen.Close(ctx)
	// Output:
	// ordo: node lease lost
	// released node 17
}

func ExampleSequencer_NextN() {
	ctx := context.Background()
	seqs, _ := ordo.NewSequencer(&ordo.MemoryStore{}, ordo.SequencerConfig{})
	defer seqs.Close()

	first, _ := seqs.NextN(ctx, "conversation:42", 5) // a batch of five messages
	next, _ := seqs.Next(ctx, "conversation:42")
	fmt.Println(first, first+4, next)
	// Output: 1 5 6
}

func ExampleSequencer_restart() {
	ctx := context.Background()
	store := &ordo.MemoryStore{} // stands in for a durable store
	cfg := ordo.SequencerConfig{Block: 100}

	before, _ := ordo.NewSequencer(store, cfg)
	seq, _ := before.Next(ctx, "conversation:42")
	fmt.Println("before restart", seq)
	before.Close()

	// The rest of the first block is skipped, never reused.
	after, _ := ordo.NewSequencer(store, cfg)
	defer after.Close()
	seq, _ = after.Next(ctx, "conversation:42")
	fmt.Println("after restart", seq)
	// Output:
	// before restart 1
	// after restart 101
}

func ExampleSQLStore() {
	ctx := context.Background()
	// Open the database with a registered driver, such as pgx's "pgx".
	db, err := sql.Open("pgx", "postgres://localhost/chat")
	if err != nil {
		log.Fatal(err)
	}
	store, err := ordo.NewSQLStore(db, "chat.message_seq")
	if err != nil {
		log.Fatal(err)
	}
	if err := store.CreateTable(ctx); err != nil {
		log.Fatal(err)
	}
	seqs, err := ordo.NewSequencer(store, ordo.SequencerConfig{})
	if err != nil {
		log.Fatal(err)
	}
	defer seqs.Close()
	seq, err := seqs.Next(ctx, "conversation:42")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(seq)
}
