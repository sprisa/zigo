// Command zigo builds a Zig library for Go and generates its Go wrappers.
// The generated code needs nothing from zigo's module: it comes with its
// own copy of the runtime package that calls the library, in zig.
//
// Usage:
//
//	zigo [flags] library.zig [flags] [library.zig [flags]]...
//	zigo [flags] project-dir [flags] [library.zig [flags]]...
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
// Given several libraries, zigo generates them together, and they share one
// copy of the runtime, in __zigo__/zig in the deepest directory that has all
// of their packages. Flags before the first library are for all of them, and
// flags after one are for it. Each one's package is in its own directory.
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
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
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
	err = generateAll(c.jobs, c.keep)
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
	jobs      []job
	keep      bool
	statsFile string
}

// job is a library to generate, and the package to write it into.
type job struct {
	input, out, pkg string
	options
}

// libraryFlags are a library's flags that options has in another form.
type libraryFlags struct {
	defines   stringsFlag
	platforms string
	fast      string
}

// addLibraryFlags adds the flags that each library can have its own value
// of to fs. Their defaults are what j and f have.
func addLibraryFlags(fs *flag.FlagSet, j *job, f *libraryFlags) {
	fs.StringVar(&j.out, "o", j.out, "output Go package `directory` (default the current one, or with several libraries, the library's)")
	fs.StringVar(&j.pkg, "pkg", j.pkg, "Go package `name` (default $GOPACKAGE, or with several libraries, the name its files have; else the output directory's name)")
	fs.StringVar(&j.optimize, "O", j.optimize, "Zig optimize `mode`: ReleaseSafe, ReleaseFast, ReleaseSmall or Debug")
	fs.StringVar(&j.exportPrefix, "export", j.exportPrefix, "only pub and exported functions whose names start with `prefix` become Go functions")
	fs.StringVar(&j.trim, "trim", j.trim, "`prefix` to remove from Zig function names in Go names")
	fs.StringVar(&j.libPattern, "lib", j.libPattern, "build mode: the static library zig build installs, as a `pattern` under its prefix")
	fs.BoolVar(&j.libc, "lc", j.libc, "single-file libraries: allow libc's C headers and std.c; zigo links libc whenever the library needs it")
	fs.Var(&f.defines, "D", "build mode: pass -D`option=value` to zig build (repeatable)")
	fs.StringVar(&j.add, "add", j.add, "build mode: a Zig `file` to add to the library, which can use its C functions, and zigo's streams")
	fs.StringVar(&j.mode, "mode", j.mode, "how wrappers call Zig: `auto` uses the fast path for functions zigo proves bounded, regular never does, fast always does")
	fs.StringVar(&f.platforms, "platforms", f.platforms, "comma-separated `platforms` to build for, such as linux,darwin/arm64 (default all: linux and darwin, on amd64 and arm64)")
	fs.StringVar(&f.fast, "fast", f.fast, "comma-separated `patterns` of Zig function names to always call on the fast path")
	fs.StringVar(&j.importPath, "importpath", j.importPath, "the output package's import `path` (default: from go.mod)")
}

const usage = `usage: zigo [flags] library.zig [flags] [library.zig [flags]]...
       zigo [flags] project-dir [flags] [library.zig [flags]]...

Flags before the first library are for all of them, and flags after one are
for it. Libraries that zigo generates together share one copy of its runtime.`

func parseArgs(args []string) (command, error) {
	var c command
	var stack string
	defaults := job{options: options{optimize: "ReleaseSafe", libPattern: "lib/*.a", mode: "auto"}}
	var defaultFlags libraryFlags
	fs := flag.NewFlagSet("zigo", flag.ContinueOnError)
	addLibraryFlags(fs, &defaults, &defaultFlags)
	fs.StringVar(&stack, "stack", "1M", "the `size` of the stacks the libraries run on, such as 256K or 8M")
	fs.BoolVar(&c.keep, "keep", false, "keep the intermediate Zig build files and print where")
	fs.StringVar(&c.statsFile, "stats", "", "write the build's time and peak memory per step as JSON to `file`")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), usage)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return c, err
	}
	stackSize, err := parseStackSize(stack)
	if err != nil {
		return c, fmt.Errorf("-stack: %w", err)
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return c, errors.New("want a library.zig or project directory")
	}
	var flags []libraryFlags
	for rest := fs.Args(); len(rest) > 0; {
		j, f := defaults, defaultFlags
		f.defines = slices.Clone(f.defines)
		j.input = rest[0]
		lib := flag.NewFlagSet("zigo", flag.ContinueOnError)
		lib.Usage = fs.Usage
		addLibraryFlags(lib, &j, &f)
		everyLibrary := func(string) error { return errors.New("this is for every library, so it goes before the first") }
		lib.Func("stack", "", everyLibrary)
		lib.BoolFunc("keep", "", everyLibrary)
		lib.Func("stats", "", everyLibrary)
		if err := lib.Parse(rest[1:]); err != nil {
			return c, fmt.Errorf("%s: %w", j.input, err)
		}
		rest = lib.Args()
		c.jobs, flags = append(c.jobs, j), append(flags, f)
	}
	if len(c.jobs) > 1 && (defaults.out != "" || defaults.importPath != "") {
		return c, errors.New("with several libraries, -o and -importpath go after each one")
	}
	for i := range c.jobs {
		j, f := &c.jobs[i], flags[i]
		j.stackSize, j.defines = stackSize, f.defines
		if j.platforms, err = parsePlatforms(f.platforms); err != nil {
			return c, fmt.Errorf("-platforms: %w", err)
		}
		for _, p := range strings.Split(f.fast, ",") {
			if p = strings.TrimSpace(p); p != "" {
				if _, err := path.Match(p, ""); err != nil {
					return c, fmt.Errorf("-fast: bad pattern %q", p)
				}
				j.fast = append(j.fast, p)
			}
		}
		if j.out == "" {
			j.out = "."
			if len(c.jobs) > 1 {
				j.out = libraryDir(j.input)
			}
		}
	}
	return c, nil
}

// libraryDir returns the directory of a library's .zig file, or the project
// directory.
func libraryDir(input string) string {
	if info, err := os.Stat(input); err == nil && info.IsDir() {
		return input
	}
	return filepath.Dir(input)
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
	return generateAll([]job{{input: input, out: out, pkg: pkg, options: o}}, keep)
}

// generated is a library's generated files.
type generated struct {
	job
	lib        *library
	importPath string
	// module is the directory of its module's go.mod, or "" if -importpath
	// set its import path.
	module   string
	wrappers []byte
	// impl has the files in its __zigo__ package, but not the runtime's.
	impl map[string][]byte
}

// generateAll generates the libraries of jobs. They share a runtime, which
// is in the deepest directory that has all of their packages.
func generateAll(jobs []job, keep bool) error {
	shared := len(jobs) > 1
	say := func(j job, format string, args ...any) {
		if shared {
			format = j.input + ": " + format
		}
		fmt.Fprintf(os.Stderr, "zigo: "+format+"\n", args...)
	}
	var all stats
	var outs []*generated
	dirs := map[string]string{} // The libraries, by their packages' directories.
	for _, j := range jobs {
		dir, err := filepath.Abs(j.out)
		if err != nil {
			return err
		}
		if other, ok := dirs[dir]; ok {
			return fmt.Errorf("%s and %s would both be in %s, but a package can only have one library", other, j.input, j.out)
		}
		dirs[dir] = j.input
		if j.pkg == "" {
			j.pkg = os.Getenv("GOPACKAGE")
			if shared {
				j.pkg = packageName(dir)
			}
		}
		if j.pkg == "" {
			j.pkg = filepath.Base(dir)
		}
		if !regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`).MatchString(j.pkg) {
			return fmt.Errorf("%q is not a valid Go package name; set -pkg", j.pkg)
		}
		g := &generated{job: j, importPath: j.importPath}
		if g.importPath == "" {
			if g.importPath, err = packageImportPath(j.out); err != nil {
				return err
			}
			if g.module, err = moduleRoot(j.out); err != nil {
				return err
			}
		}
		outs = append(outs, g)
	}
	runtimeAt, runtimePath, err := sharedRuntime(outs, dirs)
	if err != nil {
		return err
	}
	for _, o := range outs {
		lib, err := buildLibrary(o.input, o.options, keep)
		for _, s := range buildStats.Steps {
			if shared {
				s.Name = o.input + ": " + s.Name
			}
			all.Steps = append(all.Steps, s)
		}
		all.PeakMemory = max(all.PeakMemory, buildStats.PeakMemory)
		buildStats = all
		if err != nil {
			if shared {
				err = fmt.Errorf("%s: %w", o.input, err)
			}
			return err
		}
		// They all have the same -stack.
		if o != outs[0] && lib.layout != outs[0].lib.layout {
			return fmt.Errorf("%s: its layout differs from %s's", o.input, outs[0].input)
		}
		o.lib = lib
	}
	var used features
	for _, o := range outs {
		if err := o.generate(runtimePath); err != nil {
			if shared {
				err = fmt.Errorf("%s: %w", o.input, err)
			}
			return err
		}
		f := usedFeatures(o.lib.images, o.lib.exports)
		used = features{
			threadLocals: used.threadLocals || f.threadLocals, libc: used.libc || f.libc, rows: used.rows || f.rows,
			errors: used.errors || f.errors, values: used.values || f.values, io: used.io || f.io,
		}
	}
	runtime, err := runtimeFiles(outs[0].lib.zig.version, used, outs[0].lib.layout)
	if err != nil {
		return fmt.Errorf("copying the runtime: %w", err)
	}
	for _, o := range outs {
		if err := writeOutput(o.out, o.wrappers, o.impl); err != nil {
			return err
		}
	}
	if err := writeRuntime(runtimeAt, runtime); err != nil {
		return err
	}
	for _, o := range outs {
		o.report(func(format string, args ...any) { say(o.job, format, args...) })
	}
	return nil
}

// sharedRuntime returns where the libraries' runtime goes: the deepest
// directory with all of their packages, and its import path. dirs has the
// packages' directories.
func sharedRuntime(outs []*generated, dirs map[string]string) (string, string, error) {
	var common string
	for dir := range dirs {
		if common == "" {
			common = dir
		}
		for !strings.HasPrefix(dir+string(filepath.Separator), common+string(filepath.Separator)) && common != filepath.Dir(common) {
			common = filepath.Dir(common)
		}
	}
	var base string
	for i, o := range outs {
		dir, err := filepath.Abs(o.out)
		if err != nil {
			return "", "", err
		}
		rel, err := filepath.Rel(common, dir)
		if err != nil {
			return "", "", err
		}
		b := o.importPath
		if rel != "." {
			var ok bool
			if b, ok = strings.CutSuffix(o.importPath, "/"+filepath.ToSlash(rel)); !ok {
				b = ""
			}
		}
		if i == 0 {
			base = b
		} else if b != base || b == "" || o.module != outs[0].module {
			return "", "", fmt.Errorf("%s and %s are not in the same Go module, so they cannot share a runtime. Run zigo once for each module",
				outs[0].input, o.input)
		}
	}
	at, path := filepath.Join(common, implDir, runtimeDir), base+"/"+implDir+"/"+runtimeDir
	if user, err := otherUser(common, path, dirs); err != nil {
		return "", "", err
	} else if user != "" {
		return "", "", fmt.Errorf("%s uses the runtime in %s too, so replacing it could break that library. Generate it in the same zigo command",
			relative(user), relative(at))
	}
	return at, path, nil
}

// otherUser returns a zigo.go under dir, but not in dirs, that imports the
// runtime at path, or "" if there is none. Only those can, as zigo puts a
// runtime in a directory with all of its libraries' packages.
func otherUser(dir, path string, dirs map[string]string) (string, error) {
	var user string
	quoted := []byte(strconv.Quote(path))
	err := filepath.WalkDir(dir, func(file string, d os.DirEntry, err error) error {
		switch {
		case err != nil || user != "":
			return err
		case d.IsDir():
			name := d.Name()
			if file != dir && (name == implDir || name == "zig-pkg" || name == "vendor" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(file, "go.mod")); err == nil && file != dir {
				// Another module.
				return filepath.SkipDir
			}
		case d.Name() == "zigo.go":
			if _, ok := dirs[filepath.Dir(file)]; ok || !isGenerated(file) {
				return nil
			}
			data, err := os.ReadFile(file)
			if err == nil && bytes.Contains(data, quoted) {
				user = file
			}
			return err
		}
		return nil
	})
	return user, err
}

// relative returns path relative to the current directory, if it can.
func relative(path string) string {
	wd, err := os.Getwd()
	if err != nil {
		return path
	}
	if rel, err := filepath.Rel(wd, path); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return path
}

// packageName returns the name of the Go package in dir, from its files, or
// "" if it has none.
func packageName(dir string) string {
	files, _ := filepath.Glob(filepath.Join(dir, "*.go"))
	var found string
	for _, file := range files {
		f, err := parser.ParseFile(token.NewFileSet(), file, nil, parser.PackageClauseOnly)
		if err != nil || strings.HasSuffix(f.Name.Name, "_test") {
			continue
		}
		// Rather than one that zigo generated before.
		if !isGenerated(file) {
			return f.Name.Name
		}
		found = f.Name.Name
	}
	return found
}

// generate generates a library's files, which use the runtime at runtime.
func (o *generated) generate(runtime string) error {
	lib := o.lib
	env, name, images, exports, skips := lib.zig, lib.name, lib.images, lib.exports, lib.skips
	o.impl = map[string][]byte{}
	for _, t := range builtTargets(images) {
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
		data, segments := img.fileData()
		at := tableOffsets{relocs: len(data)}
		at.imports = at.relocs + len(relocs)
		at.symbols = at.imports + len(imports)
		src, err := platformSource(env.version, runtime, name, t, img, segments, img.exports, exports, at)
		if err != nil {
			return fmt.Errorf("formatting generated code: %w", err)
		}
		o.impl["zigo_"+t.file()+".go"] = src
		o.impl[dataFile(t)] = slices.Concat(data, relocs, imports, symbols)
	}
	var err error
	if o.impl["zigo_other.go"], err = otherSource(env.version, runtime, name, builtTargets(images), exports); err != nil {
		return fmt.Errorf("formatting generated code: %w", err)
	}
	if err := checkPrivate(exports, lib.types, lib.docs.names, o.pkg, o.trim); err != nil {
		return err
	}
	o.wrappers, err = wrapperSource(env.version, o.pkg, o.importPath, runtime, name, exports, lib.types, skips, lib.docs, o.trim)
	if err != nil {
		return fmt.Errorf("formatting generated code: %w", err)
	}
	return checkGoNames(o.wrappers, o.out, o.pkg, declOrigins(exports, lib.types, lib.docs.names, o.trim))
}

// report prints what zigo generated for the library.
func (o *generated) report(say func(format string, args ...any)) {
	images, exports, skips := o.lib.images, o.lib.exports, o.lib.skips
	for _, w := range o.lib.warnings {
		say("warning: %s", w)
	}
	for _, s := range skips {
		say("skipped %s: %s", s.name, s.reason)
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
	say("%s mode: %d of %d functions use the fast path, and %d more do on some platforms", o.mode, fast, count, sometimes)
	for _, t := range builtTargets(images) {
		img := images[t.String()]
		tl := ""
		if img.threadLocals != nil {
			tl = fmt.Sprintf(", %d bytes of threadlocal variables", img.threadLocals.memSize)
		}
		lc := ""
		if n := len(img.libcFunctions); n > 0 {
			lc = fmt.Sprintf(", with libc for %d functions", n)
		}
		say("%s: %d functions, %d skipped, %s in memory, %d pointers to relocate%s%s",
			t, count, len(skips), size(img.memSize), len(img.relocs), tl, lc)
	}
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

// moduleRoot returns the directory of the go.mod of the module that dir is
// in.
func moduleRoot(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for root := dir; ; root = filepath.Dir(root) {
		if _, err := os.Stat(filepath.Join(root, "go.mod")); err == nil {
			return root, nil
		}
		if filepath.Dir(root) == root {
			return "", fmt.Errorf("%s is not inside a Go module", dir)
		}
	}
}

// writeRuntime writes the runtime's files into dir, replacing what zigo
// generated there before.
func writeRuntime(dir string, files map[string][]byte) error {
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	for file, data := range files {
		file := filepath.Join(dir, filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, data, 0o644); err != nil {
			return err
		}
	}
	return nil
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
