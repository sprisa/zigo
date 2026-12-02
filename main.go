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
// Zig panics into Go panics. The file's pub functions become Go functions, as
// do the library's exported ones. Those of its pub functions and types whose
// names start with an underscore are private in Go. Zig's slices and errors
// become Go's. If the current directory has a build.zig and contains the
// file, the library can import the modules build.zig gives it. Given a
// directory with a build.zig, zigo runs zig build with -Dtarget, -Dcpu and
// -Doptimize for each platform, and links the static library it installs.
// Build mode suits existing Zig projects; the library keeps its own panic
// handler, so a Zig panic crashes the program.
//
// With -add, zigo adds a Zig file to such a library, which can use zigo's
// module and the library's C functions.
//
// For each supported platform, zigo links the library into a self-contained
// memory image, along with the parts of libc it uses, if any. It writes the
// image and Go source into the output package:
//
//	zigo.go                    a Go function for each pub or exported one
//	zigo_<os>_<arch>.go        the image description and function offsets
//	zigo_<os>_<arch>.zigo      the image contents and its tables
//	zigo_other.go              stubs for platforms zigo does not support yet
//	zig/                       the library's copy of zigo's runtime
//
// Functions whose signatures zigo does not support are skipped, and listed in
// zigo.go.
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
	fs.StringVar(&c.exportPrefix, "export", "", "only pub and exported functions whose names start with `prefix` become Go functions")
	fs.StringVar(&c.trim, "trim", "", "`prefix` to remove from Zig function names in Go names")
	fs.StringVar(&c.libPattern, "lib", "lib/*.a", "build mode: the static library zig build installs, as a `pattern` under its prefix")
	fs.StringVar(&stack, "stack", "1M", "the `size` of the stacks the library runs on, such as 256K or 8M")
	fs.BoolVar(&c.libc, "lc", false, "single-file libraries: allow libc's C headers and std.c; zigo links libc whenever the library needs it")
	fs.Var(&defines, "D", "build mode: pass -D`option=value` to zig build (repeatable)")
	fs.StringVar(&c.add, "add", "", "build mode: a Zig `file` to add to the library, which can use its C functions, and zigo's streams")
	fs.StringVar(&c.mode, "mode", "auto", "how wrappers call Zig: `auto` uses the fast path for functions zigo proves bounded, regular never does, fast always does")
	platforms := fs.String("platforms", "", "comma-separated `platforms` to build for, such as linux,darwin/arm64 (default all: linux and darwin, on amd64 and arm64)")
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
	if c.platforms, err = parsePlatforms(*platforms); err != nil {
		return c, fmt.Errorf("-platforms: %w", err)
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
	// layout is the one that the images have, so the runtime must have it.
	layout layout
	// name is the library's source, for generated files' headers.
	name     string
	zig      zigEnv
	images   map[string]*image // By platform, such as linux/amd64.
	exports  []export
	types    []*cType // That the exports pass by value.
	skips    []skipped
	docs     libraryDocs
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
	built := builtTargets(images)
	for _, t := range built {
		img := images[t.String()]
		relocs, err := img.packRelocs()
		if err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
		imports := img.packImports()
		symbols, err := img.packSymbols()
		if err != nil {
			return fmt.Errorf("%s: %w", t, err)
		}
		at := tableOffsets{relocs: len(img.data)}
		at.imports = at.relocs + len(relocs)
		at.symbols = at.imports + len(imports)
		src, err := platformSource(env.version, importPath, name, t, img, img.exports, exports, at)
		if err != nil {
			return fmt.Errorf("formatting generated code: %w", err)
		}
		impl["zigo_"+t.file()+".go"] = src
		impl[dataFile(t)] = slices.Concat(img.data, relocs, imports, symbols)
	}
	if impl["zigo_other.go"], err = otherSource(env.version, importPath, name, built, exports); err != nil {
		return fmt.Errorf("formatting generated code: %w", err)
	}
	runtime, err := runtimeFiles(env.version, usedFeatures(images, exports), lib.layout)
	if err != nil {
		return fmt.Errorf("copying the runtime: %w", err)
	}
	for file, data := range runtime {
		impl[path.Join(runtimeDir, file)] = data
	}
	if err := checkPrivate(exports, lib.types, lib.docs.names, pkg, o.trim); err != nil {
		return err
	}
	wrappers, err := wrapperSource(env.version, pkg, importPath, name, exports, lib.types, skips, lib.docs, o.trim)
	if err != nil {
		return fmt.Errorf("formatting generated code: %w", err)
	}
	if err := checkGoNames(wrappers, out, pkg, declOrigins(exports, lib.types, lib.docs.names, o.trim)); err != nil {
		return err
	}
	if err := writeOutput(out, wrappers, impl); err != nil {
		return err
	}
	for _, s := range skips {
		fmt.Fprintf(os.Stderr, "zigo: skipped %s: %s\n", s.name, s.reason)
	}
	fast, sometimes, count := 0, 0, 0
	for _, e := range exports {
		if !e.internal {
			count++
		}
		switch {
		case e.fastOnSome():
			sometimes++
		case e.fast():
			fast++
		}
	}
	fmt.Fprintf(os.Stderr, "zigo: %s mode: %d of %d functions use the fast path, and %d more do on some platforms\n",
		o.mode, fast, count, sometimes)
	for _, t := range built {
		img := images[t.String()]
		tl := ""
		if img.threadLocals != nil {
			tl = fmt.Sprintf(", %d bytes of threadlocal variables", img.threadLocals.memSize)
		}
		lc := ""
		if n := len(img.libcFunctions); n > 0 {
			lc = fmt.Sprintf(", with libc for %d functions", n)
		}
		fmt.Fprintf(os.Stderr, "zigo: %s: %d functions, %d skipped, %s in memory, %d pointers to relocate%s%s\n",
			t, count, len(skips), size(img.memSize), len(img.relocs), tl, lc)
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
	// objects hold the library's code, and inputs are what to link: for a
	// project, its static library instead of the objects in it.
	// zigObject is the one built with zigo's module.
	var objects, inputs, exports []string
	var zigObject string
	prefix := o.exportPrefix
	if b.project {
		// The project's library brings its own compiler-rt; zigo's only
		// fills in what is missing.
		lib, members, support, names, err := buildProject(work, b.src, t, b.input, o)
		if err != nil {
			return nil, err
		}
		objects, inputs, exports, zigObject = append(members, support), []string{support, lib}, names, support
		prefix = ""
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
	// For parameters' names.
	var sources []string
	if signatures {
		defined, err := definedSymbols(zigObject)
		if err != nil {
			return nil, err
		}
		for name := range defined {
			if strings.HasPrefix(name, sourcePrefix+prefix) {
				sources = append(sources, name)
			}
		}
		slices.Sort(sources)
	}
	var img *image
	if t.goos == "darwin" {
		img, err = b.darwinImage(work, t, slices.Concat(adapters, objects), objects, exports, sources, signatures)
	} else {
		img, err = b.linuxImage(work, t, objects, inputs, exports, sources, signatures)
	}
	if err == nil {
		err = img.readSchemas(zigObject, prefix)
	}
	if err != nil {
		return nil, fmt.Errorf("%s %s build: %w", t, optimize, err)
	}
	return img, nil
}

// darwinImage links objects for macOS, and reads the result. Those in
// library are the library's own. It also keeps the symbols in sources.
func (b builder) darwinImage(work string, t target, objects, library, exports, sources []string, signatures bool) (*image, error) {
	support, err := darwinSupport(b.cache, t, b.zig.version)
	if err != nil {
		return nil, err
	}
	linked, err := linkDarwin(work, t, append(objects, support), sources)
	if err != nil {
		return nil, err
	}
	img, err := readMachoImage(linked, b.srcDir, b.zig.libDir, exports, signatures)
	if err != nil {
		return nil, err
	}
	if err := checkSystemCalls(img, t.goarch); err != nil {
		return nil, err
	}
	return img, checkUnsafeImports(img, library)
}

// linuxImage links inputs for Linux, with libc if objects, which are in
// them, need it, and reads the result. It also keeps the symbols in sources.
func (b builder) linuxImage(work string, t target, objects, inputs, exports, sources []string, signatures bool) (*image, error) {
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
	roots := slices.Concat(exports, sources)
	missing, err := missingSymbols(objects, provided)
	if err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		libcInputs, err := libc(b.cache, t, b.zig, layout{stackSize: b.o.stackSize})
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, libcInputs...)
		roots = append(roots, libcInitName, threadInitName)
	}
	linked, err := link(work, t, roots, slices.Concat([]string{memory}, inputs, []string{rt})...)
	if err != nil {
		if len(missing) > 0 {
			err = fmt.Errorf("linking the library with libc, which it needs for %s: %w", summarize(missing), err)
		}
		return nil, err
	}
	if err := checkUnsafe(linked, missing); err != nil {
		return nil, err
	}
	img, err := readImage(linked, b.srcDir, b.zig.libDir, exports, signatures)
	if err != nil {
		return nil, err
	}
	img.libcFunctions = missing
	return img, checkThreadPointer(img, t.goarch)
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
	if len(o.platforms) == 0 {
		o.platforms = targets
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
	l := layout{stackSize: o.stackSize}
	src, err := writeSupport(module, l)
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

	if !project {
		if o.modules, err = readModules(cache, env.version, input, module); err != nil {
			return nil, err
		}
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
	// arm64's, from LLVM, even if it is not one of the platforms.
	reference := darwinARM64
	if slices.ContainsFunc(o.platforms, func(t target) bool { return t.goos == "linux" }) {
		reference = linuxARM64
	}
	sigs, err := b.image(reference, "Debug", true)
	if err != nil {
		return nil, err
	}
	exports, skips := sigs.exports, sigs.skipped
	if len(exports) == 0 {
		_, skips, err := addFunctions(nil, skips, sigs, nil)
		if err != nil {
			return nil, err
		}
		return nil, noFunctions(skips)
	}
	b.adapters = exports
	// Whether that build has what others do: it has no adapters, and keeps
	// pointers to the pub functions.
	same := len(sigs.sources) == 0 && !slices.ContainsFunc(exports, func(e export) bool { return e.adapter() != noAdapter })
	images := map[string]*image{}
	for _, t := range o.platforms {
		if t.String() == reference.String() && o.optimize == "Debug" && same {
			images[t.String()] = sigs
			continue
		}
		if images[t.String()], err = b.image(t, o.optimize, false); err != nil {
			if len(o.platforms) > 1 {
				err = fmt.Errorf("%w\nIf the library does not support %s, choose others with -platforms", err, t)
			}
			return nil, err
		}
	}
	exports, skips = checkPlatforms(exports, skips, images)
	if exports, skips, err = addFunctions(exports, skips, sigs, images); err != nil {
		return nil, err
	}
	if err := addRowFuncs(exports, sigs.rowFuncs, images); err != nil {
		return nil, err
	}
	// Not for a project's own functions, as zigo does not know its modules.
	var docs libraryDocs
	main := input
	if project {
		main = o.add
	}
	if main != "" {
		if docs, err = readDocs(work, cache, env.version, main, o.modules, exports, sigs.typePositions); err != nil {
			return nil, err
		}
		docs.setParameterNames(exports)
	}
	types, err := nameTypes(exports, docs.names, o.trim)
	if err != nil {
		return nil, err
	}
	avoid := privateNames(exports, types, o.trim)
	for i := range exports {
		exports[i].avoid = avoid
	}
	for _, t := range o.platforms {
		img := images[t.String()]
		// Each platform's functions, with the Debug build's signatures.
		addrs := map[string]uint64{}
		for _, e := range img.exports {
			addrs[e.name] = e.addr
		}
		img.exports = nil
		for _, e := range exports {
			addr, ok := addrs[e.symbol()]
			if !ok {
				return nil, fmt.Errorf("%s: %s is missing from the %s build", t, e.zigName(), o.optimize)
			}
			e.addr = addr
			img.exports = append(img.exports, e)
		}
		// Not for the build that signatures are from, which does not run.
		if tl := img.threadLocals; tl != nil && tl.memSize+2*max(tl.align, 16) > threadLocalsReserve {
			return nil, fmt.Errorf("%s %s build: its threadlocal variables need %s, but zigo supports up to %s.\n"+
				"If that is for Zig's signal stacks, set signal_stack_size to null in the root module's std_options",
				t, o.optimize, size(tl.memSize), size(threadLocalsReserve))
		}
		img.verdicts = analyze(img, t.goarch)
		if project {
			// The library's own panic handler runs, so zigo never decodes a
			// Zig stack: leave the tables out.
			img.functions, img.files, img.lines = nil, nil, nil
		}
	}
	if len(exports) == 0 {
		return nil, noFunctions(skips)
	}
	if err := checkNames(exports, o.trim); err != nil {
		return nil, err
	}
	if slices.ContainsFunc(exports, export.usesIO) {
		if img := images[linuxAMD64.String()]; img != nil && img.threadLocals != nil {
			return nil, fmt.Errorf("%s: zigo does not support threadlocal variables in libraries with functions that have a std.Io.\n"+
				"It would have to change the thread pointer, which Go uses, each time that one waits.\n"+
				"Use -platforms to choose others, such as -platforms linux/arm64,darwin", linuxAMD64)
		}
	}
	exports, warnings := fastPath(exports, images, o.mode, o.fast)
	return &library{name: name, zig: env, layout: l, images: images, exports: exports, types: types, skips: skips,
		docs: docs, warnings: append(docs.warnings, warnings...)}, nil
}

// noFunctions is the error for a library with no functions zigo can call.
func noFunctions(skips []skipped) error {
	text := "the library has no functions zigo can call; mark them with `pub`"
	if len(skips) > 0 {
		text += ". It skipped:"
	}
	for _, s := range skips {
		text += "\n" + s.name + ": " + s.reason
	}
	return errors.New(text)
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
		if e.internal {
			continue
		}
		n := e.goName(trim)
		if other, ok := seen[n]; ok {
			return fmt.Errorf("the functions %s and %s both become Go function %s", other, e.zigName(), n)
		}
		seen[n] = e.zigName()
	}
	return nil
}

func size(n uint64) string {
	if n < 1<<20 {
		return fmt.Sprintf("%.1f KiB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
}
