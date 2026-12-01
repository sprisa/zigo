package main

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// modulesSource is the source of the program that reads modules from
// build.zig's configuration.
//
//go:embed modules.zig
var modulesSource []byte

// buildModules are zig's arguments for the modules a library imports.
type buildModules struct {
	// deps are the library's imports, which go before its own -M.
	deps []string
	// modules are the modules, each after its own imports.
	modules []string
	// list is what modules.zig printed for them, and count is how many are in
	// it, with the library's own. They are empty if it found none.
	list  string
	count int
}

// readModules returns the modules that build.zig in the current directory
// gives lib, a .zig file. There are none if it has no build.zig, or lib is
// outside it. module is the name of lib's own module.
func readModules(cacheDir, zigVersion, lib, module string) (buildModules, error) {
	dir, err := os.Getwd()
	if err != nil {
		return buildModules{}, err
	}
	if rel, err := filepath.Rel(dir, lib); err != nil || !filepath.IsLocal(rel) {
		return buildModules{}, nil
	}
	if _, err := os.Stat(filepath.Join(dir, "build.zig")); err != nil {
		if os.IsNotExist(err) {
			return buildModules{}, nil
		}
		return buildModules{}, err
	}
	helper, err := helperProgram(cacheDir, zigVersion, "modules", modulesSource)
	if err != nil {
		return buildModules{}, err
	}
	config, err := output("read build.zig", "zig", "build", "--print-configuration-path",
		"--cache-dir", filepath.Join(cacheDir, "zig-cache"))
	if err != nil {
		return buildModules{}, fmt.Errorf("reading build.zig: %w", err)
	}
	list, err := output("list modules", helper, strings.TrimSuffix(config, "\n"), dir, lib)
	if err != nil {
		return buildModules{}, fmt.Errorf("reading build.zig's modules: %w", err)
	}
	return parseModules(list, module)
}

// parseModules makes zig's arguments from modules.zig's output.
func parseModules(list, module string) (buildModules, error) {
	b := buildModules{list: list}
	if list == "" {
		return b, nil
	}
	fields := strings.Split(strings.TrimSuffix(list, "\x00"), "\x00")
	next := func() string {
		if len(fields) == 0 {
			return ""
		}
		f := fields[0]
		fields = fields[1:]
		return f
	}
	// A module is always listed after one that imports it.
	names := []string{module}
	for i := 0; len(fields) > 0; i++ {
		b.count++
		path := next()
		var deps []string
		for name := next(); name != ""; name = next() {
			n, err := strconv.Atoi(next())
			if err != nil || n < 0 || n > len(names) {
				return b, fmt.Errorf("bad module list %q", list)
			}
			if n == len(names) {
				names = append(names, uniqueName(names, name))
			}
			deps = append(deps, "--dep", name+"="+names[n])
		}
		switch {
		case i == 0:
			b.deps = deps
		case i < len(names):
			b.modules = append(append(b.modules, deps...), "-M"+names[i]+"="+path)
		default:
			return b, fmt.Errorf("bad module list %q", list)
		}
	}
	return b, nil
}

// uniqueName names a module after the name it is imported by. Zig stack
// traces show it. Different modules can be imported by the same name.
func uniqueName(names []string, name string) string {
	base := moduleName(name)
	unique := base
	for n := 2; slices.Contains(names, unique); n++ {
		unique = fmt.Sprintf("%s_%d", base, n)
	}
	return unique
}

// helperProgram returns a program built from source, which uses the parts of
// Zig's standard library that depend most on the Zig version: the format of
// build.zig's configuration, and Zig's parser. zigo builds it once for each
// version, and keeps it in cacheDir.
func helperProgram(cacheDir, zigVersion, name string, source []byte) (string, error) {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s", zigVersion, runtime.GOOS, runtime.GOARCH, source)
	path := filepath.Join(cacheDir, fmt.Sprintf("%s-%x", name, h.Sum(nil)[:8]))
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	work, err := os.MkdirTemp(cacheDir, name+"-build-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(work)
	file, program := filepath.Join(work, name+".zig"), filepath.Join(work, name)
	if err := os.WriteFile(file, source, 0o644); err != nil {
		return "", err
	}
	if err := run("", name+" helper", "zig", "build-exe", "-Mroot="+file, "-femit-bin="+program); err != nil {
		return "", fmt.Errorf("zigo cannot build its %s helper with Zig %s, which it does not support: %w", name, zigVersion, err)
	}
	return path, os.Rename(program, path)
}

// output runs a command as a recorded step, and returns what it prints.
func output(step, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := runStep(step, cmd); err != nil {
		return "", fmt.Errorf("%w\n%s", err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
