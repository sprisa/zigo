// Package sqlite is SQLite for Go, without cgo. It calls SQLite's C code
// through zigo, so programs stay a single static binary.
//
// It has a database/sql driver named "sqlite3", and a smaller, faster
// API of its own: see Open.
//
//	import _ "github.com/sprisa/zigo/sqlite"
//
//	db, err := sql.Open("sqlite3", "file.db")
//
// # Names
//
// A database's name is a file name, ":memory:" for a database in memory, or
// an SQLite URI such as "file:data.db?mode=ro". Options can follow the name
// after a "?", as in "data.db?_foreign_keys=on&_journal_mode=WAL". They are
// the same as mattn/go-sqlite3's, including their values and short names.
// The README lists them. In addition, _pragma=name(value) runs any pragma, and
// can be repeated.
//
// Unknown options that start with "_" are errors, and so is user
// authentication, which SQLite no longer has. SQLite's own options, such as
// mode and cache, need a name that starts with "file:", except for vfs.
//
// Connections wait up to 5 seconds for a locked database, unless
// _busy_timeout says otherwise. Each connection to ":memory:" has its own
// database. To share one, use "file::memory:?cache=shared", or limit a
// sql.DB to one connection.
//
// # Platforms
//
// It runs on Linux and macOS, on amd64 and arm64. Elsewhere, opening a database
// returns ErrUnsupported.
package sqlite

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/sprisa/zigo/sqlite/lib"
	"github.com/sprisa/zigo/sqlite/lib/__zigo__/zig"
)

// ErrUnsupported means this platform cannot run SQLite. It wraps
// errors.ErrUnsupported.
var ErrUnsupported = zig.ErrUnsupported

// Panic is the value of the Go panic that a failed C assertion, or a call to
// abort or exit, becomes. Its ZigoPanic method is the same for every zigo
// library.
type Panic = lib.Panic

// ErrClosed means a connection or statement has been closed.
var ErrClosed = errors.New("sqlite: closed")

// ErrBroken means that SQLite panicked earlier while using the connection.
// What it was doing is unfinished, so its memory, and any change it was
// making, can be in any state. Nothing calls SQLite for the connection
// again, even to close it. So what it has open, and its locks, stay until the
// program exits.
var ErrBroken = errors.New("sqlite: SQLite panicked while using the connection, so it cannot be used again")

// Available reports whether this platform can run SQLite.
func Available() bool { return lib.Available() }

// Error is an error from SQLite.
type Error struct {
	// Code is SQLite's extended result code, such as 2067 for
	// SQLITE_CONSTRAINT_UNIQUE. Its low 8 bits are the primary code, such as
	// 19 for SQLITE_CONSTRAINT. See https://sqlite.org/rescode.html.
	Code    int
	Message string
}

func (e *Error) Error() string {
	return fmt.Sprintf("sqlite: %s (%d)", e.Message, e.Code)
}

// SQLite's constants.
const (
	codeInterrupt = 9
	codeRow       = 100
	codeDone      = 101

	openReadWrite = 0x2
	openCreate    = 0x4
	openURI       = 0x40
	openNoMutex   = 0x8000
	openFullMutex = 0x10000
	openExResCode = 0x2000000

	preparePersistent = 1

	defaultBusyTimeout = 5000 // Milliseconds.
)

// Conn is a connection to a database. Use it, and its statements, from one
// goroutine at a time; only Interrupt is safe to call meanwhile. Separate
// connections can be used in parallel.
type Conn struct {
	db unsafe.Pointer
	// calling is whether a call to SQLite that uses the connection is
	// running, or panicked. Set it before each call that can do more than
	// read a value, and clear it afterwards, with a deferred checkCall.
	calling bool
	broken  bool // See ErrBroken.
	// interruptible is db while Interrupt may use it. Interrupt can run
	// alongside anything, including Close.
	interruptMu   sync.Mutex
	interruptible unsafe.Pointer
	interrupts    atomic.Uint32 // How many times Interrupt has been called.
	// idle holds prepared statements for reuse, the last used at the end.
	idle []*Stmt
	// maxIdle is the most statements idle holds.
	maxIdle int

	// For database/sql: the statement that starts transactions, and where
	// times read from columns are, or nil.
	begin string
	loc   *time.Location
}

// defaultMaxIdle is how many prepared statements a connection keeps for
// reuse, unless _stmt_cache_size says otherwise.
const defaultMaxIdle = 32

// Open opens a database. See the package documentation for its name.
func Open(name string) (*Conn, error) {
	if !Available() {
		return nil, ErrUnsupported
	}
	o, err := parseName(name)
	if err != nil {
		return nil, err
	}
	flags := int32(openReadWrite | openCreate | openURI | openExResCode)
	if o.fullMutex {
		flags |= openFullMutex
	} else {
		flags |= openNoMutex
	}
	var vfs unsafe.Pointer
	if o.vfs != "" {
		vfs = cString(o.vfs)
	}
	c := &Conn{begin: o.begin, loc: o.loc, maxIdle: o.maxIdle}
	rc := lib.OpenV2(cString(o.path), unsafe.Pointer(&c.db), flags, vfs)
	if rc != 0 {
		err := c.error(rc)
		if c.db != nil {
			lib.CloseV2(c.db)
		}
		return nil, err
	}
	c.setInterruptible(c.db)
	lib.BusyTimeout(c.db, o.busyTimeout)
	for _, p := range o.pragmas {
		if err := c.Exec("PRAGMA " + p); err != nil {
			c.Close()
			return nil, fmt.Errorf("PRAGMA %s: %w", p, err)
		}
	}
	return c, nil
}

// checkCall marks the connection as broken if a call to SQLite panicked. It
// does not recover, so the panic continues as if this was not there.
func (c *Conn) checkCall() {
	if c.calling {
		c.broken = true
		c.setInterruptible(nil)
	}
}

// usable returns an error if the connection is broken or closed.
func (c *Conn) usable() error {
	if c.broken {
		return ErrBroken
	}
	if c.db == nil {
		return ErrClosed
	}
	return nil
}

// cString returns a zero-terminated copy of s.
func cString(s string) unsafe.Pointer {
	b := make([]byte, len(s)+1)
	copy(b, s)
	return unsafe.Pointer(&b[0])
}

// pointer converts an address outside Go's heap, such as SQLite returns.
func pointer(address uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&address))
}

// goString copies a zero-terminated string outside Go's heap.
func goString(address uintptr) string {
	if address == 0 {
		return ""
	}
	p := pointer(address)
	n := 0
	for *(*byte)(unsafe.Add(p, n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(p), n))
}

// error returns the error for a result code, with the connection's message
// for the last call.
func (c *Conn) error(rc int32) error {
	if c.db == nil {
		return &Error{Code: int(rc), Message: goString(lib.Errstr(rc))}
	}
	return &Error{Code: int(rc), Message: goString(lib.Errmsg(c.db))}
}

// Close closes the connection. Close its statements first. If the connection
// is broken, what it has open stays open: see ErrBroken.
func (c *Conn) Close() error {
	if c.db == nil {
		return nil
	}
	for _, s := range c.idle {
		s.finalize()
	}
	c.idle = nil
	c.setInterruptible(nil)
	if c.broken {
		c.db = nil
		return nil
	}
	defer c.checkCall()
	c.calling = true
	rc := lib.CloseV2(c.db)
	c.calling = false
	if rc != 0 {
		return c.error(rc)
	}
	c.db = nil
	return nil
}

// Interrupt makes the statements running on the connection stop and return
// an error with code 9, SQLITE_INTERRUPT. It may be called from any
// goroutine, at any time.
func (c *Conn) Interrupt() {
	c.interrupts.Add(1)
	c.interrupt()
}

// interrupt is Interrupt, and reports whether the connection was open, and
// not broken.
func (c *Conn) interrupt() bool {
	c.interruptMu.Lock()
	defer c.interruptMu.Unlock()
	if c.interruptible == nil {
		return false
	}
	lib.Interrupt(c.interruptible)
	return true
}

func (c *Conn) setInterruptible(db unsafe.Pointer) {
	c.interruptMu.Lock()
	defer c.interruptMu.Unlock()
	c.interruptible = db
}

// AutoCommit reports whether the connection is outside a transaction.
func (c *Conn) AutoCommit() bool {
	return c.usable() == nil && lib.GetAutocommit(c.db) != 0
}

// Exec runs the statements in a query, ignoring any rows.
func (c *Conn) Exec(query string) error {
	src := source{text: query}
	for {
		s, err := c.prepare(&src)
		if err != nil || s == nil {
			return err
		}
		_, err = s.Exec()
		s.Close()
		if err != nil {
			return err
		}
	}
}

// Prepare prepares a query of one statement. Closing a statement keeps it
// for the connection's next Prepare of the same query, so preparing a query
// each time it is used is cheap.
func (c *Conn) Prepare(query string) (*Stmt, error) {
	src := source{text: query}
	s, err := c.prepare(&src)
	if err != nil {
		return nil, err
	}
	if s == nil {
		return nil, errors.New("sqlite: the query is empty")
	}
	if c.more(&src) {
		s.Close()
		return nil, errors.New("sqlite: the query has more than one statement")
	}
	return s, nil
}

// source is a query that can have several statements. SQLite reads them from
// one copy, so that a long script is not copied again for each.
type source struct {
	text string
	copy unsafe.Pointer // A zero-terminated copy of text, or nil.
	pos  int            // Where the next statement starts.
}

// atEnd skips spaces and semicolons, and reports whether nothing is left.
func (src *source) atEnd() bool {
	for src.pos < len(src.text) && strings.IndexByte(" \t\r\n\f;", src.text[src.pos]) >= 0 {
		src.pos++
	}
	return src.pos == len(src.text)
}

// prepareNext prepares the next statement in src, or returns nil if there
// is none.
func (c *Conn) prepareNext(src *source) (stmt unsafe.Pointer, err error) {
	defer c.checkCall()
	if src.copy == nil {
		if strings.IndexByte(src.text, 0) >= 0 {
			return nil, errors.New("sqlite: the query has a zero byte")
		}
		if len(src.text) >= math.MaxInt32 {
			return nil, errors.New("sqlite: the query is too long")
		}
		src.copy = cString(src.text)
	}
	for stmt == nil && !src.atEnd() {
		var end uintptr
		c.calling = true
		rc := lib.PrepareV3(c.db, unsafe.Add(src.copy, src.pos), int32(len(src.text)-src.pos+1),
			preparePersistent, unsafe.Pointer(&stmt), unsafe.Pointer(&end))
		c.calling = false
		if rc != 0 {
			return nil, c.error(rc)
		}
		// Without a statement, this was only a comment.
		src.pos = int(end - uintptr(src.copy))
	}
	runtime.KeepAlive(src)
	return stmt, nil
}

// prepare returns the next statement in src, or nil if there is none.
func (c *Conn) prepare(src *source) (*Stmt, error) {
	if err := c.usable(); err != nil {
		return nil, err
	}
	first := src.pos == 0
	if first {
		for i := len(c.idle) - 1; i >= 0; i-- {
			if s := c.idle[i]; s.query == src.text {
				copy(c.idle[i:], c.idle[i+1:])
				c.idle[len(c.idle)-1] = nil
				c.idle = c.idle[:len(c.idle)-1]
				s.open = true
				src.pos = len(src.text)
				return s, nil
			}
		}
	}
	// After a reused statement, do not copy the query only to find its end.
	if src.atEnd() {
		return nil, nil
	}
	stmt, err := c.prepareNext(src)
	if err != nil || stmt == nil {
		return nil, err
	}
	s := &Stmt{conn: c, stmt: stmt, open: true}
	// Only a statement that is the whole query can be found by its text.
	if first && src.atEnd() {
		s.query, s.reusable = src.text, true
	}
	s.init()
	return s, nil
}

// more reports whether src has another statement, rather than only
// comments. A statement with an error counts.
func (c *Conn) more(src *source) bool {
	if src.atEnd() {
		return false
	}
	ahead := *src
	stmt, err := c.prepareNext(&ahead)
	if stmt != nil {
		c.finalize(stmt)
	}
	return stmt != nil || err != nil
}

// finalize finalizes a statement, unless the connection is broken.
func (c *Conn) finalize(stmt unsafe.Pointer) {
	if c.broken {
		return
	}
	defer c.checkCall()
	c.calling = true
	lib.Finalize(stmt)
	c.calling = false
}

// release keeps a closed statement for reuse, or finalizes it.
func (c *Conn) release(s *Stmt) {
	if c.db == nil || c.broken || !s.reusable || c.maxIdle == 0 {
		s.finalize()
		return
	}
	if len(c.idle) >= c.maxIdle {
		c.idle[0].finalize()
		copy(c.idle, c.idle[1:])
		c.idle = c.idle[:len(c.idle)-1]
	}
	c.idle = append(c.idle, s)
}
