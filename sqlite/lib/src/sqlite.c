// SQLite, with functions for package sqlite that do a whole row's or
// batch's work in one call. Including sqlite3.c lets the compiler inline
// SQLite's functions into them.
#include "sqlite3.c"

// A parameter or column value. Must match value in stmt.go.
typedef struct {
	// An integer, a float's bits, or where a string or blob's bytes are: an
	// address, or an offset into zigo_batch's buf.
	sqlite3_int64 v;
	int n; // A string or blob's length in bytes.
	int type; // SQLITE_INTEGER, SQLITE_FLOAT, ...
} zigo_value;

static int zigo_bind(sqlite3_stmt *s, const zigo_value *params, int n, sqlite3_destructor_type lifetime)
{
	for (int i = 0; i < n; i++) {
		const zigo_value *p = &params[i];
		const char *bytes = p->n ? (const char *)(uintptr_t)p->v : "";
		double d;
		int rc;
		switch (p->type) {
		case SQLITE_INTEGER:
			rc = sqlite3_bind_int64(s, i+1, p->v);
			break;
		case SQLITE_FLOAT:
			memcpy(&d, &p->v, sizeof d);
			rc = sqlite3_bind_double(s, i+1, d);
			break;
		case SQLITE_TEXT:
			rc = sqlite3_bind_text(s, i+1, bytes, p->n, lifetime);
			break;
		case SQLITE_BLOB:
			rc = sqlite3_bind_blob(s, i+1, bytes, p->n, lifetime);
			break;
		default:
			rc = sqlite3_bind_null(s, i+1);
		}
		if (rc != SQLITE_OK) return rc;
	}
	return SQLITE_OK;
}

// zigo_read depends on how SQLite stores values. When updating SQLite, check
// that columnMem, sqlite3_value_type, sqlite3_value_int64,
// sqlite3_value_double, sqlite3_value_blob and sqlite3_value_bytes still do
// the same, run TestReadsSameAsSQLite, and then change this.
_Static_assert(SQLITE_VERSION_NUMBER == 3054001, "check zigo_read for this version of SQLite");

// Reads a column's value. A string or blob's bytes are in SQLite's memory,
// until the next step. Returns SQLITE_OK or SQLITE_NOMEM.
static int zigo_read(sqlite3_stmt *s, int column, zigo_value *c)
{
	// Most values only need reading. Doing that here, rather than with
	// several calls that each check the value again, makes reading rows
	// faster. Others, such as zeroblobs, integers that are also floats, and
	// UTF-16, need those calls.
	const Vdbe *vdbe = (const Vdbe *)s;
	if (vdbe->pResultRow && column < vdbe->nResColumn) {
		const Mem *m = &vdbe->pResultRow[column];
		switch (m->flags & (MEM_AffMask | MEM_Zero)) {
		case MEM_Int:
			c->type = SQLITE_INTEGER;
			c->v = m->u.i;
			return SQLITE_OK;
		case MEM_Real:
			c->type = SQLITE_FLOAT;
			memcpy(&c->v, &m->u.r, sizeof c->v);
			return SQLITE_OK;
		case MEM_Null:
			c->type = SQLITE_NULL;
			return SQLITE_OK;
		case MEM_Str:
			if (m->enc != SQLITE_UTF8) break;
			c->type = SQLITE_TEXT;
			c->v = (uintptr_t)m->z;
			c->n = m->n;
			return SQLITE_OK;
		case MEM_Blob:
			c->type = SQLITE_BLOB;
			c->v = (uintptr_t)m->z;
			c->n = m->n;
			return SQLITE_OK;
		}
	}
	// Each connection is used by one thread at a time, so using the value
	// directly is safe.
	sqlite3_value *v = sqlite3_column_value(s, column);
	double d;
	c->type = sqlite3_value_type(v);
	switch (c->type) {
	case SQLITE_INTEGER:
		c->v = sqlite3_value_int64(v);
		return SQLITE_OK;
	case SQLITE_FLOAT:
		d = sqlite3_value_double(v);
		memcpy(&c->v, &d, sizeof d);
		return SQLITE_OK;
	case SQLITE_TEXT:
		// As a blob, UTF-8 needs no terminating zero, which SQLite may have
		// to copy the string to add.
		c->v = (uintptr_t)(sqlite3_value_encoding(v) == SQLITE_UTF8 ?
			sqlite3_value_blob(v) : sqlite3_value_text(v));
		break;
	case SQLITE_BLOB:
		c->v = (uintptr_t)sqlite3_value_blob(v);
		break;
	default:
		return SQLITE_OK;
	}
	c->n = sqlite3_value_bytes(v);
	return c->n && !c->v ? SQLITE_NOMEM : SQLITE_OK;
}

// Binds the parameters, runs the statement to its end, ignoring any rows,
// and resets it. Sets result to the last inserted rowid and the number of
// changed rows. Returns SQLITE_OK or an error.
int sqlite3_zigo_exec(sqlite3_stmt *s, const zigo_value *params, int n, sqlite3_int64 *result)
{
	// The parameters outlive the call, so SQLite need not copy them, but it
	// must forget them before the call returns.
	int rc = zigo_bind(s, params, n, SQLITE_STATIC);
	if (rc == SQLITE_OK) {
		while ((rc = sqlite3_step(s)) == SQLITE_ROW) {}
		rc = sqlite3_reset(s);
	}
	if (n) sqlite3_clear_bindings(s);
	sqlite3 *db = sqlite3_db_handle(s);
	result[0] = sqlite3_last_insert_rowid(db);
	result[1] = sqlite3_changes64(db);
	return rc;
}

// What sqlite3_zigo_exec_all did. Must match execAllInfo in execall.go.
typedef struct {
	sqlite3_int64 last_insert_rowid; // After the last row that ran.
	sqlite3_int64 changes; // By all of them.
	sqlite3_int64 rows; // How many ran.
} zigo_exec_all_info;

// Does the same as sqlite3_zigo_exec for each of rows rows of n parameters,
// until one fails.
int sqlite3_zigo_exec_all(sqlite3_stmt *s, const zigo_value *params, int n, int rows, zigo_exec_all_info *info)
{
	sqlite3 *db = sqlite3_db_handle(s);
	int rc = SQLITE_OK;
	*info = (zigo_exec_all_info){0};
	while (info->rows < rows) {
		// SQLite forgets this when the next row starts. It can be from
		// before the first one.
		if (info->rows && sqlite3_is_interrupted(db)) {
			rc = SQLITE_INTERRUPT;
			break;
		}
		sqlite3_int64 total = sqlite3_total_changes64(db);
		rc = zigo_bind(s, params + info->rows * n, n, SQLITE_STATIC);
		if (rc != SQLITE_OK) break;
		while ((rc = sqlite3_step(s)) == SQLITE_ROW) {}
		rc = sqlite3_reset(s);
		if (rc != SQLITE_OK) break;
		// sqlite3_changes64 is an earlier statement's if this one cannot
		// change rows.
		if (sqlite3_total_changes64(db) != total) info->changes += sqlite3_changes64(db);
		info->last_insert_rowid = sqlite3_last_insert_rowid(db);
		info->rows++;
	}
	if (n) sqlite3_clear_bindings(s);
	return rc;
}

static void zigo_test_abort(sqlite3_context *context, int n, sqlite3_value **args)
{
	(void)context, (void)n, (void)args;
	abort();
}

// Adds the SQL function zigo_test_abort() to a connection, for tests of what
// happens when SQLite panics.
int sqlite3_zigo_test_abort(sqlite3 *db)
{
	return sqlite3_create_function_v2(db, "zigo_test_abort", -1, SQLITE_UTF8, 0, zigo_test_abort, 0, 0, 0);
}

// A batch of rows. Must match batch in stmt.go.
typedef struct {
	const zigo_value *params; // Bound before the first step, then cleared.
	zigo_value *cells; // Room for max_rows rows of columns values.
	char *buf; // Holds the rows' strings and blobs.
	int nparams;
	// How many columns cells has room for. If the rows turn out to have
	// another number, fetch sets this, and returns SQLITE_ROW without rows.
	int columns;
	int max_rows;
	int cap; // buf's size.
	// Results.
	int rows;
	// Whether the batch is one row too large for buf, whose strings and
	// blobs are in SQLite's memory instead, until the next call.
	int direct;
	// Whether SQLite is on a row that did not fit in this batch.
	int pending;
	// Whether the statement has started: 0 for the first batch.
	int started;
	// How many times SQLite has prepared the statement again, as it does
	// when it starts after the schema changed. Its columns may differ.
	int reprepares;
} zigo_batch;

// Fetches up to max_rows rows. Returns SQLITE_ROW if there may be more,
// SQLITE_DONE after the last, or an error. Either way the batch holds the
// rows before that, and after SQLITE_DONE or an error the statement is
// reset.
int sqlite3_zigo_fetch(sqlite3_stmt *s, zigo_batch *b)
{
	int rc, used = 0;
	b->rows = 0;
	b->direct = 0;
	if (b->nparams) {
		// The statement keeps these after the call, so SQLite copies them.
		rc = zigo_bind(s, b->params, b->nparams, SQLITE_TRANSIENT);
		b->nparams = 0;
		if (rc != SQLITE_OK) return rc;
	}
	while (b->rows < b->max_rows) {
		if (b->pending) {
			b->pending = 0;
		} else {
			rc = sqlite3_step(s);
			if (!b->started) {
				b->started = 1;
				b->reprepares = sqlite3_stmt_status(s, SQLITE_STMTSTATUS_REPREPARE, 0);
				int columns = sqlite3_column_count(s);
				if (columns != b->columns) {
					b->columns = columns;
					if (rc == SQLITE_ROW) {
						b->pending = 1;
						return rc;
					}
				}
			}
			if (rc != SQLITE_ROW) {
				int reset = sqlite3_reset(s);
				return rc == SQLITE_DONE ? rc : reset != SQLITE_OK ? reset : rc;
			}
		}
		zigo_value *row = b->cells + (size_t)b->rows * b->columns;
		int fits = 1;
		for (int i = 0; i < b->columns && fits; i++) {
			zigo_value *c = &row[i];
			if (zigo_read(s, i, c) != SQLITE_OK) {
				sqlite3_reset(s);
				return SQLITE_NOMEM;
			}
			if (c->type == SQLITE_TEXT || c->type == SQLITE_BLOB) {
				fits = c->n <= b->cap - used;
				if (fits) {
					if (c->n) memcpy(b->buf + used, (const void *)(uintptr_t)c->v, c->n);
					c->v = used;
					used += c->n;
				}
			}
		}
		if (fits) {
			b->rows++;
			continue;
		}
		if (b->rows) {
			b->pending = 1;
			return SQLITE_ROW;
		}
		// Some of its columns are already offsets, so read them all again.
		for (int i = 0; i < b->columns; i++) {
			if (zigo_read(s, i, &row[i]) != SQLITE_OK) {
				sqlite3_reset(s);
				return SQLITE_NOMEM;
			}
		}
		b->rows = b->direct = 1;
		return SQLITE_ROW;
	}
	return SQLITE_ROW;
}

// A table keeps its rows in blocks of this many, and the last can have
// fewer. Must match tableBlockRows in table.go.
#define ZIGO_BLOCK_ROWS 1024

// A column's values in a block. Each is stored as its difference from base,
// in as few bytes as the block's largest difference needs: IDs, times and
// flags that are near each other take much less than 8 bytes. Must match
// tableColumn in table.go.
typedef struct {
	sqlite3_int64 base;
	// Where the differences are. Reading 8 bytes from any of them is safe, and
	// mask removes the others, so no branch on their width is needed. These
	// are offsets in the table's data until it stops moving, and then
	// addresses.
	uintptr_t data;
	sqlite3_uint64 mask;
	// Where the types are. Row i's is at i & type_mask: there is only one if
	// the values all have the same type.
	uintptr_t types;
	unsigned int type_mask;
	unsigned int width; // A difference's size in bytes: 0, 1, 2, 4 or 8.
} zigo_column;

// All of a statement's rows. Must match tableMemory in table.go.
typedef struct {
	zigo_column *columns; // Block by block.
	unsigned char *data;
	// A string or blob's value is where it is in text: its length, in one
	// byte, or 255 and then 4 bytes if it is 255 or more, and then its bytes.
	unsigned char *text;
	sqlite3_int64 rows;
	sqlite3_int64 columns_len, columns_cap;
	sqlite3_int64 data_len, data_cap;
	sqlite3_int64 text_len, text_cap;
	int ncolumns;
	int reprepares; // As in zigo_batch.
} zigo_table;

// The rows that are not in a block yet. Each column has room for cap values,
// which are next to each other, so that the compiler can use SIMD.
typedef struct {
	sqlite3_int64 *values;
	unsigned char *types;
	int rows, cap;
} zigo_rows;

void sqlite3_zigo_table_free(void *columns, void *data, void *text)
{
	free(columns);
	free(data);
	free(text);
}

// Makes room for n more items of size bytes in a block of memory. realloc
// moves large ones without copying them.
static int zigo_grow(void **block, sqlite3_int64 len, sqlite3_int64 *cap, sqlite3_int64 n, sqlite3_int64 size)
{
	sqlite3_int64 bytes, want = *cap;
	if (n <= want - len) return SQLITE_OK;
	if (__builtin_mul_overflow(want, 2, &want)) return SQLITE_NOMEM;
	if (want < len + n) want = len + n;
	if (want < 1024 / size) want = 1024 / size;
	if (__builtin_mul_overflow(want, size, &bytes)) return SQLITE_NOMEM;
	void *p = realloc(*block, bytes);
	if (!p) return SQLITE_NOMEM;
	*block = p;
	*cap = want;
	return SQLITE_OK;
}

#define ZIGO_PACK(T) do { \
	T *restrict out = (T *)to; \
	for (int i = 0; i < n; i++) out[i] = (T)((sqlite3_uint64)values[i] - base); \
} while (0)

// Moves the rows into a new block.
static int zigo_add_block(zigo_table *t, zigo_rows *r)
{
	int n = r->rows;
	// The most a column can take: 8 bytes a value, and a type for each, rounded
	// up to keep the next column aligned. The last 8 are for reading past the
	// last difference: see zigo_column.
	sqlite3_int64 most = (sqlite3_int64)n * 8 + (n + 7) / 8 * 8 + 8;
	if (zigo_grow((void **)&t->columns, t->columns_len, &t->columns_cap, t->ncolumns, sizeof *t->columns)) return SQLITE_NOMEM;
	for (int column = 0; column < t->ncolumns; column++) {
		if (zigo_grow((void **)&t->data, t->data_len, &t->data_cap, most, 1)) return SQLITE_NOMEM;
		sqlite3_int64 *restrict values = r->values + (size_t)column * r->cap;
		const unsigned char *types = r->types + (size_t)column * r->cap;
		int mixed = 0;
		for (int i = 0; i < n; i++) mixed |= types[i] ^ types[0];
		if (mixed) {
			// So that nulls do not need larger differences.
			int first = 0;
			while (types[first] == SQLITE_NULL) first++;
			for (int i = 0; i < n; i++) {
				if (types[i] == SQLITE_NULL) values[i] = values[first];
			}
		}
		sqlite3_int64 low = values[0], high = values[0];
		for (int i = 0; i < n; i++) {
			low = values[i] < low ? values[i] : low;
			high = values[i] > high ? values[i] : high;
		}
		sqlite3_uint64 base = low, range = (sqlite3_uint64)high - base, mask;
		unsigned char *to = t->data + t->data_len;
		int width;
		if (range == 0) {
			width = 0;
			mask = 0;
		} else if (range <= 0xff) {
			width = 1;
			mask = 0xff;
			ZIGO_PACK(unsigned char);
		} else if (range <= 0xffff) {
			width = 2;
			mask = 0xffff;
			ZIGO_PACK(unsigned short);
		} else if (range <= 0xffffffff) {
			width = 4;
			mask = 0xffffffff;
			ZIGO_PACK(unsigned int);
		} else {
			width = 8;
			mask = ~(sqlite3_uint64)0;
			ZIGO_PACK(sqlite3_uint64);
		}
		sqlite3_int64 used = (sqlite3_int64)n * width;
		int ntypes = mixed ? n : 1;
		memcpy(to + used, types, ntypes);
		t->columns[t->columns_len++] = (zigo_column){
			.base = low, .data = t->data_len, .mask = mask, .types = t->data_len + used,
			.type_mask = mixed ? ZIGO_BLOCK_ROWS - 1 : 0, .width = width,
		};
		t->data_len += (used + ntypes + 7) / 8 * 8;
	}
	t->rows += n;
	r->rows = 0;
	return SQLITE_OK;
}

// Makes room for more rows. Few queries have many, so it starts small.
static int zigo_grow_rows(zigo_rows *r, int columns)
{
	int cap = r->cap ? 4 * r->cap : 16;
	void *values = realloc(r->values, (size_t)cap * columns * sizeof *r->values);
	if (!values) return SQLITE_NOMEM;
	r->values = values;
	void *types = realloc(r->types, (size_t)cap * columns);
	if (!types) return SQLITE_NOMEM;
	r->types = types;
	// Each column moves further, so the last goes first.
	for (size_t i = columns; i-- > 1;) {
		memmove(r->values + i * cap, r->values + i * r->cap, r->cap * sizeof *r->values);
		memmove(r->types + i * cap, r->types + i * r->cap, r->cap);
	}
	r->cap = cap;
	return SQLITE_OK;
}

static int zigo_add_row(sqlite3_stmt *s, zigo_table *t, zigo_rows *r)
{
	if (r->rows == r->cap && (r->cap == ZIGO_BLOCK_ROWS ? zigo_add_block(t, r) : zigo_grow_rows(r, t->ncolumns))) {
		return SQLITE_NOMEM;
	}
	sqlite3_int64 *value = r->values + r->rows;
	unsigned char *type = r->types + r->rows;
	for (int i = 0; i < t->ncolumns; i++, value += r->cap, type += r->cap) {
		zigo_value c;
		if (zigo_read(s, i, &c)) return SQLITE_NOMEM;
		*type = c.type;
		switch (c.type) {
		case SQLITE_INTEGER:
		case SQLITE_FLOAT:
			*value = c.v;
			break;
		case SQLITE_TEXT:
		case SQLITE_BLOB: {
			if (zigo_grow((void **)&t->text, t->text_len, &t->text_cap, 5 + (sqlite3_int64)c.n, 1)) return SQLITE_NOMEM;
			*value = t->text_len;
			unsigned char *to = t->text + t->text_len;
			if (c.n < 255) {
				*to++ = c.n;
			} else {
				*to++ = 255;
				memcpy(to, &c.n, 4);
				to += 4;
			}
			if (c.n) memcpy(to, (const void *)(uintptr_t)c.v, c.n);
			t->text_len = to + c.n - t->text;
			break;
		}
		default:
			*value = 0;
		}
	}
	r->rows++;
	return SQLITE_OK;
}

// Binds the parameters, and adds all of the statement's rows to t, which
// starts zeroed. Returns SQLITE_OK, and then the caller frees t's memory, or
// an error. Either way, it resets the statement.
int sqlite3_zigo_table(sqlite3_stmt *s, const zigo_value *params, int n, zigo_table *t)
{
	// As in sqlite3_zigo_exec, SQLite need not copy the parameters.
	int rc = zigo_bind(s, params, n, SQLITE_STATIC);
	int failed = rc;
	zigo_rows rows = {0};
	if (rc == SQLITE_OK) {
		rc = sqlite3_step(s);
		t->ncolumns = sqlite3_column_count(s);
		t->reprepares = sqlite3_stmt_status(s, SQLITE_STMTSTATUS_REPREPARE, 0);
		while (rc == SQLITE_ROW && (failed = zigo_add_row(s, t, &rows)) == SQLITE_OK) rc = sqlite3_step(s);
		if (rc == SQLITE_DONE && rows.rows) failed = zigo_add_block(t, &rows);
		rc = sqlite3_reset(s);
		free(rows.values);
		free(rows.types);
	}
	if (n) sqlite3_clear_bindings(s);
	if (failed != SQLITE_OK) rc = failed;
	if (rc != SQLITE_OK) {
		sqlite3_zigo_table_free(t->columns, t->data, t->text);
		memset(t, 0, sizeof *t);
	}
	for (sqlite3_int64 i = 0; i < t->columns_len; i++) {
		t->columns[i].data += (uintptr_t)t->data;
		t->columns[i].types += (uintptr_t)t->data;
	}
	return rc;
}
