// The benchmarks in ../app, in C, as a baseline: what SQLite can do without
// Go. The queries, and the memory allocated for their results, are the same.
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <time.h>
#include <unistd.h>
#include "sqlite3.h"

#define CHECK(c) do { if (!(c)) { fprintf(stderr, "%s:%d: %s failed\n", __FILE__, __LINE__, #c); exit(1); } } while (0)

typedef struct { int id; sqlite3_int64 created; char *email; int email_len; int active; } user;
typedef struct { int id; sqlite3_int64 created; int owner; char *text; int text_len; } item; // An article or comment.
typedef struct { user *v; int n, cap; } users;
typedef struct { item *v; int n, cap; } items;

#define PUSH(list, value) do { \
	if ((list)->n == (list)->cap) { \
		(list)->cap = (list)->cap ? 2 * (list)->cap : 1; \
		(list)->v = realloc((list)->v, (list)->cap * sizeof *(list)->v); \
		CHECK((list)->v); \
	} \
	(list)->v[(list)->n++] = (value); \
} while (0)

static void free_users(users *u) { for (int i = 0; i < u->n; i++) free(u->v[i].email); free(u->v); *u = (users){0}; }
static void free_items(items *t) { for (int i = 0; i < t->n; i++) free(t->v[i].text); free(t->v); *t = (items){0}; }

static char *copy(const void *p, int n)
{
	char *s = malloc(n + 1);
	CHECK(s);
	if (n) memcpy(s, p, n);
	s[n] = 0;
	return s;
}

static long long now_ms(void)
{
	struct timespec t;
	clock_gettime(CLOCK_MONOTONIC, &t);
	return t.tv_sec * 1000LL + t.tv_nsec / 1000000;
}

static const char *path;

static void report(const char *bench, const char *what, long long n) { printf("%s - %-6s - %-10s - %10lld\n", bench, what, "c", n); fflush(stdout); }

static void exec(sqlite3 *db, const char *sql)
{
	char *err = 0;
	if (sqlite3_exec(db, sql, 0, 0, &err) != SQLITE_OK) { fprintf(stderr, "%s: %s\n", sql, err); exit(1); }
}

static sqlite3 *open_db(void)
{
	sqlite3 *db;
	CHECK(sqlite3_open_v2(path, &db, SQLITE_OPEN_READWRITE | SQLITE_OPEN_CREATE | SQLITE_OPEN_NOMUTEX, 0) == SQLITE_OK);
	return db;
}

static sqlite3 *create_db(void)
{
	char name[4096];
	const char *suffixes[] = {"", "-shm", "-wal", "-journal"};
	for (int i = 0; i < 4; i++) { snprintf(name, sizeof name, "%s%s", path, suffixes[i]); unlink(name); }
	sqlite3 *db = open_db();
	exec(db, "PRAGMA journal_mode=DELETE; PRAGMA synchronous=FULL; PRAGMA foreign_keys=1; PRAGMA busy_timeout=5000;"
		"CREATE TABLE users (id INTEGER PRIMARY KEY NOT NULL, created INTEGER NOT NULL, email TEXT NOT NULL, active INTEGER NOT NULL);"
		"CREATE INDEX users_created ON users(created);"
		"CREATE TABLE articles (id INTEGER PRIMARY KEY NOT NULL, created INTEGER NOT NULL, userId INTEGER NOT NULL REFERENCES users(id), text TEXT NOT NULL);"
		"CREATE INDEX articles_created ON articles(created);"
		"CREATE INDEX articles_userId ON articles(userId);"
		"CREATE TABLE comments (id INTEGER PRIMARY KEY NOT NULL, created INTEGER NOT NULL, articleId INTEGER NOT NULL REFERENCES articles(id), text TEXT NOT NULL);"
		"CREATE INDEX comments_created ON comments(created);"
		"CREATE INDEX comments_articleId ON comments(articleId);");
	return db;
}

static void close_db(sqlite3 *db, const char *bench)
{
	struct stat st;
	CHECK(sqlite3_close(db) == SQLITE_OK);
	CHECK(stat(path, &st) == 0);
	report(bench, "dbsize", st.st_size);
}

static sqlite3_stmt *prepare(sqlite3 *db, const char *sql)
{
	sqlite3_stmt *s;
	CHECK(sqlite3_prepare_v2(db, sql, -1, &s, 0) == SQLITE_OK);
	return s;
}

static void insert_users(sqlite3 *db, const user *v, int n)
{
	sqlite3_stmt *s = prepare(db, "INSERT INTO users(id,created,email,active) VALUES(?,?,?,?)");
	for (int i = 0; i < n; i++) {
		sqlite3_bind_int64(s, 1, v[i].id);
		sqlite3_bind_int64(s, 2, v[i].created);
		sqlite3_bind_text(s, 3, v[i].email, v[i].email_len, SQLITE_STATIC);
		sqlite3_bind_int64(s, 4, v[i].active);
		CHECK(sqlite3_step(s) == SQLITE_DONE && sqlite3_reset(s) == SQLITE_OK);
	}
	sqlite3_finalize(s);
}

static void insert_items(sqlite3 *db, const char *sql, const item *v, int n)
{
	sqlite3_stmt *s = prepare(db, sql);
	for (int i = 0; i < n; i++) {
		sqlite3_bind_int64(s, 1, v[i].id);
		sqlite3_bind_int64(s, 2, v[i].created);
		sqlite3_bind_int64(s, 3, v[i].owner);
		sqlite3_bind_text(s, 4, v[i].text, v[i].text_len, SQLITE_STATIC);
		CHECK(sqlite3_step(s) == SQLITE_DONE && sqlite3_reset(s) == SQLITE_OK);
	}
	sqlite3_finalize(s);
}

#define INSERT_ARTICLE "INSERT INTO articles(id,created,userId,text) VALUES(?,?,?,?)"
#define INSERT_COMMENT "INSERT INTO comments(id,created,articleId,text) VALUES(?,?,?,?)"

static user column_user(sqlite3_stmt *s)
{
	user u = {.id = sqlite3_column_int(s, 0), .created = sqlite3_column_int64(s, 1)};
	const void *email = sqlite3_column_text(s, 2);
	u.email_len = sqlite3_column_bytes(s, 2);
	u.email = copy(email, u.email_len);
	u.active = sqlite3_column_int(s, 3);
	return u;
}

static item column_item(sqlite3_stmt *s, int i)
{
	item t = {.id = sqlite3_column_int(s, i), .created = sqlite3_column_int64(s, i+1), .owner = sqlite3_column_int(s, i+2)};
	const void *text = sqlite3_column_text(s, i+3);
	t.text_len = sqlite3_column_bytes(s, i+3);
	t.text = copy(text, t.text_len);
	return t;
}

static users find_users(sqlite3 *db)
{
	users found = {0};
	sqlite3_stmt *s = prepare(db, "SELECT id,created,email,active FROM users ORDER BY id");
	int rc;
	while ((rc = sqlite3_step(s)) == SQLITE_ROW) PUSH(&found, column_user(s));
	CHECK(rc == SQLITE_DONE);
	sqlite3_finalize(s);
	return found;
}

#define JOIN "SELECT users.id, users.created, users.email, users.active," \
	" articles.id, articles.created, articles.userId, articles.text," \
	" comments.id, comments.created, comments.articleId, comments.text FROM users" \
	" LEFT JOIN articles ON articles.userId = users.id" \
	" LEFT JOIN comments ON comments.articleId = articles.id"

// Reads joined rows, keeping each user, article and comment once. IDs start
// at 1 and are dense, so arrays find the ones already kept.
static void find_all(sqlite3 *db, const char *sql, const char *email, users *u, items *a, items *c, char *seen[3])
{
	sqlite3_stmt *s = prepare(db, sql);
	if (email) sqlite3_bind_text(s, 1, email, -1, SQLITE_STATIC);
	int rc;
	while ((rc = sqlite3_step(s)) == SQLITE_ROW) {
		// Like the Go versions, read and copy every column of every row.
		user row_user = column_user(s);
		item article = column_item(s, 4), comment = column_item(s, 8);
		if (!seen[0][row_user.id]) { seen[0][row_user.id] = 1; PUSH(u, row_user); } else free(row_user.email);
		if (!seen[1][article.id]) { seen[1][article.id] = 1; PUSH(a, article); } else free(article.text);
		if (!seen[2][comment.id]) { seen[2][comment.id] = 1; PUSH(c, comment); } else free(comment.text);
	}
	CHECK(rc == SQLITE_DONE);
	sqlite3_finalize(s);
}

static users make_users(int n, const char *format)
{
	users u = {0};
	char email[64];
	for (int i = 1; i <= n; i++) {
		int len = snprintf(email, sizeof email, format, i);
		PUSH(&u, ((user){i, 1696147200000LL + i * 60000LL, copy(email, len), len, 1}));
	}
	return u;
}

static void insert_all(sqlite3 *db, const users *u)
{
	exec(db, "BEGIN");
	insert_users(db, u->v, u->n);
	exec(db, "COMMIT");
}

static void simple(void)
{
	sqlite3 *db = create_db();
	users u = make_users(1000000, "user%08d@example.com");
	long long t = now_ms();
	insert_all(db, &u);
	report("1_simple", "insert", now_ms() - t);
	t = now_ms();
	users found = find_users(db);
	report("1_simple", "query", now_ms() - t);
	CHECK(found.n == u.n && strcmp(found.v[9].email, u.v[9].email) == 0);
	close_db(db, "1_simple");
	free_users(&u);
	free_users(&found);
}

static void alloc_seen(char *seen[3]) { for (int i = 0; i < 3; i++) CHECK((seen[i] = calloc(500000, 1))); }
static void free_seen(char *seen[3]) { for (int i = 0; i < 3; i++) free(seen[i]); }

static void real(void)
{
	const char *text = "text text text text text text text text text text text text";
	int len = strlen(text), article = 0, comment = 0;
	sqlite3 *db = create_db();
	users u = make_users(100, "user%08d@example.com");
	long long created = 1755388800000LL, t = now_ms();
	for (int i = 0; i < u.n; i++) {
		exec(db, "BEGIN");
		u.v[i].created = created += 1000;
		insert_users(db, &u.v[i], 1);
		for (int j = 0; j < 20; j++) {
			item a = {++article, created += 1000, i + 1, (char *)text, len};
			insert_items(db, INSERT_ARTICLE, &a, 1);
			for (int k = 0; k < 20; k++) {
				item c = {++comment, created += 1000, article, (char *)text, len};
				insert_items(db, INSERT_COMMENT, &c, 1);
			}
		}
		exec(db, "COMMIT");
	}
	report("2_real", "insert", now_ms() - t);
	char *seen[3];
	alloc_seen(seen);
	users fu = {0};
	items fa = {0}, fc = {0};
	t = now_ms();
	for (int i = 0; i < u.n; i++)
		find_all(db, JOIN " WHERE users.email = ? ORDER BY users.created, articles.created, comments.created", u.v[i].email, &fu, &fa, &fc, seen);
	report("2_real", "query", now_ms() - t);
	CHECK(fu.n == 100 && fa.n == 2000 && fc.n == 40000);
	close_db(db, "2_real");
	free_seen(seen);
	free_users(&u); free_users(&fu); free_items(&fa); free_items(&fc);
}

static void complex_(void)
{
	sqlite3 *db = create_db();
	users u = make_users(200, "user%08d@example.com");
	items a = {0}, c = {0};
	for (int i = 1; i <= 20000; i++) PUSH(&a, ((item){i, 1696147200000LL + i * 60000LL, (i - 1) / 100 + 1, copy("article text", 12), 12}));
	for (int i = 1; i <= 400000; i++) PUSH(&c, ((item){i, 1696147200000LL + i * 60000LL, (i - 1) / 20 + 1, copy("comment text", 12), 12}));
	long long t = now_ms();
	insert_all(db, &u);
	exec(db, "BEGIN");
	insert_items(db, INSERT_ARTICLE, a.v, a.n);
	exec(db, "COMMIT; BEGIN");
	insert_items(db, INSERT_COMMENT, c.v, c.n);
	exec(db, "COMMIT");
	report("3_complex", "insert", now_ms() - t);
	char *seen[3];
	alloc_seen(seen);
	users fu = {0};
	items fa = {0}, fc = {0};
	t = now_ms();
	find_all(db, JOIN " ORDER BY users.created,  articles.created, comments.created", 0, &fu, &fa, &fc, seen);
	report("3_complex", "query", now_ms() - t);
	CHECK(fu.n == u.n && fa.n == a.n && fc.n == c.n);
	close_db(db, "3_complex");
	free_seen(seen);
	free_users(&u); free_items(&a); free_items(&c);
	free_users(&fu); free_items(&fa); free_items(&fc);
}

static void many(int n)
{
	char bench[32];
	snprintf(bench, sizeof bench, "4_many/%04d", n);
	sqlite3 *db = create_db();
	users u = make_users(n, "user%08d@example.com");
	insert_all(db, &u);
	long long t = now_ms();
	for (int i = 0; i < 1000; i++) {
		users found = find_users(db);
		CHECK(found.n == n);
		free_users(&found);
	}
	report(bench, "query", now_ms() - t);
	close_db(db, bench);
	free_users(&u);
}

static void large(int size)
{
	char bench[32];
	snprintf(bench, sizeof bench, "5_large/%06d", size);
	sqlite3 *db = create_db();
	char *email = malloc(size + 1);
	CHECK(email);
	memset(email, 'a', size);
	users u = {0};
	for (int i = 1; i <= 10000; i++) PUSH(&u, ((user){i, 1696147200000LL + i * 1000LL, email, size, 1}));
	insert_all(db, &u);
	long long t = now_ms();
	users found = find_users(db);
	report(bench, "query", now_ms() - t);
	CHECK(found.n == u.n && found.v[0].email_len == size);
	close_db(db, bench);
	free_users(&found);
	free(u.v);
	free(email);
}

static void *reader(void *arg)
{
	(void)arg;
	sqlite3 *db = open_db();
	exec(db, "PRAGMA foreign_keys=1; PRAGMA busy_timeout=5000");
	users found = find_users(db);
	CHECK(found.n == 1000000);
	for (int i = 0; i < found.n; i++) CHECK(found.v[i].id == i + 1 && memcmp(found.v[i].email, "user", 4) == 0);
	// The Go versions leave the memory for the garbage collector.
	CHECK(sqlite3_close(db) == SQLITE_OK);
	return 0;
}

static void concurrent(int n)
{
	char bench[32];
	snprintf(bench, sizeof bench, "6_concurrent/%d", n);
	sqlite3 *db = create_db();
	users u = make_users(1000000, "user%d@example.com");
	insert_all(db, &u);
	sqlite3_close(db);
	pthread_t threads[16];
	long long t = now_ms();
	for (int i = 0; i < n; i++) CHECK(pthread_create(&threads[i], 0, reader, 0) == 0);
	for (int i = 0; i < n; i++) pthread_join(threads[i], 0);
	report(bench, "query", now_ms() - t);
	free_users(&u);
}

int main(int argc, char **argv)
{
	CHECK(argc == 2);
	path = argv[1];
	simple();
	real();
	complex_();
	many(10); many(100); many(1000);
	large(50000); large(100000); large(200000);
	concurrent(2); concurrent(4); concurrent(8);
	return 0;
}
