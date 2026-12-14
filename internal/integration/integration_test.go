// Package integration runs ordo.SQLStore against real databases. It is a
// separate module so that the drivers stay out of ordo's dependencies; run
// it with make integration.
package integration

import (
	"context"
	"database/sql"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/ordo"
	_ "modernc.org/sqlite"
)

func TestIntegrationSQLite(t *testing.T) {
	dsn := "file:" + filepath.Join(t.TempDir(), "ordo.sqlite") + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"
	db := open(t, "sqlite", dsn)
	run(t, db, "ordo_seq")
	run(t, db, "main.message_seq")
}

func TestIntegrationPostgres(t *testing.T) {
	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		t.Skip("POSTGRES_DSN is not set")
	}
	db := open(t, "pgx", dsn)
	if _, err := db.Exec("CREATE SCHEMA IF NOT EXISTS chat"); err != nil {
		t.Fatal(err)
	}
	run(t, db, "ordo_seq")
	run(t, db, "chat.message_seq")
}

func open(t *testing.T, driver, dsn string) *sql.DB {
	t.Helper()
	db, err := sql.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func run(t *testing.T, db *sql.DB, table string) {
	t.Run(table, func(t *testing.T) {
		ctx := t.Context()
		store, err := ordo.NewSQLStore(db, table)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 { // idempotent
			if err := store.CreateTable(ctx); err != nil {
				t.Fatal(err)
			}
		}
		t.Run("reserve", func(t *testing.T) {
			for _, step := range []struct{ n, want int64 }{{10, 10}, {15, 25}} {
				got, err := store.Reserve(ctx, "reserve", step.n)
				if err != nil || got != step.want {
					t.Fatalf("Reserve(%d) = %d, %v, want %d", step.n, got, err, step.want)
				}
			}
			got, err := store.Reserve(ctx, "reserve", 5)
			if err != nil || got != 30 {
				t.Fatalf("Reserve = %d, %v, want 30", got, err)
			}
			got, err = store.Reserve(ctx, "other", 7)
			if err != nil || got != 7 {
				t.Fatalf("Reserve of another key = %d, %v, want 7", got, err)
			}
		})
		t.Run("overflow", func(t *testing.T) {
			if _, err := store.Reserve(ctx, "overflow", math.MaxInt64); err != nil {
				t.Fatal(err)
			}
			if got, err := store.Reserve(ctx, "overflow", 1); err == nil {
				t.Fatalf("Reserve past MaxInt64 = %d, want an error", got)
			}
		})
		t.Run("sequencers", func(t *testing.T) {
			sequencers(t, store)
		})
	})
}

// sequencers shares one store between several Sequencers, as separate
// processes would, and checks that no number of a key is handed out twice.
func sequencers(t *testing.T, store ordo.Store) {
	const nodes, workers, each = 3, 4, 300
	keys := []string{"conversation:1", "conversation:2"}
	var mu sync.Mutex
	seen := map[string]map[int64]bool{}
	for _, k := range keys {
		seen[k] = map[int64]bool{}
	}
	var wg sync.WaitGroup
	for range nodes {
		s, err := ordo.NewSequencer(store, ordo.SequencerConfig{Block: 50})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		for w := range workers {
			wg.Go(func() {
				last := map[string]int64{}
				for i := range each {
					key := keys[(w+i)%len(keys)]
					n, err := s.Next(context.Background(), key)
					if err != nil {
						t.Error(err)
						return
					}
					if n <= last[key] {
						t.Errorf("%s: %d after %d", key, n, last[key])
					}
					last[key] = n
					mu.Lock()
					if seen[key][n] {
						t.Errorf("%s: duplicate %d", key, n)
					}
					seen[key][n] = true
					mu.Unlock()
				}
			})
		}
	}
	wg.Wait()
	for _, k := range keys {
		if got := len(seen[k]); got != nodes*workers*each/len(keys) {
			t.Errorf("%s: %d numbers", k, got)
		}
	}
}
