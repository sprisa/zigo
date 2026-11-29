// Command readall compares ways to read all of a query's rows with package
// sqlite's own API, and with plain C. Each reads 1M rows on each of several
// connections. The drivers' benchmarks, in the parent directory, do not use
// these: there, every driver's rows are appended to a slice.
//
// Run it on Linux, with a C compiler:
//
//	go run ./readall -dir /path/on/a/real/disk
package main

import (
	"bytes"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sprisa/zigo/sqlite"
	"github.com/sprisa/zigo/sqlite/bench/cbuild"
)

const rows = 1_000_000

// modes are what to do with the rows. Each reads every column.
var modes = []struct{ name, title string }{
	{"c-read", "C: read the rows, and keep nothing"},
	{"read", "zigo: `Step`, and keep nothing"},
	{"c-keep", "C: copy the strings, and keep the rows"},
	{"append", "zigo: `Step`, and `append` to a `[]User`"},
	{"collect", "zigo: `Collect` into a `[]User`"},
	{"table", "zigo: `Table`, then read every row"},
}

func main() {
	log.SetFlags(0)
	dir := flag.String("dir", "", "directory for the database (default a temporary one)")
	processes := flag.Int("processes", 5, "times to start each program")
	runs := flag.Int("runs", 5, "times each program reads the rows")
	mode := flag.String("mode", "", "internal: read the rows this way")
	connections := flag.Int("connections", 0, "internal: the number of connections")
	flag.Parse()
	if *mode != "" {
		for range *runs {
			fmt.Printf("%.1f\n", float64(read(flag.Arg(0), *mode, *connections).Microseconds())/1000)
		}
		return
	}

	work, err := os.MkdirTemp(*dir, "sqlite-readall-")
	check(err)
	defer os.RemoveAll(work)
	db := filepath.Join(work, "users.db")
	create(db)
	check(cbuild.Build(work, filepath.Join("c", "readall.c"), filepath.Join(work, "readall-c")))
	self, err := os.Executable()
	check(err)

	for _, n := range []int{1, 8} {
		times, memory := map[string][]float64{}, map[string][]int64{}
		for p := range *processes {
			for i := range modes {
				m := modes[(i+p)%len(modes)].name // Start with a different one each time.
				log.Printf("%d connections, process %d of %d: %s", n, p+1, *processes, m)
				cmd := exec.Command(self, "-mode", m, "-connections", strconv.Itoa(n), "-runs", strconv.Itoa(*runs), db)
				if name, ok := strings.CutPrefix(m, "c-"); ok {
					cmd = exec.Command(filepath.Join(work, "readall-c"), name, strconv.Itoa(n), strconv.Itoa(*runs), db)
				}
				var stdout bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, os.Stderr
				check(cmd.Run())
				best := []float64{}
				for _, f := range strings.Fields(stdout.String()) {
					ms, err := strconv.ParseFloat(f, 64)
					check(err)
					best = append(best, ms)
				}
				times[m] = append(times[m], slices.Min(best))
				// Linux reports kilobytes.
				memory[m] = append(memory[m], cmd.ProcessState.SysUsage().(*syscall.Rusage).Maxrss>>10)
			}
		}
		fmt.Printf("\n### %d connection(s), 1M rows each\n\n", n)
		fmt.Printf("Each process's best time of %d runs, and its peak memory: the best of %d processes, with the worst in parentheses.\n\n", *runs, *processes)
		fmt.Print("| | Time (ms) | Peak memory (MiB) |\n| --- | --- | --- |\n")
		for _, m := range modes {
			t, mem := times[m.name], memory[m.name]
			fmt.Printf("| %s | %.0f (%.0f) | %d (%d) |\n", m.title, slices.Min(t), slices.Max(t), slices.Min(mem), slices.Max(mem))
		}
	}
}

func check(err error) {
	if err != nil {
		log.Fatal(err)
	}
}

func create(path string) {
	c, err := sqlite.Open(path)
	check(err)
	check(c.Exec(`CREATE TABLE users (id INTEGER PRIMARY KEY NOT NULL, created INTEGER NOT NULL, email TEXT NOT NULL, active INTEGER NOT NULL);
		CREATE INDEX users_created ON users(created); BEGIN`))
	s, err := c.Prepare("INSERT INTO users VALUES(?,?,?,1)")
	check(err)
	for i := range rows {
		s.BindInt64(1, int64(i+1))
		s.BindInt64(2, 1696147200000+int64(i)*1000)
		s.BindText(3, fmt.Sprintf("user%d@example.com", i+1))
		_, err := s.Exec()
		check(err)
	}
	check(s.Close())
	check(c.Exec("COMMIT"))
	check(c.Close())
}

type user struct {
	id      int64
	created time.Time
	email   string
	active  bool
}

// read reads the rows on each connection, keeping each one's result until
// all have finished.
func read(path, mode string, connections int) time.Duration {
	kept := make([]any, connections)
	start := time.Now()
	var wg sync.WaitGroup
	for i := range connections {
		wg.Go(func() { kept[i] = readOn(path, mode) })
	}
	wg.Wait()
	took := time.Since(start)
	for _, k := range kept {
		if t, ok := k.(*sqlite.Table); ok {
			t.Close()
		}
	}
	return took
}

func readOn(path, mode string) any {
	c, err := sqlite.Open(path)
	check(err)
	defer c.Close()
	s, err := c.Prepare("SELECT id,created,email,active FROM users ORDER BY id")
	check(err)
	defer s.Close()
	n, sum := 0, int64(0)
	var kept any
	switch mode {
	case "read":
		for step(s) {
			email := s.ColumnRaw(2)
			sum += s.ColumnInt64(0) + s.ColumnInt64(1) + int64(email[0]) + int64(len(email)) + s.ColumnInt64(3)
			n++
		}
	case "append":
		var users []user
		for step(s) {
			users = append(users, user{s.ColumnInt64(0), time.UnixMilli(s.ColumnInt64(1)), s.ColumnText(2), s.ColumnBool(3)})
		}
		n, sum, kept = len(users), users[0].id, users
	case "collect":
		users, err := sqlite.Collect(s, func(r *sqlite.Row) user {
			return user{r.Int64(0), time.UnixMilli(r.Int64(1)), r.Text(2), r.Bool(3)}
		})
		check(err)
		n, sum, kept = len(users), users[0].id, users
	case "table":
		table, err := s.Table()
		check(err)
		for r := range table.All() {
			email := r.Raw(2)
			sum += r.Int64(0) + r.Int64(1) + int64(email[0]) + int64(len(email)) + r.Int64(3)
		}
		n, kept = table.NumRows(), table
	default:
		log.Fatalf("no mode %q", mode)
	}
	if n != rows || sum <= 0 {
		log.Fatalf("%s: read %d rows, with sum %d", mode, n, sum)
	}
	return kept
}

func step(s *sqlite.Stmt) bool {
	more, err := s.Step()
	check(err)
	return more
}
