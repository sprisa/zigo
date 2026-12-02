package main

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// An image's file leaves out runs of zeros, and loads into the same memory.
func TestFileData(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	// Each segment's file-backed part is made of these, after each other.
	pieces := [][]int{
		{}, {0}, {5}, {minZeroRun - 1}, {minZeroRun}, {minZeroRun + 1}, {3 * minZeroRun},
	}
	for trial := range 500 {
		img := &image{}
		var want []byte
		var start uint64
		for range r.IntN(4) + 1 {
			var b []byte
			for range r.IntN(6) {
				p := pieces[r.IntN(len(pieces))]
				if len(p) == 0 {
					continue
				}
				b = append(b, make([]byte, p[0])...)
				for range r.IntN(3) {
					b = append(b, byte(r.IntN(255)+1))
				}
			}
			start += uint64(r.IntN(3)) * 4096
			s := segment{
				start: start, end: start + uint64(len(b)) + 1 + uint64(r.IntN(2)*100),
				data: uint32(len(img.data)), size: uint32(len(b)),
				writable: r.IntN(2) == 0, executable: r.IntN(2) == 0,
			}
			img.data = append(img.data, b...)
			img.segments = append(img.segments, s)
			start = s.end
		}
		img.memSize = start
		want = load(t, img.data, img.segments, img.memSize)

		data, segments := img.fileData()
		if got := load(t, data, segments, img.memSize); !bytes.Equal(got, want) {
			t.Fatalf("trial %d: the image loads differently", trial)
		}
		// Each segment is in parts, one after another, with its permissions.
		i := 0
		for _, s := range img.segments {
			at := s.start
			for ; i < len(segments) && segments[i].start < s.end; i++ {
				p := segments[i]
				if p.start != at || p.end > s.end || p.writable != s.writable || p.executable != s.executable {
					t.Fatalf("trial %d: part %+v of %+v", trial, p, s)
				}
				b := data[p.data:][:p.size]
				// Only a segment's first part can start with zeros, fewer than
				// minZeroRun.
				if p.size > 0 && (b[len(b)-1] == 0 || p.start != s.start && b[0] == 0) || bytes.Contains(b, make([]byte, minZeroRun)) {
					t.Fatalf("trial %d: part %+v of %+v has zeros it could leave out", trial, p, s)
				}
				at = p.end
			}
			if at != s.end {
				t.Fatalf("trial %d: the parts of %+v end at %d", trial, s, at)
			}
		}
		if i != len(segments) {
			t.Fatalf("trial %d: there are parts after the last segment", trial)
		}
	}
}

// load returns the memory that the loader would make of segments.
func load(t *testing.T, data []byte, segments []segment, memSize uint64) []byte {
	t.Helper()
	mem := make([]byte, memSize)
	for _, s := range segments {
		if s.start+uint64(s.size) > s.end || s.end > memSize {
			t.Fatalf("segment %+v does not fit", s)
		}
		copy(mem[s.start:], data[s.data:][:s.size])
	}
	return mem
}

// imageSizeBudget is the most that each library's images may take up, for
// all platforms together, about 2% more than when the budget was set. Raise
// it only on purpose: images grow with every platform, and every program
// that uses the library.
var imageSizeBudget = map[string]int64{
	"examples/ghostty":       7986 << 10,
	"examples/hello":         63 << 10,
	"examples/io":            109 << 10,
	"examples/modules":       21 << 10,
	"examples/shared/first":  36 << 10,
	"examples/shared/second": 52 << 10,
	"examples/streams":       59 << 10,
	"examples/values":        54 << 10,
	"examples/words":         26 << 10,
	"examples/xxh64":         30 << 10,
	"tests/basic":            100 << 10,
	"tests/byvalue":          1547 << 10,
	"tests/fastmode":         51 << 10,
	"tests/functions":        74 << 10,
	"tests/io":               194 << 10,
	"tests/libc":             212 << 10,
	"tests/portable":         43 << 10,
	"tests/streams":          198 << 10,
	"tests/tasks":            262 << 10,
	"tests/threadlocal":      55 << 10,
	"tests/values":           203 << 10,
	"sqlite/lib":             6238 << 10,
}

// Committed images stay small: they leave out runs of zeros, and are within
// their budgets.
func TestImagesStaySmall(t *testing.T) {
	segmentRE := regexp.MustCompile(`\{Start: \d+, End: \d+, Data: (\d+), Size: (\d+),`)
	var dirs []string
	for _, lib := range libraryDirs(t) {
		// A library is in its directory, or with others, in one below it.
		for _, pattern := range []string{implDir, filepath.Join("*", implDir)} {
			found, err := filepath.Glob(filepath.Join(lib, pattern))
			if err != nil {
				t.Fatal(err)
			}
			dirs = append(dirs, found...)
		}
	}
	seen := map[string]bool{}
	for _, dir := range dirs {
		images, err := filepath.Glob(filepath.Join(dir, "*.zigo"))
		if err != nil {
			t.Fatal(err)
		}
		if len(images) == 0 {
			continue
		}
		lib := filepath.ToSlash(filepath.Dir(dir))
		seen[lib] = true
		var total int64
		for _, path := range images {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			total += int64(len(data))
			src, err := os.ReadFile(strings.TrimSuffix(path, ".zigo") + ".go")
			if err != nil {
				t.Fatal(err)
			}
			for _, m := range segmentRE.FindAllStringSubmatch(string(src), -1) {
				at, _ := strconv.Atoi(m[1])
				size, _ := strconv.Atoi(m[2])
				if bytes.Contains(data[at:][:size], make([]byte, minZeroRun)) {
					t.Errorf("%s has a run of %d zeros or more: run go generate", path, minZeroRun)
				}
			}
		}
		if budget, ok := imageSizeBudget[lib]; !ok {
			t.Errorf("%s has no budget in imageSizeBudget; its images take up %s", lib, sizeString(total))
		} else if total > budget {
			t.Errorf("%s: its images take up %s, over their %s budget", lib, sizeString(total), sizeString(budget))
		}
	}
	for lib := range imageSizeBudget {
		if !seen[lib] {
			t.Errorf("imageSizeBudget has %s, which has no images", lib)
		}
	}
}

func sizeString(n int64) string {
	return fmt.Sprintf("%d bytes (%.1f KiB)", n, float64(n)/1024)
}
