package main

import (
	"crypto/sha256"
	"debug/dwarf"
	"debug/macho"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// darwinSupportSource replaces some of libSystem's functions.
//
//go:embed zig/libc/darwin.zig
var darwinSupportSource []byte

// darwinSupport returns an object with those functions. Like compiler-rt,
// zigo builds it once and keeps it in cacheDir.
func darwinSupport(cacheDir string, t target, zigVersion string) (string, error) {
	args := append([]string{"build-obj"}, compileFlags(t, "ReleaseFast", true)...)
	args = append(args, "-fstrip")
	return cachedObject(cacheDir, "darwin-support", t, zigVersion, darwinSupportSource, args)
}

// cachedObject returns the object that zig makes from source with args. zigo
// builds it once for each Zig version, and keeps it in cacheDir.
func cachedObject(cacheDir, name string, t target, zigVersion string, source []byte, args []string) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s", zigVersion, strings.Join(args, " "), source)
	path := filepath.Join(cacheDir, fmt.Sprintf("%s-%s-%x.o", name, t.file(), h.Sum(nil)[:8]))
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	work, err := os.MkdirTemp(cacheDir, name+"-build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	file, object := filepath.Join(work, name+".zig"), filepath.Join(work, name+".o")
	if err := os.WriteFile(file, source, 0o644); err != nil {
		return "", err
	}
	if err := run("", t.String()+" "+name, "zig", append(args, "-Mroot="+file, "-femit-bin="+object)...); err != nil {
		return "", err
	}
	return path, os.Rename(object, path)
}

// linkDarwin links objects into a dynamic library, which can use libSystem.
// zig has stubs for that, so this works on any platform. It also keeps the
// hidden symbols in keep.
func linkDarwin(work string, t target, objects, keep []string) (string, error) {
	linked := filepath.Join(work, t.file()+".dylib")
	args := []string{"build-lib", "-dynamic", "-target", t.zigTarget(true), "-OReleaseFast",
		"-dead_strip", "-lc", "--name", "zigo", "-femit-bin=" + linked,
		// This is its path by default, whose length would change where the
		// code after it goes.
		"-install_name", "zigo"}
	for _, name := range keep {
		args = append(args, "--force_undefined", "_"+name)
	}
	if err := run("", t.String()+" link", "zig", append(args, objects...)...); err != nil {
		return "", err
	}
	return linked, nil
}

// checkUnsafeImports is checkUnsafe for macOS. On Linux, Zig's standard
// library makes system calls itself, such as to change signal handling in
// its panic handler, and those are not checked. On macOS it uses libSystem
// for them, so this only checks objects that Zig did not compile.
func checkUnsafeImports(img *image, objects []string) error {
	var problems []string
	for _, name := range img.libcFunctions {
		base, _, _ := strings.Cut(name, "$")
		if unsafeFunctions[base] == "" {
			continue
		}
		for _, path := range objects {
			symbols, err := readObject(path)
			if err != nil {
				return err
			}
			uses := slices.ContainsFunc(symbols, func(s objectSymbol) bool { return s.undefined && s.name == name })
			if uses && !compiledByZig(path) {
				problems = append(problems, unsafeProblem(base))
				break
			}
		}
	}
	return unsafeError(problems)
}

// compiledByZig reports whether the Zig compiler made a Mach-O object from
// Zig code, according to its debug info.
func compiledByZig(path string) bool {
	f, err := macho.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	d, err := f.DWARF()
	if err != nil {
		return false
	}
	entry, err := d.Reader().Next()
	if err != nil || entry == nil {
		return false
	}
	producer, _ := entry.Val(dwarf.AttrProducer).(string)
	return strings.HasPrefix(producer, "zig ")
}
