package sqlite

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"sync"
	"time"
)

// driverName is the name of the database/sql driver. As with
// mattn/go-sqlite3 and ncruces/go-sqlite3, which use the same one, it can be
// replaced with -ldflags, and the driver is not registered if it is empty:
//
//	go build -ldflags="-X github.com/sprisa/zigo/sqlite.driverName=zigo"
var driverName = "sqlite3"

func init() {
	if driverName != "" {
		sql.Register(driverName, Driver{})
	}
}

// Driver is the database/sql driver.
//
// It stores a time.Time as text, such as "2006-01-02 15:04:05.999999999-07:00",
// and reads columns declared DATE, DATETIME or TIMESTAMP as a time.Time, and
// BOOLEAN as a bool, like mattn/go-sqlite3. Canceling a query's context
// interrupts it.
type Driver struct{}

// Open implements driver.Driver.
func (Driver) Open(name string) (driver.Conn, error) {
	c, err := Open(name)
	if err != nil {
		return nil, err
	}
	return &driverConn{c: c}, nil
}

type driverConn struct {
	c        *Conn
	readOnly bool // In a transaction that made the connection read-only.
}

var (
	_ driver.ConnBeginTx        = (*driverConn)(nil)
	_ driver.ConnPrepareContext = (*driverConn)(nil)
	_ driver.ExecerContext      = (*driverConn)(nil)
	_ driver.QueryerContext     = (*driverConn)(nil)
	_ driver.Pinger             = (*driverConn)(nil)
	_ driver.Validator          = (*driverConn)(nil)
	_ driver.NamedValueChecker  = (*driverConn)(nil)
	_ driver.StmtExecContext    = (*driverStmt)(nil)
	_ driver.StmtQueryContext   = (*driverStmt)(nil)
)

func (c *driverConn) Close() error { return c.c.Close() }

// Raw returns the connection, for use through sql.Conn.Raw.
func (c *driverConn) Raw() *Conn { return c.c }

// IsValid implements driver.Validator. database/sql calls it before it keeps
// a connection for reuse, and otherwise closes it.
func (c *driverConn) IsValid() bool { return c.c.usable() == nil }

func (c *driverConn) Ping(ctx context.Context) error {
	if c.c.usable() != nil {
		return driver.ErrBadConn
	}
	return ctx.Err()
}

func (c *driverConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}

func (c *driverConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	switch sql.IsolationLevel(opts.Isolation) {
	case sql.LevelDefault, sql.LevelSerializable:
	default:
		return nil, fmt.Errorf("sqlite: transactions are always serializable, not %v", sql.IsolationLevel(opts.Isolation))
	}
	begin := c.c.begin
	if opts.ReadOnly {
		// BEGIN IMMEDIATE and EXCLUSIVE take the lock for writing.
		begin = "BEGIN"
		already, err := c.c.queryOnly()
		if err != nil {
			return nil, err
		}
		// If the connection is always read-only, it must stay that way.
		if !already {
			if err := c.c.Exec("PRAGMA query_only = 1"); err != nil {
				return nil, err
			}
			c.readOnly = true
		}
	}
	if _, err := c.ExecContext(ctx, begin, nil); err != nil {
		return nil, errors.Join(err, c.endTx())
	}
	return c, nil
}

// queryOnly reports whether the connection is read-only.
func (c *Conn) queryOnly() (bool, error) {
	s, err := c.Prepare("PRAGMA query_only")
	if err != nil {
		return false, err
	}
	defer s.Close()
	if _, err := s.Step(); err != nil {
		return false, err
	}
	return s.ColumnBool(0), nil
}

// endTx makes the connection writable again if BeginTx made it read-only.
func (c *driverConn) endTx() error {
	if !c.readOnly {
		return nil
	}
	c.readOnly = false
	return c.c.Exec("PRAGMA query_only = 0")
}

// Commit implements driver.Tx.
func (c *driverConn) Commit() error {
	err := c.c.Exec("COMMIT")
	if err != nil && !c.c.AutoCommit() {
		// SQLite keeps the transaction open after some errors, such as a
		// busy database, but database/sql considers it over.
		c.c.Exec("ROLLBACK")
	}
	return errors.Join(err, c.endTx())
}

// Rollback implements driver.Tx.
func (c *driverConn) Rollback() error {
	var err error
	// Some errors, such as a full disk, already rolled it back.
	if !c.c.AutoCommit() {
		err = c.c.Exec("ROLLBACK")
	}
	return errors.Join(err, c.endTx())
}

// CheckNamedValue accepts the types bind supports, without the default
// conversion, which is slower.
func (c *driverConn) CheckNamedValue(v *driver.NamedValue) error {
	switch v.Value.(type) {
	case nil, int, int64, int32, float64, bool, string, []byte, time.Time:
		return nil
	}
	return driver.ErrSkip
}

func (c *driverConn) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}

func (c *driverConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s, err := c.c.Prepare(query)
	if err != nil {
		return nil, err
	}
	return &driverStmt{c: c.c, s: s, query: query}, nil
}

// ExecContext runs each statement in a query with the next of the arguments.
func (c *driverConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	w, err := c.c.watch(ctx)
	if err != nil {
		return nil, err
	}
	defer w.stop()
	src := source{text: query}
	var result Result
	for {
		s, err := c.c.prepare(&src)
		if err != nil {
			return nil, err
		}
		if s == nil {
			break
		}
		if args, err = s.bindNext(args); err == nil {
			result, err = s.Exec()
		}
		s.Close()
		if err != nil {
			return nil, w.error(err)
		}
	}
	if err := checkUnused(args); err != nil {
		return nil, err
	}
	return driverResult(result), nil
}

// QueryContext runs each statement in a query with the next of the
// arguments, and returns the last one's rows.
func (c *driverConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	w, err := c.c.watch(ctx)
	if err != nil {
		return nil, err
	}
	src := source{text: query}
	s, err := c.c.prepare(&src)
	for err == nil {
		if s == nil {
			err = errors.New("sqlite: the query is empty")
			break
		}
		if args, err = s.bindNext(args); err != nil {
			break
		}
		if !c.c.more(&src) {
			if err = checkUnused(args); err != nil {
				break
			}
			return newRows(s, w, true)
		}
		if _, err = s.Exec(); err != nil {
			break
		}
		s.Close()
		s, err = c.c.prepare(&src)
	}
	if s != nil {
		s.Close()
	}
	w.stop()
	return nil, w.error(err)
}

type driverResult Result

func (r driverResult) LastInsertId() (int64, error) { return r.LastInsertRowID, nil }
func (r driverResult) RowsAffected() (int64, error) { return r.Changes, nil }

type driverStmt struct {
	c     *Conn
	s     *Stmt
	query string
}

func (s *driverStmt) Close() error { return s.s.Close() }

// NumInput returns -1, for bind to check the arguments: named ones can be
// used more than once.
func (s *driverStmt) NumInput() int { return -1 }

func (s *driverStmt) Exec(args []driver.Value) (driver.Result, error) {
	return s.ExecContext(context.Background(), namedValues(args))
}

func (s *driverStmt) Query(args []driver.Value) (driver.Rows, error) {
	return s.QueryContext(context.Background(), namedValues(args))
}

func namedValues(args []driver.Value) []driver.NamedValue {
	named := make([]driver.NamedValue, len(args))
	for i, v := range args {
		named[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return named
}

// free returns the statement, or another for the same query if an earlier
// call's rows are still being read from it. Close the other after use.
func (s *driverStmt) free() (stmt *Stmt, other bool, err error) {
	if !s.s.running {
		return s.s, false, nil
	}
	stmt, err = s.c.Prepare(s.query)
	return stmt, true, err
}

func (s *driverStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	stmt, other, err := s.free()
	if err != nil {
		return nil, err
	}
	if other {
		defer stmt.Close()
	}
	w, err := s.c.watch(ctx)
	if err != nil {
		return nil, err
	}
	defer w.stop()
	if args, err = stmt.bindNext(args); err != nil {
		return nil, err
	}
	if err := checkUnused(args); err != nil {
		return nil, err
	}
	result, err := stmt.Exec()
	if err != nil {
		return nil, w.error(err)
	}
	return driverResult(result), nil
}

func (s *driverStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	stmt, other, err := s.free()
	if err != nil {
		return nil, err
	}
	if args, err = stmt.bindNext(args); err == nil {
		err = checkUnused(args)
	}
	var w *watcher
	if err == nil {
		w, err = s.c.watch(ctx)
	}
	if err != nil {
		if other {
			stmt.Close()
		}
		return nil, err
	}
	return newRows(stmt, w, other)
}

// watcher interrupts a connection when a context is canceled. A nil watcher
// does nothing.
type watcher struct {
	conn     *Conn
	ctx      context.Context
	stopFunc func() bool // From context.AfterFunc, or nil after stop.

	mu      sync.Mutex // Held while interrupting.
	stopped bool
}

// watch interrupts the connection when ctx is canceled, until stop.
func (c *Conn) watch(ctx context.Context) (*watcher, error) {
	if ctx.Done() == nil {
		return nil, nil
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	w := &watcher{conn: c, ctx: ctx}
	w.stopFunc = context.AfterFunc(ctx, w.interrupt)
	return w, nil
}

// interrupt interrupts the connection until stop, or until it is closed or
// broken. After a panic, nothing may call stop. SQLite forgets an interrupt
// that comes just before a statement starts, so once is not enough.
func (w *watcher) interrupt() {
	for {
		w.mu.Lock()
		if w.stopped {
			w.mu.Unlock()
			return
		}
		w.conn.interrupts.Add(1)
		open := w.conn.interrupt()
		w.mu.Unlock()
		if !open {
			return
		}
		time.Sleep(time.Millisecond)
	}
}

// stop stops watching. After it returns, the connection is not interrupted,
// though interrupt may still be sleeping.
func (w *watcher) stop() {
	if w == nil || w.stopFunc == nil {
		return
	}
	if !w.stopFunc() {
		w.mu.Lock()
		w.stopped = true
		w.mu.Unlock()
	}
	w.stopFunc = nil
}

// error returns the context's error instead of the one its cancellation
// caused.
func (w *watcher) error(err error) error {
	var e *Error
	if w != nil && errors.As(err, &e) && e.Code&0xff == codeInterrupt && w.ctx.Err() != nil {
		return w.ctx.Err()
	}
	return err
}

// bindNext binds the statement's parameters to the first of args, and
// returns the rest. If any are named, it binds those it has parameters for,
// and returns them all.
func (s *Stmt) bindNext(args []driver.NamedValue) ([]driver.NamedValue, error) {
	s.ClearBindings()
	for i := range args {
		if args[i].Name != "" {
			return args, s.bindNamed(args)
		}
	}
	n := len(s.params)
	if len(args) < n {
		return nil, fmt.Errorf("sqlite: the statement has %d parameters, but there are %d arguments for it", n, len(args))
	}
	for i := range args[:n] {
		if err := s.bindValue(i+1, args[i].Value); err != nil {
			return nil, err
		}
	}
	return args[n:], nil
}

func (s *Stmt) bindNamed(args []driver.NamedValue) error {
	for i := range s.params {
		name := s.paramName(i + 1)
		found := false
		for j := range args {
			// Names start with :, @ or $, which sql.Named leaves out.
			if args[j].Name != "" && name != "" && args[j].Name == name[1:] || args[j].Name == "" && args[j].Ordinal == i+1 {
				if err := s.bindValue(i+1, args[j].Value); err != nil {
					return err
				}
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("sqlite: there is no argument for parameter %d %s", i+1, name)
		}
	}
	return nil
}

// checkUnused returns an error if there are arguments left that no statement
// used. Named arguments may go unused.
func checkUnused(args []driver.NamedValue) error {
	for i := range args {
		if args[i].Name != "" {
			return nil
		}
	}
	if len(args) > 0 {
		return fmt.Errorf("sqlite: there are %d more arguments than parameters", len(args))
	}
	return nil
}

func (s *Stmt) bindValue(i int, v any) error {
	switch v := v.(type) {
	case nil:
		s.BindNull(i)
	case int:
		s.BindInt64(i, int64(v))
	case int64:
		s.BindInt64(i, v)
	case int32:
		s.BindInt64(i, int64(v))
	case float64:
		s.BindFloat(i, v)
	case bool:
		s.BindBool(i, v)
	case string:
		s.BindText(i, v)
	case []byte:
		if v == nil {
			s.BindNull(i)
		} else {
			s.BindBlob(i, v)
		}
	case time.Time:
		s.BindText(i, v.Format(timeFormats[0]))
	default:
		return fmt.Errorf("sqlite: arguments of type %T are not supported", v)
	}
	return s.err
}

// timeFormats are the formats of times in text, as mattn/go-sqlite3 reads
// them. The first is for writing.
var timeFormats = []string{
	"2006-01-02 15:04:05.999999999-07:00",
	"2006-01-02T15:04:05.999999999-07:00",
	"2006-01-02 15:04:05.999999999",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04:05",
	"2006-01-02 15:04",
	"2006-01-02T15:04",
	"2006-01-02",
}

// columnKind is how to convert a column, from its declared type.
type columnKind uint8

const (
	plainColumn columnKind = iota
	timeColumn
	boolColumn
)

type rows struct {
	s       *Stmt
	w       *watcher
	release bool // Close s with the rows, rather than only reset it.
	started bool // Whether NextRow has moved to the row newRows fetched.
	more    bool // Whether newRows fetched a row.
	kinds   []columnKind
}

// newRows returns the rows of a statement whose parameters are set. It
// fetches the first, since that can change which columns there are.
func newRows(s *Stmt, w *watcher, release bool) (driver.Rows, error) {
	r := &rows{s: s, w: w, release: release}
	var err error
	if r.more, err = s.Step(); err != nil {
		r.Close()
		return nil, w.error(err)
	}
	if s.kinds == nil {
		s.kinds = make([]columnKind, s.columns)
		for i, t := range s.columnDeclTypes() {
			switch strings.ToLower(t) {
			case "date", "datetime", "timestamp":
				s.kinds[i] = timeColumn
			case "boolean":
				s.kinds[i] = boolColumn
			}
		}
	}
	r.kinds = s.kinds
	return r, nil
}

func (r *rows) Columns() []string { return r.s.columnNames() }

// ColumnTypeDatabaseTypeName returns a column's declared type.
func (r *rows) ColumnTypeDatabaseTypeName(i int) string {
	return strings.ToUpper(r.s.columnDeclTypes()[i])
}

func (r *rows) Close() error {
	if r.s == nil {
		return nil
	}
	if r.release {
		r.s.Close()
	} else {
		r.s.Reset()
	}
	r.w.stop()
	r.s = nil
	return nil
}

// NextRow implements driver.RowsColumnScanner, from Go 1.27.
func (r *rows) NextRow() error {
	if r.s == nil {
		return io.EOF
	}
	more := r.more
	if r.started {
		var err error
		if more, err = r.s.Step(); err != nil {
			return r.w.error(err)
		}
	}
	r.started = true
	if !more {
		return io.EOF
	}
	return nil
}

// Next implements driver.Rows, for Go 1.26.
func (r *rows) Next(dest []driver.Value) error {
	if err := r.NextRow(); err != nil {
		return err
	}
	for i := range dest {
		dest[i] = r.value(i)
	}
	return nil
}

// value returns column i of the current row as a new driver.Value.
func (r *rows) value(i int) driver.Value {
	c := r.s.cell(i)
	switch c.typ {
	case Integer:
		switch r.kinds[i] {
		case timeColumn:
			// Seconds or, if that would be past the year 33000,
			// milliseconds since 1970.
			t := time.Unix(c.v, 0)
			if c.v > 1e12 || c.v < -1e12 {
				t = time.UnixMilli(c.v)
			}
			return r.inLocation(t.UTC())
		case boolColumn:
			return c.v > 0
		}
		return c.v
	case Float:
		return c.float()
	case Text:
		text := string(r.s.bytes(c))
		if r.kinds[i] == timeColumn {
			if t, ok := parseTime(text); ok {
				return r.inLocation(t)
			}
		}
		return text
	case Blob:
		return append([]byte{}, r.s.bytes(c)...)
	}
	return nil
}

// inLocation applies the _loc option.
func (r *rows) inLocation(t time.Time) time.Time {
	if loc := r.s.conn.loc; loc != nil {
		return t.In(loc)
	}
	return t
}

func parseTime(text string) (time.Time, bool) {
	text = strings.TrimSuffix(text, "Z")
	for _, format := range timeFormats {
		if t, err := time.ParseInLocation(format, text, time.UTC); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// scan copies column i of the current row into dest without allocating a
// driver.Value, if it is a common type that needs no conversion. It reports
// whether it did. The result must be the same as database/sql's.
func (r *rows) scan(i int, dest any) bool {
	if r.kinds[i] != plainColumn {
		return false
	}
	c := r.s.cell(i)
	switch d := dest.(type) {
	case *int64:
		return d != nil && c.scanInt64(d)
	case *int:
		var v int64
		if d == nil || !c.scanInt64(&v) || int64(int(v)) != v {
			return false
		}
		*d = int(v)
		return true
	case *string:
		if d == nil || c.typ != Text && c.typ != Blob {
			return false
		}
		*d = string(r.s.bytes(c))
		return true
	case *[]byte:
		if d == nil || c.typ != Text && c.typ != Blob {
			return false
		}
		*d = append([]byte{}, r.s.bytes(c)...)
		return true
	case *float64:
		if d == nil || c.typ != Float {
			return false
		}
		*d = c.float()
		return true
	case *bool:
		return d != nil && c.scanBool(d)
	case *sql.NullInt64:
		if d == nil {
			return false
		}
		if c.null() {
			*d = sql.NullInt64{}
			return true
		}
		if !c.scanInt64(&d.Int64) {
			return false
		}
		d.Valid = true
		return true
	case *sql.NullInt32:
		if d == nil {
			return false
		}
		if c.null() {
			*d = sql.NullInt32{}
			return true
		}
		if c.typ != Integer || c.v < math.MinInt32 || c.v > math.MaxInt32 {
			return false
		}
		*d = sql.NullInt32{Int32: int32(c.v), Valid: true}
		return true
	case *sql.NullString:
		if d == nil {
			return false
		}
		if c.null() {
			*d = sql.NullString{}
			return true
		}
		if c.typ != Text && c.typ != Blob {
			return false
		}
		*d = sql.NullString{String: string(r.s.bytes(c)), Valid: true}
		return true
	case *sql.NullFloat64:
		if d == nil {
			return false
		}
		if c.null() {
			*d = sql.NullFloat64{}
			return true
		}
		if c.typ != Float {
			return false
		}
		*d = sql.NullFloat64{Float64: c.float(), Valid: true}
		return true
	case *sql.NullBool:
		if d == nil {
			return false
		}
		if c.null() {
			*d = sql.NullBool{}
			return true
		}
		if !c.scanBool(&d.Bool) {
			return false
		}
		d.Valid = true
		return true
	}
	return false
}

func (v *value) null() bool { return v.typ == Null }

func (v *value) scanInt64(d *int64) bool {
	if v.typ != Integer {
		return false
	}
	*d = v.v
	return true
}

func (v *value) scanBool(d *bool) bool {
	if v.typ != Integer || v.v != 0 && v.v != 1 {
		return false
	}
	*d = v.v == 1
	return true
}
