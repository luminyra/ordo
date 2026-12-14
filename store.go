package ordo

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strings"
	"sync"

	"github.com/luminyra/errs"
)

// MemoryStore is a [Store] that keeps high-water marks in memory, for tests
// and single-process programs that need no numbering across restarts. The
// zero value is ready to use. It is safe for concurrent use.
type MemoryStore struct {
	mu    sync.Mutex
	marks map[string]int64
}

// Reserve adds n to the mark of key and returns the new mark.
func (m *MemoryStore) Reserve(ctx context.Context, key string, n int64) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if n < 1 {
		return 0, errs.New(fmt.Sprintf("ordo: reserve %d numbers", n))
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mark := m.marks[key]
	if mark > math.MaxInt64-n {
		return 0, errs.Wrap(ErrOverflow, "", slog.String("key", key))
	}
	if m.marks == nil {
		m.marks = make(map[string]int64)
	}
	m.marks[key] = mark + n
	return mark + n, nil
}

// DefaultTable is the table of a [SQLStore] created with an empty name.
const DefaultTable = "ordo_seq"

var tableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)

// SQLStore is a [Store] backed by a database/sql table with one row per
// key:
//
//	CREATE TABLE IF NOT EXISTS ordo_seq (
//		seq_key TEXT PRIMARY KEY,
//		max_seq BIGINT NOT NULL
//	)
//
// Reserve is a single upsert, so it needs no transaction:
//
//	INSERT INTO ordo_seq AS cur (seq_key, max_seq) VALUES ($1, $2)
//	ON CONFLICT (seq_key) DO UPDATE SET max_seq = cur.max_seq + EXCLUDED.max_seq
//	RETURNING max_seq
//
// The statements run on PostgreSQL and on SQLite 3.35 or later. Concurrent
// reservations for one key serialize on its row lock. It is safe for
// concurrent use.
type SQLStore struct {
	db      *sql.DB
	schema  string
	reserve string
}

// NewSQLStore returns a SQLStore using table, or DefaultTable if table is
// empty. The name may be qualified by a schema, as in "chat.seq", and must
// consist of ASCII letters, digits and underscores; it is not quoted. Create
// the table with [SQLStore.CreateTable] or add [SQLStore.Schema] to your
// migrations.
func NewSQLStore(db *sql.DB, table string) (*SQLStore, error) {
	if db == nil {
		return nil, errs.New("ordo: nil database")
	}
	if table == "" {
		table = DefaultTable
	}
	if !tableName.MatchString(table) {
		return nil, errs.New(fmt.Sprintf("ordo: invalid table name %q", table))
	}
	return &SQLStore{
		db: db,
		schema: "CREATE TABLE IF NOT EXISTS " + table + " (\n" +
			"\tseq_key TEXT PRIMARY KEY,\n" +
			"\tmax_seq BIGINT NOT NULL\n)",
		reserve: strings.Join([]string{
			"INSERT INTO " + table + " AS cur (seq_key, max_seq) VALUES ($1, $2)",
			"ON CONFLICT (seq_key) DO UPDATE SET max_seq = cur.max_seq + EXCLUDED.max_seq",
			"RETURNING max_seq",
		}, " "),
	}, nil
}

// Schema returns the CREATE TABLE IF NOT EXISTS statement for the table.
func (s *SQLStore) Schema() string { return s.schema }

// CreateTable creates the table if it does not exist.
func (s *SQLStore) CreateTable(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, s.schema)
	return errs.Wrap(err, "ordo: create table")
}

// Reserve adds n to the mark of key in one upsert and returns the new mark.
// The database reports an overflow past the largest BIGINT as an error.
func (s *SQLStore) Reserve(ctx context.Context, key string, n int64) (int64, error) {
	if n < 1 {
		return 0, errs.New(fmt.Sprintf("ordo: reserve %d numbers", n))
	}
	var mark int64
	if err := s.db.QueryRowContext(ctx, s.reserve, key, n).Scan(&mark); err != nil {
		return 0, errs.Wrap(err, "ordo: sql store", slog.String("key", key))
	}
	return mark, nil
}
