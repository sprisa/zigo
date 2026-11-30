# SQLite for Go, without cgo

`github.com/sprisa/zigo/sqlite` runs SQLite's own C code, compiled by Zig and called through [zigo](..). Programs stay a single static binary built with `CGO_ENABLED=0`, and building them needs only Go. It has a `database/sql` driver and a smaller, faster API of its own.

In the [benchmarks](#benchmarks) below, its best times through `database/sql` beat mattn/go-sqlite3 (cgo), modernc and ncruces in 14 of 15 tests, 10 of them clearly. In the other, mattn/go-sqlite3 is 3% ahead, which is less than the times vary. Plain C is still faster for most work, but [`Table`](#all-the-rows-at-once) keeps a million rows about as fast as the benchmark's C program does, with almost half the memory.

**Status:** very experimental. Do not trust it with data you cannot lose. It runs on Linux and macOS 13 or later, on amd64 and arm64. Elsewhere it compiles, and opening a database returns `sqlite.ErrUnsupported`.

It includes SQLite 3.54.1, with FTS3, FTS5, R-Tree, Geopoly, JSON, the math functions, `dbstat` and `STAT4`.

## database/sql

```go
import (
	"database/sql"

	_ "github.com/sprisa/zigo/sqlite"
)

db, err := sql.Open("sqlite3", "app.db?_journal_mode=WAL&_foreign_keys=on")
```

The name is a file name, `:memory:`, or an SQLite URI such as `file:app.db?mode=ro`, and can end with [options](#options). Each connection to `:memory:` has a database of its own. To share one between the connections in a `sql.DB`, use `file::memory:?cache=shared`, or call `db.SetMaxOpenConns(1)`.

The driver's name, `sqlite3`, is also mattn/go-sqlite3's and ncruces/go-sqlite3's. Go panics when a program starts if two drivers have the same name, so to use one of those as well, rename this one, or give it an empty name to not register it:

```sh
go build -ldflags="-X github.com/sprisa/zigo/sqlite.driverName=zigo"
```

- Connections wait up to 5 seconds for a locked database. Change that with `_busy_timeout`.
- Times are stored as text. Columns declared `DATE`, `DATETIME` or `TIMESTAMP` are read as a `time.Time`, and `BOOLEAN` as a `bool`, in the formats mattn/go-sqlite3 uses.
- Canceling a context interrupts its query.
- A query can have several statements. Each takes the next of the arguments, and a `Query` returns the last one's rows.
- Errors are a `*sqlite.Error`, with SQLite's extended result code.

With Go 1.27, `Scan` copies common types straight into your variables. Go 1.26 works too, but allocates for most values.

### Options

Options follow the name after a `?`, separated by `&`. They work with the direct API too, and are the same as mattn/go-sqlite3's, with the same values, in upper or lower case. *Boolean* means `1`, `yes`, `true` or `on`, or `0`, `no`, `false` or `off`.

| Option | Short name | Values |
| --- | --- | --- |
| `_auto_vacuum` | `_vacuum` | `0` or `none`, `1` or `full`, `2` or `incremental`. Only affects new databases. |
| `_busy_timeout` | `_timeout` | How long to wait for a locked database, in milliseconds. The default is 5000. |
| `_cache_size` | | Pages, or KiB if negative |
| `_case_sensitive_like` | `_cslike` | Boolean |
| `_defer_foreign_keys` | `_defer_fk` | Boolean. SQLite turns this off after each transaction. |
| `_foreign_keys` | `_fk` | Boolean. They are off by default. |
| `_ignore_check_constraints` | | Boolean |
| `_journal_mode` | `_journal` | `delete`, `truncate`, `persist`, `memory`, `wal` or `off` |
| `_loc` | | Where times read from columns are: `auto` for the local time zone, or a name such as `America/New_York` (database/sql only) |
| `_locking_mode` | `_locking` | `normal` or `exclusive` |
| `_mutex` | | `no`, the default, or `full` for SQLite's own locks. Connections do not need them: see [below](#connections-and-statements). |
| `_query_only` | | Boolean. Set after the other options. |
| `_recursive_triggers` | `_rt` | Boolean |
| `_secure_delete` | | Boolean, or `fast` |
| `_stmt_cache_size` | | How many prepared statements each connection keeps for reuse. The default is 32, and `0` turns it off. |
| `_synchronous` | `_sync` | `0` or `off`, `1` or `normal`, `2` or `full`, `3` or `extra` |
| `_txlock` | | How transactions begin: `deferred`, the default, `immediate` or `exclusive`. Read-only ones are always deferred (database/sql only). |
| `_writable_schema` | | Boolean |
| `_pragma` | | Runs any other pragma, as in `_pragma=mmap_size(1000000)`. Can be repeated. These come after the options above, except `_query_only`, and can change them. |
| `vfs` | | The name of one of SQLite's VFSes |

If an option has both of its names, the short one has priority. An option with an empty value has no effect.

Names that start with `file:` can also have [SQLite's own options](https://sqlite.org/uri.html): `mode`, `cache`, `immutable`, `nolock`, `psow` and `modeof`. **Without `file:`, they have no effect**, as with mattn/go-sqlite3: `app.db?mode=ro` can be written to.

**Any other option that starts with `_` is an error**, so that a mistake such as `_foreign_key=on` cannot leave foreign keys off. That includes options that only other drivers have, such as modernc's `_time_format` and ncruces's `_timefmt`.

### Switching from mattn/go-sqlite3

Names and their options work unchanged. [A test](bench/parity/parity_test.go) compares the two drivers' settings for every value of every option, and fails if mattn/go-sqlite3 adds one. There are three differences:

- **User authentication (`_auth` and `_auth_*`) is an error.** SQLite no longer has it. Unless it is built with the `sqlite_userauth` tag, mattn/go-sqlite3 ignores these options, and opens the database whatever the password is.
- **Without `_synchronous`, commits are safer but slower, except in WAL mode.** mattn/go-sqlite3 always uses `NORMAL`. This driver leaves SQLite's default, which is `FULL` outside WAL mode. Use `_synchronous=normal` for the same.
- **Prepared statements are kept for reuse by default.**

Its Go API, such as custom functions and connection hooks, is [not supported](#limits).

## The direct API

```go
conn, err := sqlite.Open("app.db")
defer conn.Close()

err = conn.Exec("CREATE TABLE users(id INTEGER PRIMARY KEY, name TEXT)")

insert, err := conn.Prepare("INSERT INTO users(name) VALUES(?)")
insert.BindText(1, "Ada")
result, err := insert.Exec()
insert.Close()

query, err := conn.Prepare("SELECT id, name FROM users")
defer query.Close()
for {
	more, err := query.Step()
	if err != nil || !more {
		break // Handle err.
	}
	fmt.Println(query.ColumnInt64(0), query.ColumnText(1))
}
```

### Inserting many rows

`ExecAll` runs a statement once for each row. It does the same as calling `Exec` in a loop, but is faster, since it runs up to 64 rows in each call to SQLite:

```go
err := conn.Exec("BEGIN")
result, err := sqlite.ExecAll(insert, slices.Values(users), func(s *sqlite.Stmt, u User) {
	s.BindInt64(1, u.ID)
	s.BindText(2, u.Name)
})
if err != nil {
	conn.Exec("ROLLBACK")
	return err
}
err = conn.Exec("COMMIT")
```

It works with any statement, such as an `UPDATE`, and any `iter.Seq`, so the rows do not all have to be in memory. Without a transaction, each row is one of its own, which is much slower.

It stops at the first row that fails, with a `*sqlite.RowError` that has the row's number. The rows before it have run, and stay unless you roll back. The rows after it have not.

### All the rows at once

`Table` runs a query, and keeps its rows in memory outside Go's heap. That is faster than keeping them in Go, because the garbage collector has nothing to scan, and uses much less memory. Each block of 1,024 rows keeps its columns separately. It stores integers, such as IDs, times and flags, as differences from the block's smallest, in as few bytes as they fit in, and types only once for columns where they are all the same.

```go
table, err := query.Table()
if err != nil {
	return err
}
defer table.Close()
for row := range table.All() {
	fmt.Println(row.Int64(0), row.Text(1))
}
```

A table stays valid after its statement and connection are closed, and any number of goroutines can read it at once. **Always close it.** Using it after that panics. Go frees the memory of tables it finds unreachable, but it does not know how much they use, so it can be too late, and tables that are never closed can use all of a machine's memory. `GOMEMLIMIT` does not count them.

`Collect` makes a Go slice instead, and allocates it once, at its final size:

```go
users, err := sqlite.Collect(query, func(r *sqlite.Row) User {
	return User{ID: r.Int64(0), Name: r.Text(1)}
})
```

### Connections and statements

Use a connection and its statements from one goroutine at a time. Only `Interrupt` can be called alongside anything. Separate connections run in parallel.

Closing a statement keeps it for the next `Prepare` of the same query, up to 32 per connection. From `database/sql`, `sql.Conn.Raw` gives a value whose `Raw() *sqlite.Conn` method returns the connection.

Package [lib](lib) has most of SQLite's C API, for anything else.

## Limits

- **No Go functions in SQL.** zigo cannot call from C into Go, so there are no custom functions, collations, hooks or virtual tables written in Go.
- **No loadable extensions**, and no helper threads: `PRAGMA threads` is accepted, but sorts run on one thread.
- **Rows are read ahead.** See below. If you change a table while reading from it on the same connection, whether later rows show the change is undefined, as SQLite says. Reading ahead makes it more likely that they do not. If you stop reading early, SQLite may have looked for up to 64 rows you did not read.
- **In WAL mode, the default is `synchronous=NORMAL`**, as in mattn/go-sqlite3. A power failure can undo recent commits, but does not corrupt the database. Use `_synchronous=full` to prevent that.
- **A failed C assertion, or a call to `abort`, becomes a Go panic** with a `*sqlite.Panic`. It can mean that memory is corrupted, so it is best to let the program exit. If you recover, that connection returns `sqlite.ErrBroken` from then on, and `database/sql` does not reuse it. Nothing calls SQLite for it again, even to close it, so its files stay open and its locks are kept until the program exits. If the panic is in a `Query`, or a prepared statement's `Exec`, `database/sql` also goes on counting it towards `SetMaxOpenConns`, so once every connection is lost like this, queries wait forever.
- [libc's limits](../README.md#libc) apply.

## Why it is fast

- **One call per batch of rows.** A C function fetches rows, with their strings and blobs, into Go memory. Batches start at one row, and grow to at most 64 while they are quick to fetch, so slow queries still return their first row as soon as SQLite finds it. A row too large for the buffer is read from SQLite's memory.
- **One call per insert, or per batch of them.** Another C function sets the parameters, runs the statement and resets it. `ExecAll` runs up to 64 rows in one call, or fewer if they have more than 64 KB of data. SQLite reads strings and blobs from Go memory, and forgets them before the call returns. `ExecAll` copies blobs while they wait for other rows, unless they are large. Nothing else is copied first.
- **Statements are reused**, even by `db.Query` and `db.Exec`. If the schema has changed, SQLite prepares the statement again, and the package updates its columns.
- **Fewer locks.** SQLite is built with `SQLITE_THREADSAFE=2`, since each connection is used from one goroutine at a time, and does not track its memory use, which takes a global lock. zigo's `malloc` and stacks scale across cores.
- **Faster string functions.** zigo [replaces](../README.md#memory-functions) Zig's versions of functions such as `memcmp`, which work a byte at a time. That made sorting, comparing and looking up text 1.2 to 2.4 times as fast in our tests, and a `LIKE` search 5 times. Compared with C built with GCC, the queries tested now take 3–22% longer, except for `instr`, which takes 40% longer, and `LIKE`, which takes 43% less time. Built with Clang, C's `instr` is about as slow as zigo's.

The options are in [lib/build.zig](lib/build.zig).

## Benchmarks

These are [cvilsmeier/go-sqlite-bench](https://github.com/cvilsmeier/go-sqlite-bench)'s benchmarks, plus the same ones in plain C. They use rollback journals with `synchronous=FULL`. Measured in November 2026 on Linux arm64, in a container in OrbStack's virtual machine on an Apple M4 Max that was also doing other work, with Go 1.27.4. Each program ran 5 times, taking turns.

### database/sql

Best of 5 runs in milliseconds, with the slowest in parentheses.

| | **zigo** | mattn (cgo) | modernc | ncruces |
| --- | --- | --- | --- | --- |
| Insert 1M rows | 495 (640) | 633 (698) | 954 (1000) | 895 (935) |
| Read 1M rows | 119 (142) | 326 (360) | 293 (312) | 254 (268) |
| Real-world insert | 390 (662) | 446 (884) | 479 (515) | 472 (609) |
| Real-world query | 17 (35) | 38 (69) | 42 (59) | 39 (41) |
| Complex insert | 310 (346) | 381 (389) | 677 (692) | 582 (673) |
| Complex query | 182 (209) | 394 (414) | 443 (481) | 406 (415) |
| Read 10 rows, 1,000 times | 3 (3) | 6 (7) | 7 (8) | 7 (10) |
| Read 100 rows, 1,000 times | 13 (24) | 31 (41) | 27 (39) | 28 (35) |
| Read 1,000 rows, 1,000 times | 167 (185) | 290 (304) | 295 (332) | 254 (278) |
| Read 10,000 rows of 50 KB | 55 (79) | 56 (73) | 60 (118) | 63 (77) |
| Read 10,000 rows of 100 KB | 96 (123) | 110 (155) | 114 (174) | 131 (163) |
| Read 10,000 rows of 200 KB | 207 (345) | 201 (319) | 204 (322) | 228 (384) |
| Read 1M rows, 2 at once | 135 (174) | 317 (358) | 284 (328) | 261 (304) |
| Read 1M rows, 4 at once | 197 (247) | 409 (457) | 434 (485) | 366 (404) |
| Read 1M rows, 8 at once | 295 (344) | 495 (560) | 655 (744) | 436 (512) |

### Their own APIs

Best of 5 runs in milliseconds, with the slowest in parentheses.

| | **zigo** | zombiezen | sqinn (subprocess) | eatonphil (cgo) | plain C |
| --- | --- | --- | --- | --- | --- |
| Insert 1M rows | 341 (377) | 770 (782) | 371 (426) | 541 (559) | 297 (317) |
| Read 1M rows | 82 (132) | 122 (161) | 160 (198) | 279 (296) | 51 (63) |
| Real-world insert | 412 (865) | 496 (532) | 551 (596) | 413 (842) | 398 (1272) |
| Real-world query | 14 (33) | 27 (28) | 25 (32) | 37 (58) | 11 (29) |
| Complex insert | 248 (263) | 582 (596) | 261 (278) | 345 (588) | 216 (251) |
| Complex query | 148 (194) | 267 (278) | 211 (237) | 380 (417) | 93 (100) |
| Read 10 rows, 1,000 times | 2 (2) | 3 (3) | 64 (178) | 5 (6) | 3 (3) |
| Read 100 rows, 1,000 times | 14 (27) | 12 (27) | 130 (193) | 30 (44) | 7 (7) |
| Read 1,000 rows, 1,000 times | 133 (150) | 157 (179) | 282 (356) | 285 (325) | 46 (97) |
| Read 10,000 rows of 50 KB | 55 (70) | 61 (78) | 130 (159) | 52 (89) | 57 (66) |
| Read 10,000 rows of 100 KB | 94 (174) | 112 (146) | 245 (297) | 108 (165) | 118 (151) |
| Read 10,000 rows of 200 KB | 198 (267) | 190 (311) | 530 (553) | 202 (346) | 239 (350) |
| Read 1M rows, 2 at once | 95 (143) | 152 (187) | 194 (260) | 288 (388) | 53 (64) |
| Read 1M rows, 4 at once | 163 (189) | 273 (309) | 293 (330) | 380 (408) | 62 (74) |
| Read 1M rows, 8 at once | 228 (249) | 475 (530) | 392 (431) | 469 (518) | 82 (114) |

### What these show

A win is *clear* if zigo's slowest run beat the fastest run of every rival.

| | zigo's best time is | Clear wins | Clear losses |
| --- | --- | --- | --- |
| `database/sql` | fastest in 14 of 15 tests | 10 | 0 |
| Their own APIs, without plain C | fastest in 12 of 15 | 6 | 0 |

Results vary between whole runs of the benchmarks as well as within them. Six runs, with changes to the code between them, had zigo's best time fastest in 14, 15, 15, 13, 14 and 14 of the `database/sql` tests, with 9, 9, 8, 10, 10 and 10 clear wins, and in 13, 12, 13, 14, 12 and 12 of the others, with 7, 5, 8, 6, 5 and 6. These are the last one's results. The one before had the only clear loss, for inserting 1M rows with zigo's own API. It inserted them with `Exec` instead of `ExecAll`. Do not read much into small differences.

- **Reads are the biggest wins**, except for large rows. With `database/sql`, reading 1M rows is 2.1 times as fast as the best rival, the complex query 2.2 times, and concurrent reads 1.5 to 1.9 times.
- **Bulk inserts through zigo's own API are 5–9% faster than sqinn's**, comparing their best times, but their runs overlap. Both send many rows at a time. sqinn sends them to SQLite in a separate process, and is much slower at small queries.
- **Large rows and real-world inserts show no clear winner.** They depend mostly on the kernel and disk, and their times vary a lot. For 200 KB rows, mattn/go-sqlite3 has a slightly better best time with `database/sql`, as eatonphil does for 50 KB rows, and zombiezen for 200 KB rows, among drivers with their own APIs.
- **Plain C is faster for most work.** Compared with C, zigo's own API takes 15% longer for bulk inserts, 1.3 to 2.9 times as long for most reads, and 1.8 to 2.8 times as long for concurrent reads. Tests that take only a few milliseconds are too short to compare precisely. Most of the difference in reads is keeping the rows in Go, which the next section avoids.

### Reading all the rows

In the benchmarks above, every program appends its rows to a list. These are separate, and compare [`Table` and `Collect`](#all-the-rows-at-once) with that, and with C. Each reads 1M rows on each of 8 connections. Times are each process's best of 5 runs. Both columns show the best of 5 processes, with the worst in parentheses.

| | Time (ms) | Peak memory (MiB) |
| --- | --- | --- |
| C: read the rows, and keep nothing | 43 (46) | 18 (19) |
| zigo: `Step`, and keep nothing | 55 (55) | 33 (35) |
| C: copy the strings, and keep the rows | 61 (63) | 507 (507) |
| zigo: `Step`, and `append` to a `[]User` | 149 (169) | 1726 (2030) |
| zigo: `Collect` into a `[]User` | 100 (118) | 1459 (1745) |
| zigo: `Table`, then read every row | 61 (62) | 276 (277) |

- **`Table` takes as long as this C program does to keep its rows, with 46% less memory.** It is 2.4 times as fast as `append`, with a sixth of the memory. The C program uses 8 bytes for each number, and allocates each string separately. It could pack its rows as `Table` does.
- **`Table` packs its rows**, which makes it and `Collect` about 4–7% slower than a version that did not, and halves `Table`'s memory for these rows. How much that saves depends on the data. In other tests, a million rows of 4 random 64-bit numbers took 41 MiB at their peak instead of 59, and of 16 small numbers, 32 instead of 146.
- **Reading is faster than these results show.** Since then, zigo has started to read most values straight from SQLite's memory, rather than with several calls for each, and to copy a row's text as it reads it. In a separate test of a million rows with 4 columns on arm64, on macOS and Linux, that made `Step` 14-17% faster, `Table` 12-14%, and `database/sql` 8-9%. The benchmarks above were also run again, 12 times each with the code from then and the newer code, but on a machine too busy to replace these results. zigo's own API was 5-6% faster overall, and 13-14% faster at reading 1M rows. `database/sql` did not measurably change. It depends on how this version of SQLite stores values, so building another version is an error until someone has checked it. `TestReadsSameAsSQLite` compares the results with SQLite's own functions.
- **`Collect` is 1.5 times as fast as `append`, with somewhat less memory.** These results are from before `Collect` reused its `Row` and short strings shared memory. In a separate test of a million rows, that made it 13–14% faster, with about 5,400 allocations rather than 2 million, and 30% less Go memory allocated. Strings of up to 256 bytes share blocks of up to 4 KiB, and a block stays in memory while any of its strings does. To keep only a few for a long time, use `strings.Clone`. Results of fewer than 8 rows do not share. Rows read with `Step` or `database/sql` never do, since programs often keep only some of those.
- **Reading the rows and keeping nothing takes 28% longer than in C.** Calls between Go and C hardly show up in a profile, since each fetches up to 64 rows.

[The results for one connection](bench/results/linux-arm64-readall.md) are similar.

### How fair they are

- **Versions:** the latest releases in November 2026: mattn 1.14.53, modernc 1.63.0, ncruces 0.38.1, zombiezen 1.4.2, sqinn-go 2.1.10 and gosqlite 0.10.0. zigo, mattn, modernc, ncruces, sqinn and plain C use SQLite 3.54.1. zombiezen uses the same modernc. eatonphil/gosqlite has SQLite 3.46.0, built for size with `-Os`.
- **Build options differ.** Each driver uses its own defaults. zigo's leave out some locks, and it uses `fdatasync`, which mattn's does not turn on. Plain C has the same options as zigo, but is built with GCC and uses glibc. Its source is mattn's copy of SQLite.
- **zigo's Go 1.27 scanning helps it** with `database/sql`. These results do not apply to Go 1.26.
- **sqinn** has no arm64 Linux binary, so it was built from source with its own script.
- **No amd64 results.** The tests pass there, but only an emulated machine was available, and its times would mean little.
- Benchmarks differ from your program. Measure your own.

Binary sizes, in MiB: zigo 4.6 (5.2 with `database/sql`), mattn 6.8, modernc 9.7, zombiezen 9.1, ncruces 13.7, eatonphil 5.4, and sqinn 3.3, which does not count its SQLite process on this platform. mattn and eatonphil also need glibc at run time, by default.

Every result is in [bench/results](bench/results). To run them, on Linux with a C compiler:

```sh
cd bench
go run . -rounds 5 -dir /path/on/a/real/disk
go run ./readall -dir /path/on/a/real/disk
```

On arm64, set `SQINN_PATH` to a sqinn binary built from source, or it is skipped.

## Development

```sh
(cd lib && go generate)   # needs Zig, and downloads SQLite
go test ./...
```

The generated files are committed. SQLite's source is downloaded from sqlite.org and checked against the hash in [lib/build.zig.zon](lib/build.zig.zon).

This is a Go module of its own, with no dependencies: the code zigo generates includes everything it needs. [bench](bench) is another module, so that using SQLite does not add the other drivers.

## License

[Mozilla Public License 2.0](../LICENSE). SQLite is in the public domain. The binary also includes parts of musl, under the MIT license, and the benchmarks in [bench/app](bench/app) are in the public domain.
