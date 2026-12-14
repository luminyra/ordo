package ordo

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
)

// upsertDB is a database/sql driver that emulates the SQLStore statements
// on a map, so the store runs through database/sql without a server. The
// integration module runs the same statements on PostgreSQL and SQLite.
type upsertDB struct {
	mu    sync.Mutex
	marks map[string]int64
	execs []string
	err   error // returned by every statement when set
}

func (d *upsertDB) open(t *testing.T) *sql.DB {
	db := sql.OpenDB(d)
	t.Cleanup(func() { db.Close() })
	return db
}

func (d *upsertDB) Connect(context.Context) (driver.Conn, error) { return d, nil }
func (d *upsertDB) Driver() driver.Driver                        { return nil }
func (d *upsertDB) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepare not supported")
}
func (d *upsertDB) Close() error              { return nil }
func (d *upsertDB) Begin() (driver.Tx, error) { return nil, errors.New("transactions not supported") }

func (d *upsertDB) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return nil, d.err
	}
	d.execs = append(d.execs, query)
	return driver.RowsAffected(0), nil
}

func (d *upsertDB) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.err != nil {
		return nil, d.err
	}
	if !strings.HasPrefix(query, "INSERT INTO ") || !strings.HasSuffix(query, " RETURNING max_seq") || len(args) != 2 {
		return nil, errors.New("unexpected query: " + query)
	}
	key, n := args[0].Value.(string), args[1].Value.(int64)
	if d.marks == nil {
		d.marks = map[string]int64{}
	}
	d.marks[key] += n
	return &markRows{mark: d.marks[key]}, nil
}

type markRows struct {
	mark int64
	done bool
}

func (r *markRows) Columns() []string { return []string{"max_seq"} }
func (r *markRows) Close() error      { return nil }
func (r *markRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.mark
	return nil
}

func TestSQLStore(t *testing.T) {
	fake := &upsertDB{}
	store, err := NewSQLStore(fake.open(t), "")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateTable(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(fake.execs) != 1 || fake.execs[0] != store.Schema() || !strings.Contains(store.Schema(), "CREATE TABLE IF NOT EXISTS ordo_seq (") {
		t.Errorf("CreateTable ran %q", fake.execs)
	}
	for _, want := range []int64{10, 20} {
		if got, err := store.Reserve(t.Context(), "room", 10); got != want || err != nil {
			t.Errorf("Reserve = %d, %v, want %d", got, err, want)
		}
	}
	if _, err := store.Reserve(t.Context(), "room", 0); err == nil {
		t.Error("Reserve(0) succeeded")
	}
	s := newTestSequencer(t, store, SequencerConfig{Block: 10})
	if got := mustNext(t, s, "room"); got != 21 {
		t.Errorf("Sequencer.Next = %d, want 21", got)
	}

	fake.err = errors.New("connection refused")
	if _, err := store.Reserve(t.Context(), "room", 1); !errors.Is(err, fake.err) || !strings.Contains(err.Error(), "ordo: sql store") {
		t.Errorf("Reserve error = %v", err)
	}
	if err := store.CreateTable(t.Context()); !errors.Is(err, fake.err) {
		t.Errorf("CreateTable error = %v", err)
	}
}

func TestNewSQLStore(t *testing.T) {
	db := (&upsertDB{}).open(t)
	if _, err := NewSQLStore(nil, ""); err == nil {
		t.Error("nil database accepted")
	}
	for _, name := range []string{"chat.seq", "_seq2"} {
		store, err := NewSQLStore(db, name)
		if err != nil || !strings.Contains(store.reserve, "INSERT INTO "+name+" AS cur") {
			t.Errorf("NewSQLStore(%q) = %v", name, err)
		}
	}
	for _, name := range []string{"seq; DROP TABLE users", "a.b.c", "1seq", `"seq"`} {
		if _, err := NewSQLStore(db, name); err == nil {
			t.Errorf("NewSQLStore(%q) accepted", name)
		}
	}
}
