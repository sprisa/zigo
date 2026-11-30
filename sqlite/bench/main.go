// Command bench compares SQLite drivers for Go, and SQLite in plain C. It
// builds and runs each in a process of its own, and prints Markdown tables.
//
// Run it on Linux, with a C compiler for the drivers that need cgo:
//
//	go run . -rounds 5 -dir /path/on/a/real/disk
//
// The benchmarks, in app, are from github.com/cvilsmeier/go-sqlite-bench.
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sprisa/zigo/sqlite/bench/cbuild"
)

type driver struct {
	name, title string
	cgo         bool
}

// groups are drivers that can be compared with each other: database/sql adds
// its own costs.
var groups = []struct {
	title   string
	drivers []driver
}{
	{"database/sql", []driver{
		{"zigosql", "**zigo**", false},
		{"mattn", "mattn (cgo)", true},
		{"modernc", "modernc", false},
		{"ncruces", "ncruces", false},
	}},
	{"Their own APIs", []driver{
		{"zigo", "**zigo**", false},
		{"zombie", "zombiezen", false},
		{"sqinn", "sqinn (subprocess)", false},
		{"eaton", "eatonphil (cgo)", true},
		{"c", "plain C", true},
	}},
}

func main() {
	log.SetFlags(0)
	rounds := flag.Int("rounds", 5, "times to run each driver")
	dir := flag.String("dir", "", "directory for the databases (default a temporary one)")
	only := flag.String("only", "", "comma-separated drivers to run")
	raw := flag.String("raw", "", "also write every result to this file")
	flag.Parse()

	work, err := os.MkdirTemp(*dir, "sqlite-bench-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(work)

	var drivers []driver
	for _, g := range groups {
		for _, d := range g.drivers {
			if *only != "" && !slices.Contains(strings.Split(*only, ","), d.name) {
				continue
			}
			if err := build(work, d); err != nil {
				log.Printf("skipping %s: %v", d.name, err)
				continue
			}
			drivers = append(drivers, d)
		}
	}

	results := map[string]map[string][]int{} // By test, then driver.
	var tests []string
	var all bytes.Buffer
	for round := range *rounds {
		for i := range drivers {
			// Start each round with a different driver.
			d := drivers[(i+round)%len(drivers)]
			log.Printf("round %d of %d: %s", round+1, *rounds, d.name)
			out, err := exec.Command(filepath.Join(work, d.name), filepath.Join(work, "bench.db")).CombinedOutput()
			if err != nil {
				log.Fatalf("%s: %v\n%s", d.name, err, out)
			}
			fmt.Fprintf(&all, "# round %d, %s\n%s", round+1, d.name, out)
			scanner := bufio.NewScanner(bytes.NewReader(out))
			for scanner.Scan() {
				m := regexp.MustCompile(`^(\S+) - (insert|query)\s+- \S+\s+-\s+(\d+)$`).FindStringSubmatch(scanner.Text())
				if m == nil {
					continue
				}
				test := m[1] + " " + m[2]
				ms, _ := strconv.Atoi(m[3])
				if results[test] == nil {
					results[test] = map[string][]int{}
					tests = append(tests, test)
				}
				results[test][d.name] = append(results[test][d.name], ms)
			}
		}
	}
	if *raw != "" {
		if err := os.WriteFile(*raw, all.Bytes(), 0o644); err != nil {
			log.Print(err)
		}
	}

	for _, g := range groups {
		var columns []driver
		for _, d := range g.drivers {
			if slices.ContainsFunc(drivers, func(o driver) bool { return o.name == d.name }) {
				columns = append(columns, d)
			}
		}
		if len(columns) == 0 {
			continue
		}
		fmt.Printf("\n### %s\n\nBest of %d runs in milliseconds, with the slowest in parentheses.\n\n| |", g.title, *rounds)
		for _, d := range columns {
			fmt.Printf(" %s |", d.title)
		}
		fmt.Printf("\n| --- |%s\n", strings.Repeat(" --- |", len(columns)))
		for _, test := range tests {
			fmt.Printf("| %s |", test)
			for _, d := range columns {
				if ms := results[test][d.name]; len(ms) > 0 {
					fmt.Printf(" %d (%d) |", slices.Min(ms), slices.Max(ms))
				} else {
					fmt.Print(" |")
				}
			}
			fmt.Println()
		}
	}
	fmt.Print("\n### Binary size\n\n| Driver | MiB |\n| --- | --- |\n")
	for _, d := range drivers {
		if info, err := os.Stat(filepath.Join(work, d.name)); err == nil {
			fmt.Printf("| %s | %.1f |\n", d.name, float64(info.Size())/(1<<20))
		}
	}
}

func build(work string, d driver) error {
	if d.name == "c" {
		return cbuild.Build(work, filepath.Join("c", "bench.c"), filepath.Join(work, "c"))
	}
	if d.name == "sqinn" && os.Getenv("SQINN_PATH") == "" && !sqinnBundled() {
		return fmt.Errorf("sqinn-go has no binary for this platform; set SQINN_PATH to one built from source")
	}
	cmd := exec.Command("go", "build", "-o", filepath.Join(work, d.name), "./cmd/"+d.name)
	cgo := "0"
	if d.cgo {
		cgo = "1"
	}
	cmd.Env = append(os.Environ(), "CGO_ENABLED="+cgo)
	return output(cmd)
}

func sqinnBundled() bool {
	out, err := exec.Command("go", "env", "GOARCH").Output()
	return err == nil && strings.TrimSpace(string(out)) == "amd64"
}

func output(cmd *exec.Cmd) error {
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v\n%s", err, out)
	}
	return nil
}
