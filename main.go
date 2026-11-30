// Command zigo builds a Zig library for Go and generates its Go wrappers.
// The generated code needs nothing from zigo's module: it comes with its
// own copy of the runtime package that calls the library, in zig.
//
// Usage:
//
//	zigo [flags] library.zig
//	zigo [flags] project-dir
//
// Given a .zig file, zigo compiles it with its own root module, which turns
// Zig panics into Go panics. Given a directory with a build.zig, zigo runs
// zig build with -Dtarget, -Dcpu and -Doptimize for each platform, and links
// the static library it installs. Build mode suits existing Zig projects; the
// library keeps its own panic handler, so a Zig panic crashes the program.
//
// With -add, zigo adds a Zig file to such a library, which can use zigo's
// module and the library's C functions.
//
// For each supported platform, zigo links the library into a self-contained
// memory image, along with the parts of libc it uses, if any. It writes the
// image and Go source into the output package:
//
//	zigo.go                    a Go function for each exported function
//	zigo_linux_<arch>.go       the image description and function offsets
//	zigo_linux_<arch>.zigo     the image contents and its tables
//	zigo_other.go              stubs for platforms zigo does not support yet
//	zig/                       the library's copy of zigo's runtime
//
// Exported functions whose signatures zigo does not support are skipped, and
// listed in zigo.go.
//
// Commit the generated files: building the Go package then needs only Go.
// Typically run with go generate:
//
//	//go:generate go run github.com/sprisa/zigo walk.zig
//
// Each package holds at most one zigo library.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// stringsFlag collects a repeated flag.
type stringsFlag []string

func (f *stringsFlag) String() string     { return strings.Join(*f, ",") }
func (f *stringsFlag) Set(v string) error { *f = append(*f, v); return nil }

func main() {
	c, err := parseArgs(os.Args[1:])
	if err != nil {
		if err != flag.ErrHelp {
			fmt.Fprintln(os.Stderr, "zigo:", err)
		}
		os.Exit(2)
	}
	start := time.Now()
	err = generate(c.input, c.out, c.pkg, c.options, c.keep)
	buildStats.Seconds = time.Since(start).Seconds()
	if err == nil && c.statsFile != "" {
		err = buildStats.write(c.statsFile)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "zigo:", err)
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "zigo:", buildStats.summary())
}

// command is a parsed zigo command line.
type command struct {
	input, out, pkg string
	options
	keep      bool
	statsFile string
}

func parseArgs(args []string) (command, error) {
	var c command
	var defines stringsFlag
	var stack string
	fs := flag.NewFlagSet("zigo", flag.ContinueOnError)
	fs.StringVar(&c.out, "o", ".", "output Go package `directory`")
	fs.StringVar(&c.pkg, "pkg", "", "Go package `name` (default $GOPACKAGE, else the output directory's name)")
	fs.StringVar(&c.optimize, "O", "ReleaseSafe", "Zig optimize `mode`: ReleaseSafe, ReleaseFast, ReleaseSmall or Debug")
	fs.StringVar(&c.exportPrefix, "export", "", "only functions whose names start with `prefix` become Go functions")
	fs.StringVar(&c.trim, "trim", "", "`prefix` to remove from Zig function names in Go names")
	fs.StringVar(&c.libPattern, "lib", "lib/*.a", "build mode: the static library zig build installs, as a `pattern` under its prefix")
	fs.StringVar(&stack, "stack", "1M", "the `size` of the stacks the library runs on, such as 256K or 8M")
	fs.BoolVar(&c.libc, "lc", false, "single-file libraries: allow libc's C headers and std.c; zigo links libc whenever the library needs it")
	fs.Var(&defines, "D", "build mode: pass -D`option=value` to zig build (repeatable)")
	fs.StringVar(&c.add, "add", "", "build mode: a Zig `file` to add to the library, which can use its C functions, and zigo's streams")
	fs.StringVar(&c.mode, "mode", "auto", "how wrappers call Zig: `auto` uses the fast path for functions zigo proves bounded, regular never does, fast always does")
	fast := fs.String("fast", "", "comma-separated `patterns` of Zig function names to always call on the fast path")
	fs.StringVar(&c.importPath, "importpath", "", "the output package's import `path` (default: from go.mod)")
	fs.BoolVar(&c.keep, "keep", false, "keep the intermediate Zig build files and print where")
	fs.StringVar(&c.statsFile, "stats", "", "write the build's time and peak memory per step as JSON to `file`")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: zigo [flags] library.zig\n       zigo [flags] project-dir")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return c, fmt.Errorf("want one library.zig or project directory, got %d arguments", fs.NArg())
	}
	c.input = fs.Arg(0)
	c.defines = defines
	var err error
	if c.stackSize, err = parseStackSize(stack); err != nil {
		return c, fmt.Errorf("-stack: %w", err)
	}
	for _, p := range strings.Split(*fast, ",") {
		if p = strings.TrimSpace(p); p != "" {
			if _, err := path.Match(p, ""); err != nil {
				return c, fmt.Errorf("-fast: bad pattern %q", p)
			}
			c.fast = append(c.fast, p)
		}
	}
	return c, nil
}

var optimizeModes = []string{"ReleaseSafe", "ReleaseFast", "ReleaseSmall", "Debug"}

// library is a Zig library built for every platform, ready to generate Go
// code from.
type library struct {
	// name is the library's source, for generated files' headers.
	name     string
	zig      zigEnv
	images   map[string]*image // By GOARCH.
	exports  []export
	types    []*cType // That the exports pass by value.
	skips    []skipped
	warnings []string
}

func generate(input, out, pkg string, o options, keep bool) error {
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
	lib, err := buildLibrary(input, o, keep)
	if err != nil {
		return err
	}
	env, name, images, exports, skips := lib.zig, lib.name, lib.images, lib.exports, lib.skips
	for _, w := range lib.warnings {
		fmt.Fprintln(os.Stderr, "zigo: warning:", w)
	}

	importPath := o.importPath
	if importPath == "" {
		if importPath, err = packageImportPath(out); err != nil {
			return err
		}
	}
	impl := map[string][]byte{}
	for _, t := range targets {
		img := images[t.goarch]
		relocs, err := img.packRelocs()
		if err != nil {
			return fmt.Errorf("%s: %w", t.goarch, err)
		}
		symbols, err := img.packSymbols()
		if err != nil {
			return fmt.Errorf("%s: %w", t.goarch, err)
		}
		relocsAt := len(img.data)
		symbolsAt := relocsAt + len(relocs)
		src, err := platformSource(env.version, importPath, name, t.goarch, img, img.exports, relocsAt, symbolsAt)
		if err != nil {
			return fmt.Errorf("formatting generated code: %w", err)
		}
		impl["zigo_linux_"+t.goarch+".go"] = src
		impl[dataFile(t.goarch)] = slices.Concat(img.data, relocs, symbols)
	}
	if impl["zigo_other.go"], err = otherSource(env.version, importPath, name, exports); err != nil {
		return fmt.Errorf("formatting generated code: %w", err)
	}
	runtime, err := runtimeFiles(env.version, usedFeatures(images), layout{stackSize: o.stackSize})
	if err != nil {
		return fmt.Errorf("copying the runtime: %w", err)
	}
	for file, data := range runtime {
		impl[path.Join(runtimeDir, file)] = data
	}
	wrappers, err := wrapperSource(env.version, pkg, importPath, name, exports, lib.types, skips, o.trim)
	if err != nil {
		return fmt.Errorf("formatting generated code: %w", err)
	}
	if err := writeOutput(out, wrappers, impl); err != nil {
		return err
	}
	for _, s := range skips {
		fmt.Fprintf(os.Stderr, "zigo: skipped %s: %s\n", s.name, s.reason)
	}
	fast := 0
	for _, e := range exports {
		if e.fast {
			fast++
		}
	}
	fmt.Fprintf(os.Stderr, "zigo: %s mode: %d of %d functions use the fast path\n", o.mode, fast, len(exports))
	for _, t := range targets {
		img := images[t.goarch]
		tl := ""
		if img.threadLocals != nil {
			tl = fmt.Sprintf(", %d bytes of threadlocal variables", img.threadLocals.memSize)
		}
		lc := ""
		if n := len(img.libcFunctions); n > 0 {
			lc = fmt.Sprintf(", with libc for %d functions", n)
		}
		fmt.Fprintf(os.Stderr, "zigo: linux/%s: %d functions, %d skipped, %s in memory, %d pointers to relocate%s%s\n",
			t.goarch, len(img.exports), len(skips), size(img.memSize), len(img.relocs), tl, lc)
	}
	return nil
}

// builder builds the library for one platform and optimize mode.
type builder struct {
	work, src, cache, input, module string
	project                         bool
	srcDir                          string
	zig                             zigEnv
	o                               options
	// adapters are the exports that may need adapters.
	adapters []export
}

// image builds, links and reads the library for t. With signatures, it also
// reads exported functions' signatures from the debug info.
func (b builder) image(t target, optimize string, signatures bool) (*image, error) {
	work := filepath.Join(b.work, optimize)
	if err := os.MkdirAll(work, 0o755); err != nil {
		return nil, err
	}
	o := b.o
	o.optimize = optimize
	rt, err := compilerRT(b.cache, t, b.zig.version)
	if err != nil {
		return nil, err
	}
	memory, err := memoryFunctions(b.cache, t, b.zig.version)
	if err != nil {
		return nil, err
	}
	// Not what memory defines: it has some of libc's functions, but a library
	// that uses them should get the rest of libc too.
	provided, err := definedSymbols(rt)
	if err != nil {
		return nil, err
	}
	// objects hold the library's code, and inputs are what to link: for a
	// project, its static library instead of the objects in it.
	// zigObject is the one built with zigo's module.
	var objects, inputs, exports []string
	var zigObject string
	if b.project {
		// The project's library brings its own compiler-rt; zigo's only
		// fills in what is missing.
		lib, members, support, names, err := buildProject(work, b.src, t, b.input, o)
		if err != nil {
			return nil, err
		}
		objects, inputs, exports, zigObject = append(members, support), []string{support, lib}, names, support
	} else {
		obj, names, err := compile(work, b.src, t, b.input, b.module, o)
		if err != nil {
			return nil, err
		}
		objects, inputs, exports, zigObject = []string{obj}, []string{obj}, names, obj
	}
	adapters, err := compileAdapters(work, t, b.adapters)
	if err != nil {
		return nil, err
	}
	inputs, exports = slices.Concat(adapters, inputs), slices.Clone(exports)
	for _, e := range b.adapters {
		if e.adapter() != noAdapter {
			exports = append(exports, e.symbol())
		}
	}
	roots := exports
	missing, err := missingSymbols(objects, provided)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		libcInputs, err := libc(b.cache, t, b.zig, layout{stackSize: o.stackSize})
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, libcInputs...)
		roots = append(slices.Clone(exports), libcInitName, threadInitName)
	}
	linked, err := link(work, t, roots, slices.Concat([]string{memory}, inputs, []string{rt})...)
	if err != nil {
		if len(missing) > 0 {
			err = fmt.Errorf("%s: linking the library with libc, which it needs for %s: %w", t.goarch, summarize(missing), err)
		}
		return nil, err
	}
	if err := checkUnsafe(linked, missing); err != nil {
		return nil, fmt.Errorf("%s: %w", t.goarch, err)
	}
	img, err := readImage(linked, b.srcDir, b.zig.libDir, exports, signatures)
	if err != nil {
		return nil, fmt.Errorf("%s %s build: %w", t.goarch, optimize, err)
	}
	img.libcFunctions = missing
	if img.rowFuncs, err = readRowFuncs(zigObject); err != nil {
		return nil, fmt.Errorf("%s %s build: %w", t.goarch, optimize, err)
	}
	if err := checkThreadPointer(img, t.goarch); err != nil {
		return nil, fmt.Errorf("%s %s build: %w", t.goarch, optimize, err)
	}
	return img, nil
}

// summarize joins names, leaving out all but the first few.
func summarize(names []string) string {
	const most = 8
	if len(names) <= most {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:most], ", "), len(names)-most)
}

// packageImportPath returns the import path of the Go package in dir, from
// the go.mod of the module it belongs to.
func packageImportPath(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for root := dir; ; root = filepath.Dir(root) {
		data, err := os.ReadFile(filepath.Join(root, "go.mod"))
		if err == nil {
			m := regexp.MustCompile(`(?m)^module\s+"?([^\s"]+)"?`).FindSubmatch(data)
			if m == nil {
				return "", fmt.Errorf("%s has no module line", filepath.Join(root, "go.mod"))
			}
			rel, err := filepath.Rel(root, dir)
			if err != nil {
				return "", err
			}
			if rel == "." {
				return string(m[1]), nil
			}
			return string(m[1]) + "/" + filepath.ToSlash(rel), nil
		}
		if filepath.Dir(root) == root {
			return "", fmt.Errorf("%s is not inside a Go module", dir)
		}
	}
}

// writeOutput writes zigo.go into out and the rest into out/__zigo__,
// replacing what zigo generated there before.
func writeOutput(out string, wrappers []byte, impl map[string][]byte) error {
	dir := filepath.Join(out, implDir)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// Files from before zigo used __zigo__.
	old, _ := filepath.Glob(filepath.Join(out, "zigo_*"))
	for _, f := range old {
		if strings.HasSuffix(f, ".zigo") || isGenerated(f) {
			if err := os.Remove(f); err != nil {
				return err
			}
		}
	}
	for file, data := range impl {
		file := filepath.Join(dir, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, data, 0o644); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(out, "zigo.go"), wrappers, 0o644)
}

func isGenerated(path string) bool {
	data, err := os.ReadFile(path)
	return err == nil && strings.HasPrefix(string(data), "// Code generated by zigo")
}

// buildLibrary builds the library for every platform, reads signatures and
// decides each export's calling path.
func buildLibrary(input string, o options, keep bool) (*library, error) {
	buildStats = stats{}
	if o.mode == "" {
		o.mode = "auto"
	}
	if o.stackSize == 0 {
		o.stackSize = defaultStackSize
	}
	if !slices.Contains([]string{"auto", "regular", "fast"}, o.mode) {
		return nil, fmt.Errorf("unknown mode %q; want auto, regular or fast", o.mode)
	}
	if !slices.Contains(optimizeModes, o.optimize) {
		return nil, fmt.Errorf("unknown optimize mode %q", o.optimize)
	}
	input, err := filepath.Abs(input)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(input)
	if err != nil {
		return nil, err
	}
	project := info.IsDir()
	if project {
		if _, err := os.Stat(filepath.Join(input, "build.zig")); err != nil {
			return nil, fmt.Errorf("%s has no build.zig", input)
		}
	}
	work, err := os.MkdirTemp("", "zigo-")
	if err != nil {
		return nil, err
	}
	if keep {
		fmt.Fprintln(os.Stderr, "zigo: build files in", work)
	} else {
		defer os.RemoveAll(work)
	}
	module := moduleName(input)
	if o.add != "" {
		if !project {
			return nil, errors.New("-add is for projects with a build.zig; a .zig file can import others")
		}
		if o.add, err = filepath.Abs(o.add); err != nil {
			return nil, err
		}
		if _, err := os.Stat(o.add); err != nil {
			return nil, fmt.Errorf("-add: %w", err)
		}
		module = moduleName(o.add)
	}
	src, err := writeSupport(module, layout{stackSize: o.stackSize})
	if err != nil {
		return nil, err
	}
	env, err := readZigEnv()
	if err != nil {
		return nil, err
	}
	cache, err := cacheDir()
	if err != nil {
		return nil, err
	}

	srcDir, name := filepath.Dir(input), filepath.Base(input)
	if project {
		srcDir, name = input, filepath.Base(input)+"/build.zig"
	}
	b := builder{work: work, src: src, cache: cache, input: input, module: module, project: project,
		srcDir: srcDir, zig: env, o: o}

	// Debug info from optimized code can leave out parameters, and nothing
	// else records an exported function's signature, so read signatures from
	// a Debug build. x86_64 Debug builds use Zig's own code generator, so use
	// arm64's, from LLVM.
	sigs, err := b.image(targets[1], "Debug", true)
	if err != nil {
		return nil, err
	}
	exports, skips := sigs.exports, sigs.skipped
	b.adapters = exports
	needAdapters := slices.ContainsFunc(exports, func(e export) bool { return e.adapter() != noAdapter })
	images := map[string]*image{}
	for _, t := range targets {
		if t.goarch == targets[1].goarch && o.optimize == "Debug" && !needAdapters {
			images[t.goarch] = sigs
			continue
		}
		if images[t.goarch], err = b.image(t, o.optimize, false); err != nil {
			return nil, err
		}
	}
	exports, skips = checkPlatforms(exports, skips, images)
	if err := addRowFuncs(exports, sigs.rowFuncs, images); err != nil {
		return nil, err
	}
	types := nameTypes(exports, o.trim)
	for _, t := range targets {
		img := images[t.goarch]
		// Each platform's functions, with the Debug build's signatures.
		addrs := map[string]uint64{}
		for _, e := range img.exports {
			addrs[e.name] = e.addr
		}
		img.exports = nil
		for _, e := range exports {
			addr, ok := addrs[e.symbol()]
			if !ok {
				return nil, fmt.Errorf("%s: export fn %s is missing from the %s build", t.goarch, e.name, o.optimize)
			}
			e.addr = addr
			img.exports = append(img.exports, e)
		}
		img.verdicts = analyze(img, t.goarch)
		if project {
			// The library's own panic handler runs, so zigo never decodes a
			// Zig stack: leave the tables out.
			img.functions, img.files, img.lines = nil, nil, nil
		}
	}
	if len(exports) == 0 {
		return nil, fmt.Errorf("the library exports no functions zigo can call; mark them with `export fn`")
	}
	if err := checkNames(exports, o.trim); err != nil {
		return nil, err
	}
	exports, warnings := fastPath(exports, images, o.mode, o.fast)
	return &library{name: name, zig: env, images: images, exports: exports, types: types, skips: skips, warnings: warnings}, nil
}

// matchName reports whether a -fast pattern matches a Zig function name.
func matchName(pattern, name string) bool {
	ok, _ := path.Match(pattern, name)
	return ok
}

// moduleName names the library's Zig module after its file, which also
// prefixes its functions in Zig stack traces.
func moduleName(lib string) string {
	name := strings.TrimSuffix(filepath.Base(lib), ".zig")
	name = regexp.MustCompile(`[^A-Za-z0-9_]`).ReplaceAllString(name, "_")
	// std's module names are reserved: the analysis recognizes panic entry
	// points by their debug.* names.
	if name == "" || name == "zigo" || name == "root" || name == "std" || name == "builtin" || name == "debug" ||
		(name[0] >= '0' && name[0] <= '9') {
		name = "lib_" + name
	}
	return name
}

func checkNames(exports []export, trim string) error {
	seen := map[string]string{}
	for _, e := range exports {
		n := e.goName(trim)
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
