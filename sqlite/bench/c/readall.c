// The C baseline for ../readall: reads 1M rows on each of several
// connections, and with "keep", keeps them, copying their strings.
#include <pthread.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <time.h>
#include "sqlite3.h"

#define CHECK(c) do { if (!(c)) { fprintf(stderr, "%s:%d: %s failed\n", __FILE__, __LINE__, #c); exit(1); } } while (0)

typedef struct { long id; sqlite3_int64 created; char *email; int email_len, active; } user;

static const char *path;
static int keep;

static void *reader(void *arg)
{
	sqlite3 *db;
	sqlite3_stmt *s;
	user *users = 0;
	int rc, n = 0, cap = 0;
	sqlite3_int64 sum = 0;
	(void)arg;
	CHECK(sqlite3_open_v2(path, &db, SQLITE_OPEN_READWRITE | SQLITE_OPEN_NOMUTEX, 0) == SQLITE_OK);
	CHECK(sqlite3_prepare_v2(db, "SELECT id,created,email,active FROM users ORDER BY id", -1, &s, 0) == SQLITE_OK);
	while ((rc = sqlite3_step(s)) == SQLITE_ROW) {
		user u = {.id = sqlite3_column_int64(s, 0), .created = sqlite3_column_int64(s, 1)};
		const char *email = (const char *)sqlite3_column_text(s, 2);
		u.email_len = sqlite3_column_bytes(s, 2);
		u.active = sqlite3_column_int(s, 3);
		sum += u.id + u.created + email[0] + u.email_len + u.active;
		if (keep) {
			CHECK((u.email = malloc(u.email_len + 1)));
			memcpy(u.email, email, u.email_len);
			u.email[u.email_len] = 0;
			if (n == cap) {
				cap = cap ? 2 * cap : 64;
				CHECK((users = realloc(users, cap * sizeof *users)));
			}
			users[n] = u;
		}
		n++;
	}
	CHECK(rc == SQLITE_DONE && n == 1000000 && sum > 0);
	sqlite3_finalize(s);
	sqlite3_close(db);
	return users;
}

int main(int argc, char **argv)
{
	CHECK(argc == 5);
	keep = !strcmp(argv[1], "keep");
	int connections = atoi(argv[2]), runs = atoi(argv[3]);
	path = argv[4];
	CHECK(connections <= 64);
	for (int run = 0; run < runs; run++) {
		pthread_t threads[64];
		void *users[64];
		struct timespec a, b;
		clock_gettime(CLOCK_MONOTONIC, &a);
		for (int i = 0; i < connections; i++) CHECK(pthread_create(&threads[i], 0, reader, 0) == 0);
		for (int i = 0; i < connections; i++) pthread_join(threads[i], &users[i]);
		clock_gettime(CLOCK_MONOTONIC, &b);
		printf("%.1f\n", (b.tv_sec - a.tv_sec) * 1e3 + (b.tv_nsec - a.tv_nsec) / 1e6);
		for (int i = 0; i < connections; i++) {
			if (!users[i]) continue;
			for (int j = 0; j < 1000000; j++) free(((user *)users[i])[j].email);
			free(users[i]);
		}
	}
	return 0;
}
