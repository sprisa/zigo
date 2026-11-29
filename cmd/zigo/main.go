// Command zigo builds a Zig library for Go and generates its Go wrappers.
//
// Usage:
//
//	zigo [flags] library.zig
//
// For each supported platform, zigo compiles library.zig with Zig, links it
// into a self-contained memory image, and writes the image and Go source into
// the output package:
//
//	zigo.go                    a Go function for each `export fn`
//	zigo_linux_<arch>.go       the image description and function offsets
//	zigo_linux_<arch>.img      the image contents
//	zigo_other.go              stubs for platforms zigo does not support yet
//
// Commit the generated files: building the Go package then needs only Go.
// Typically run with go generate:
//
//	//go:generate go run github.com/sprisa/zigo/cmd/zigo walk.zig
//
// Each package holds at most one zigo library.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

func main() {
	out := flag.String("o", ".", "output Go package `directory`")
	pkg := flag.String("pkg", "", "Go package `name` (default $GOPACKAGE, else the output directory's name)")
	optimize := flag.String("O", "ReleaseSafe", "Zig optimize `mode`: ReleaseSafe, ReleaseFast, ReleaseSmall or Debug")
	trim := flag.String("trim", "", "`prefix` to remove from Zig function names in Go names")
	keep := flag.Bool("keep", false, "keep the intermediate Zig build files and print where")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: zigo [flags] library.zig")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	if err := generate(flag.Arg(0), *out, *pkg, *optimize, *trim, *keep); err != nil {
		fmt.Fprintln(os.Stderr, "zigo:", err)
		os.Exit(1)
	}
}

var optimizeModes = []string{"ReleaseSafe", "ReleaseFast", "ReleaseSmall", "Debug"}

func generate(lib, out, pkg, optimize, trim string, keep bool) error {
	if !slices.Contains(optimizeModes, optimize) {
		return fmt.Errorf("unknown optimize mode %q", optimize)
	}
	lib, err := filepath.Abs(lib)
	if err != nil {
		return err
	}
	if _, err := os.Stat(lib); err != nil {
		return err
	}
	if pkg == "" {
		pkg = os.Getenv("GOPACKAGE")
	}
	if pkg == "" {
		abs, err := filepath.Abs(out)
		if err != nil {
			return err
		}
		pkg = filepath.Base(abs)
	}
	if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(pkg) {
		return fmt.Errorf("%q is not a valid Go package name; set -pkg", pkg)
	}

	work, err := os.MkdirTemp("", "zigo-")
	if err != nil {
		return err
	}
	if keep {
		fmt.Fprintln(os.Stderr, "zigo: build files in", work)
	} else {
		defer os.RemoveAll(work)
	}
	module := moduleName(lib)
	if err := writeSupport(work, module); err != nil {
		return err
	}

	name := filepath.Base(lib)
	images := map[string]*image{}
	var exports []export
	for _, t := range targets {
		linked, err := build(work, t, lib, module, optimize)
		if err != nil {
			return err
		}
		img, err := readImage(linked, filepath.Dir(lib))
		if err != nil {
			return fmt.Errorf("%s: %w", t.goarch, err)
		}
		if exports == nil {
			exports = img.exports
		} else if err := sameSignatures(exports, img.exports); err != nil {
			return fmt.Errorf("%s: %w", t.goarch, err)
		}
		images[t.goarch] = img
	}
	if err := checkNames(exports, trim); err != nil {
		return err
	}

	files := map[string][]byte{}
	for _, t := range targets {
		img := images[t.goarch]
		src, err := platformSource(pkg, name, t.goarch, img, img.exports)
		if err != nil {
			return fmt.Errorf("formatting generated code: %w", err)
		}
		files["zigo_linux_"+t.goarch+".go"] = src
		files[dataFile(t.goarch)] = img.data
	}
	if files["zigo_other.go"], err = otherSource(pkg, name, exports); err != nil {
		return fmt.Errorf("formatting generated code: %w", err)
	}
	if files["zigo.go"], err = wrapperSource(pkg, name, exports, trim); err != nil {
		return fmt.Errorf("formatting generated code: %w", err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	for file, data := range files {
		if err := os.WriteFile(filepath.Join(out, file), data, 0o644); err != nil {
			return err
		}
	}
	for _, t := range targets {
		img := images[t.goarch]
		fmt.Fprintf(os.Stderr, "zigo: linux/%s: %d functions exported, %s in memory, %d pointers to relocate\n",
			t.goarch, len(img.exports), size(img.memSize), len(img.relocs))
	}
	return nil
}

// moduleName names the library's Zig module after its file, which also
// prefixes its functions in Zig stack traces.
func moduleName(lib string) string {
	name := strings.TrimSuffix(filepath.Base(lib), filepath.Ext(lib))
	name = regexp.MustCompile(`[^A-Za-z0-9_]`).ReplaceAllString(name, "_")
	if name == "" || name == "zigo" || name == "root" || name == "std" || name == "builtin" || (name[0] >= '0' && name[0] <= '9') {
		name = "lib_" + name
	}
	return name
}

// sameSignatures checks that every platform exports the same functions with
// the same Go signatures, since the wrappers are shared.
func sameSignatures(a, b []export) error {
	if len(a) != len(b) {
		return fmt.Errorf("exports differ between platforms")
	}
	for i := range a {
		if a[i].name != b[i].name || !slices.Equal(a[i].params, b[i].params) ||
			(a[i].result == nil) != (b[i].result == nil) || (a[i].result != nil && *a[i].result != *b[i].result) {
			return fmt.Errorf("export fn %s has a different signature on this platform; "+
				"use fixed-size integers, not types like c_long", a[i].name)
		}
	}
	return nil
}

func checkNames(exports []export, trim string) error {
	seen := map[string]string{}
	for _, e := range exports {
		n := exportedName(e.name, trim)
		if other, ok := seen[n]; ok {
			return fmt.Errorf("export fn %s and %s both become Go function %s", other, e.name, n)
		}
		seen[n] = e.name
	}
	return nil
}

func size(n uint64) string {
	if n < 1<<20 {
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
}
