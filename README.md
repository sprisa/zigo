# zigo

Call Zig from Go without cgo.

> [!WARNING]
> **Do not use zigo in production yet.** It is experimental, and its API, generated code and runtime will change without notice until v1.

zigo builds a Zig library into a memory image, generates Go functions for its `pub` functions, and loads the image when your program first calls it. Your program stays a single binary built with `CGO_ENABLED=0`, which is static on Linux, and building it needs only Go: the generated files are committed. They have no dependencies, not even on zigo, so your library is portable too: [any program can use it](#portable-libraries).

It also works with C, which Zig compiles, including C that needs libc: [sqlite](sqlite) is an SQLite package for Go, with a `database/sql` driver, that needs no cgo. In its [benchmarks](sqlite/README.md#benchmarks), it is usually faster than the other SQLite drivers tested, including those that use cgo.

It works with small Zig files and with existing Zig projects: [examples/ghostty](examples/ghostty) runs Ghostty's terminal emulator library, libghostty-vt, which [go-libghostty](https://github.com/mitchellh/go-libghostty) calls through cgo.

Write normal Zig, and get normal Go:

```zig
// sum.zig
const std = @import("std");

/// Adds up the numbers in text, which are separated by commas.
pub fn sum(text: []const u8) !i64 {
    var total: i64 = 0;
    var parts = std.mem.splitScalar(u8, text, ',');
    while (parts.next()) |part| total += try std.fmt.parseInt(i64, part, 10);
    return total;
}
```

```go
//go:generate go run github.com/sprisa/zigo sum.zig

total, err := Sum("1,2,3") // 6, nil
total, err = Sum("1,two")  // 0, ErrInvalidCharacter
```

Functions that return or take many rows can [pass them in batches](#streams-and-bulk-input), so that each row costs a few nanoseconds rather than a call:

```zig
comptime {
    zigo.stream("users", Users, .{}); // Users has a next function.
}
```

```go
for user, err := range lib.Users(users) {
```

**Status:** experimental. Linux and [macOS](#macos), on amd64 and arm64: see [Platforms](#platforms).

## Requirements

- Go 1.26 or newer.
- Zig 0.17 to generate. Building the Go package afterwards needs only Go.

## Platforms

| | Linux | macOS | Windows | FreeBSD | OpenBSD | NetBSD | Android | iOS |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| amd64 | Yes | Yes | No | No | No | No | No | No |
| arm64 | Yes | Yes | No | No | No | No | No | No |

Other architectures, such as 386, arm, riscv64, loong64, ppc64le and s390x, and other systems, such as illumos and WebAssembly, are not supported.

- **macOS 13 and later.**
- **Any amd64 or arm64 CPU.** Libraries are built for the baseline of each: x86-64, as with Go's default `GOAMD64=v1`, and ARMv8.0.
- **With or without cgo.**
- **On platforms that are not supported, the generated code compiles.** `zigoLib.Available()` returns false, [functions that can fail](#functions) return an error that is `errors.ErrUnsupported`, and other calls panic with it.
- **Do not use zigo on Android or iOS.** Go builds for them use the Linux and macOS images, as Go treats Android as Linux and iOS as macOS. They are untested there, and iOS does not let programs load code.

Each change is tested on:

| Platform | Tested on |
| --- | --- |
| Linux amd64 | Ubuntu 26.04 in an emulated x86-64 virtual machine, with and without the race detector. Not on real x86 hardware. |
| Linux arm64 | An Apple M4 Max, in a container with Linux 7.2, with and without the race detector |
| macOS amd64 | Rosetta 2 on an Apple M4 Max. Not on an Intel Mac. |
| macOS arm64 | An Apple M4 Max with macOS 27.2, with and without the race detector |

## Usage

Put the Zig source in a Go package directory, then add a `go:generate` line to one of the package's Go files:

```go
//go:generate go run github.com/sprisa/zigo walk.zig
```

`go generate` writes these files. Commit them all:

| File | Contents |
| --- | --- |
| `zigo.go` | A Go function for each `pub` or exported function, and a list of those zigo skipped |
| `__zigo__/zigo_<os>_<arch>.zigo` | The image: the compiled library's code and data, without long runs of zeros, and tables of its pointers, functions and source lines |
| `__zigo__/zigo_<os>_<arch>.go` | The image's layout and the functions' offsets |
| `__zigo__/zigo_other.go` | Stubs for platforms the library does not support |
| `__zigo__/zig/` | The library's own copy of zigo's runtime, which loads the image and calls into it |

`zigo.go` is the package's API, which your own code in the package can add to. `__zigo__` and `__zigo__/zig` are packages of their own. The go tool skips directories starting with `_` in patterns like `./...`, so it stays out of the way.

The images are committed so that building your package needs only Go, as `go:embed` puts them into the binary. Without them, every build would need Zig, the way cgo needs a C compiler. There is one for each platform, and a program only includes its own. Their size is the library's: up to 27 KB each for the basic example, 1.6 MB for SQLite, and 2.2 MB for libghostty-vt. They leave out what only a dynamic loader or an unwinder reads, and long runs of zeros, which the loader fills in. `TestImagesStaySmall` fails if an example's images grow more than about 2%. They are reproducible: the same Zig version generates the same files on any machine. That includes those for macOS, which you can generate on Linux.

Each package holds one zigo library. `zigoLib.Available()` reports whether the current platform supports it.

### Several libraries

To generate several libraries together, give zigo all of them:

```go
//go:generate go run github.com/sprisa/zigo clonefile/go.zig clonetree/go.zig
```

Each library's package is the directory of its file, or its project's directory, unless `-o` says otherwise. Its name is the one that the package's Go files have, or the directory's. Flags before the first library are for all of them, and flags after a library are only for it:

```go
//go:generate go run github.com/sprisa/zigo -O ReleaseFast core/core.zig -fast hash* extra/extra.zig
```

The libraries share one copy of zigo's runtime, in `__zigo__/zig` in the deepest directory that has all of their packages, which must be in one Go module. It has what any of them uses. In a program, that saves 10–13 KB for each library after the first, their calls share one pool of Zig stacks, and their `Panic` types are the same type. Each library still has its own image, types and errors.

- **`-stack`, `-keep` and `-stats` are for every library**, so they go before the first. The libraries share their stacks, so they have the same size.
- **Generate libraries that share a runtime in one command.** A library that zigo generates on its own gets its own copy, as before. zigo stops, rather than replace a runtime that a library from another command uses: one with a generated `zigo.go` in the runtime's directory, or under it.
- **If one library fails to build, zigo writes none of them.**

[examples/shared](examples/shared) shows this.

### Functions

Every `pub fn` in the file becomes a Go function. The file does not need to import `zigo`, so other Zig code can use it too. To choose what Go gets, give zigo a small file for Go, which makes functions from others `pub`:

```zig
// go.zig
pub const clone = @import("core.zig").clone; // fn clone(src: []const u8, dst: []const u8) !void
```

This is all that Go needs. There is no Go code to write:

```go
func Clone(src, dst string) error
```

| Zig | Go |
| --- | --- |
| `fn f(path: []const u8) void` | `func F(path string)` |
| `fn f(x: u32) T` | `func F(x uint32) T` |
| `fn f(path: []const u8) !void` | `func F(path string) error` |
| `fn f(path: []const u8) !T` | `func F(path string) (T, error)` |

The Go function's parameters have the same names. [Types](#types) lists the rest, such as structs, and how zigo provides [allocators](#allocators). zigo skips functions that it cannot call yet, such as those that are generic or inline, or use tagged unions. `zigo.go` lists them, with the reason and [what to do instead](#skipped-functions). [examples/values](examples/values) shows the main types, and [tests/functions](tests/functions) and [tests/values](tests/values) test all of this.

- **Each error has a constant**, such as `ErrWrongType` for `error.WrongType`, if its name can be part of one. That includes errors that only some platforms have. `errors.Is(err, ErrWrongType)` finds it, and so does `errors.Is(err, Error("WrongType"))`, which also works for functions that return `anyerror`, as those have no list of errors. Together, the constants are all the errors that the library can return, other than those, including from [streams](#streams-and-bulk-input). `Error` is a string type, so a `switch` can use them as well.
- **Some errors match Go's too**, by name: `FileNotFound` is `fs.ErrNotExist`, `PathAlreadyExists` is `fs.ErrExist`, `AccessDenied` and `PermissionDenied` are `fs.ErrPermission`, and `OperationUnsupported` is `errors.ErrUnsupported`. These are the names that Zig's standard library uses. A Zig error is only a name, so a match does not say where an error came from. Other code can use the same name for something else, and so can Zig's standard library, which also returns `AccessDenied` for mapping a file that is busy. Use the constants to tell errors apart. Which errors match can grow.
- **An error's message is its name**, such as `WrongType`.
- **After an error, the value is its type's zero value.**
- **Panics are still [Go panics](#panics)**, not errors. That includes values from Go that the Zig type does not have, such as 3 for an `enum { a, b }`, a number that does not fit in a `u21`, or nil for a pointer that is not optional.
- **On platforms that zigo does not support**, functions that can fail return an error that is `errors.ErrUnsupported`. Others panic with it. If the library cannot be loaded on a supported platform, both panic.
- **A `pub fn` costs up to about 3 ns more than an `export fn` that does the same thing.** With one goroutine, adding two numbers took 6.9 ns on macOS arm64, and 6.7 ns as an `export fn`. On Linux arm64, it took 8.9 ns and 8.2 ns. Counting a byte in a short string took 21 ns and 22 ns on macOS, and 27 ns and 24 ns on Linux. Returning a value with a possible error took 14 ns on macOS and 18 ns on Linux, as it allocates space for the value. Returning only an error allocates nothing unless there is one.

`export fn`s become Go functions as well, with C's types. Use them for code that is already written that way. Functions in files that the library's file imports only become Go functions if they are exported, or that file makes them `pub`.

### Private functions and types

A `pub` function or type in the library's file whose name starts with one underscore is private in Go: its name starts with a lower-case letter, so only the package's own Go code can use it. That code can wrap it, to add a `context.Context`, a callback or a simpler API, and keep it out of the package's API:

```zig
// go.zig
pub const list = core.list; // func List
pub const _removerDelete = core.Remover.delete; // func removerDelete
pub const _CreateOptions = core.CreateOptions; // type createOptions
```

```go
// delete.go, the package's own code
func Delete(ctx context.Context, dir, id string) error {
	// ... removerDelete(...) ...
}
```

- **Only names change.** The image and how calls are made stay the same, and so do the docs, which start with the lower-case name.
- **A type is public unless its name in the library's file starts with an underscore**, whatever uses it. A type without a name of its own, such as a struct inside another, is named after the first function or type that uses it, and is private if that is. zigo looks at public functions first, so a type that one of them uses is public.
- **zigo checks names when it generates the code**, so that the package compiles. It is an error if a private name would be a Go keyword, such as `_type`, would hide one of Go's own names, such as `_len`, or would be `init`; if it starts with `zigo`; if two names would be the same; if a public function, or a field of a public type, uses a private type; or if a private type would have the name of a variable in the generated code, such as `_V`. It is also an error if the package's own Go files declare a name that `zigo.go` does, or import a package with one, for public names too.
- **Private functions that nothing calls are not a problem.** Go's compiler and `go vet` do not report them, and `staticcheck` leaves generated files out of that check.
- **[`-fast`](#fast-calls) patterns match Zig's names**, so they include the underscore: `-fast _remover*`.

[examples/words](examples/words) shows this.

### Docs

Zig's `///` comments become Go's. zigo finds them in the library's files and in its [modules](#zig-modules), but not in Zig's standard library, or in projects built from a directory.

```zig
/// Clones src to dst. It:
/// - never copies data;
/// - never replaces anything.
pub fn clone(src: []const u8, dst: []const u8) Error!void {
```

```go
// Clone clones src to dst. It:
//
//   - never copies data;
//   - never replaces anything.
//
// Clone can return ErrPathAlreadyExists or ErrWrongType.
func Clone(src, dst string) error
```

- **Functions:** for `pub const clone = core.clone`, a comment there comes first. Otherwise, zigo follows the name, and uses the first comment it finds, up to the function's own. This also works for `export fn`s. A function with no comment gets a short one, such as "Clone calls the Zig function clone."
- **Errors:** an error's constant gets its comment from the error sets in functions' declared return types, such as `Error!void`. zigo follows names, imports and `||`. As in Zig, a comment on the left of a `||` comes first. With `!void`, the compiler finds the errors, so there is no set to read. If functions have different comments for an error, its constant has none, and zigo prints a warning. Errors in a `pub` error set in the library's own file come before all of these, so it can have comments for Go:

  ```zig
  // go.zig
  pub const Error = error{
      /// The source and destination are on different filesystems.
      CrossDevice,
  };
  ```
- **Types, fields and enum values:** these have the comments from where they are declared. As for functions, one on `pub const Snapshot = core.Snapshot` in the library's file comes first. For a file that is a struct, it is the comment at the start of the file. This is only for types that `pub fn`s use. A type also gets its name from the first such line, so the library can choose it: `pub const CreateOptions = create.Options` makes it `CreateOptions`, and `pub const _CreateOptions = create.Options` makes it [private](#private-functions-and-types), `createOptions`. Otherwise, it has its own name, with more in front of it if another type has that.
- **The first word:** Go's comments start with a name. "Clones src" becomes "Clone clones src" only if the first word is also the first in the function's name, or is "Returns". Anything else stays as it is, because changing it could read badly. "Lists are sorted" does too.
- **Markdown:** lists, headings and code blocks become Go's. Go cannot put a list in another, so items in inner lists go in the outer one. Other Markdown, such as `` `code` ``, stays as it is.
- **No comment can change how the package builds.** A line such as `go:embed` is only text.

### Zig modules

Zig does not allow relative imports from outside the directory of the library's file. To share code between libraries, make it a module in a `build.zig`, and run zigo in that directory:

```zig
// build.zig
const shared = b.createModule(.{ .root_source_file = b.path("shared/shared.zig") });
const lib = b.createModule(.{
    .root_source_file = b.path("lib/lib.zig"),
    .target = b.standardTargetOptions(.{}),
});
lib.addImport("shared", shared);
b.installArtifact(b.addLibrary(.{ .name = "lib", .root_module = lib }));
```

```go
//go:generate go run github.com/sprisa/zigo lib/lib.zig
```

zigo finds the first library or program in the build's steps whose root file is the given one, and adds the modules it imports, including indirect ones and those from packages. If there is none, or the current directory has no `build.zig` or does not contain the file, the file can only import `zigo` and Zig's own modules. zigo does not look for a `build.zig` in parent directories. [examples/modules](examples/modules) shows this.

- **zigo only uses the modules**, not other settings, such as C files, include paths, libc or optimization. It compiles modules with its own settings.
- **It reads `build.zig`'s default configuration**, once for all platforms. If `build.zig` chooses modules for a specific target, they may be wrong for the platforms zigo builds for.
- **Modules must be source files.** zigo stops with an error if the build generates one, as `addOptions` does.
- **`@import("zigo")` in the library's file is always zigo's own module**, even if `build.zig` has an import with that name. Other modules can only import `zigo` if `build.zig` gives them one, which is not zigo's.
- As with `zig build`, if `build.zig.zon` has packages to download, Zig puts them in `zig-pkg`.

Given a directory, zigo builds it as a project instead, as below. `-add`'s file cannot import these modules.

### Existing Zig projects

Given a directory instead of a `.zig` file, zigo runs the project's `build.zig` once per platform with `-Dtarget`, `-Dcpu` and `-Doptimize`, and links the static library it installs:

```go
//go:generate go run github.com/sprisa/zigo -export ghostty_ -trim ghostty_ .
```

The build must use `b.standardTargetOptions` and `b.standardOptimizeOption`, build position-independent code, and install one static library under `lib/`. A library built this way keeps its own panic handler, so a Zig panic crashes the program with Go's crash report rather than becoming a Go panic.

This is also how to use C: list its source files in `build.zig`, as [sqlite/lib](sqlite/lib/build.zig) does. C libraries need these settings on their module:

- `.link_libc = true`, for libc's headers, if they use them.
- `.sanitize_c = .off`. Otherwise, Zig adds checks for undefined behavior to C in Debug builds, which need functions that zigo does not link, such as `__ubsan_handle_mul_overflow`.
- `.stack_protector = false`. On amd64, stack protectors read the thread pointer, which belongs to Go's runtime. zigo reports an error if they are on.
- No optimization in Debug builds, since zigo reads function signatures from one. That is Zig's default, so leave out flags like `-O2`.

### Flags

| Flag | Default | Meaning |
| --- | --- | --- |
| `-o` | `.` | Output Go package directory. With [several libraries](#several-libraries), each one's default is its own directory. |
| `-pkg` | `$GOPACKAGE` | Go package name. With several libraries, each one's default is the name that its package's Go files have. |
| `-importpath` | from `go.mod` | The output package's import path |
| `-O` | `ReleaseSafe` | Zig optimize mode. `ReleaseSafe` keeps bounds and overflow checks, which become Go panics. |
| `-export` | | Only `pub` and exported functions whose names start with this prefix become Go functions |
| `-trim` | | Prefix to remove from Zig names, so `-trim ct_` turns `ct_walk` into `Walk` |
| `-lib` | `lib/*.a` | Build mode: the static library the build installs, as a pattern under its prefix |
| `-stack` | `1M` | The size of the stacks the library runs on, such as `256K` or `8M`. They take up memory only as they are used. It is for every library, so it goes before the first. |
| `-lc` | off | For single files: allow libc's C headers and `std.c`. Whether zigo links [libc](#libc) depends only on what the library uses. |
| `-platforms` | all four | Comma-separated platforms to build for, such as `linux,darwin/arm64`. Use it for a library that does not support them all. |
| `-add` | | Build mode: a Zig file to [add to the library](#adding-to-an-existing-library), such as one with streams |
| `-D` | | Build mode: an option for `zig build`, such as `-D simd=false`. Repeatable. |
| `-mode` | `auto` | How wrappers call Zig: `auto` uses the [fast path](#fast-calls) for functions zigo proves bounded, `regular` never does, `fast` always does |
| `-fast` | | Comma-separated patterns of Zig function names to always call through the fast path |
| `-stats` | | Write the build's time and peak memory, per step, as JSON to this file |
| `-keep` | | Keep the intermediate build files |

Every generated Go file starts with the zigo and Zig versions that produced it, such as `// Code generated by zigo 0.1.0 with Zig 0.17.1 from walk.zig. DO NOT EDIT.`, so a diff after upgrading either one is easy to explain.

### Fast calls

A regular call tells Go's scheduler that the goroutine is busy outside Go, the way cgo and system calls do, so other goroutines and the garbage collector carry on during it. That handoff is most of a call's cost. A fast call skips it: the goroutine is pinned to its processor and runs Zig on that processor's stack, like a Go assembly function.

| | Linux arm64 | macOS arm64 |
| --- | --- | --- |
| zigo, fast | 6.1 ns | 6.0 ns |
| cgo | 15 ns | 15 ns |
| zigo, regular | 19 ns | 19 ns |

Those are for one goroutine. With 12 calling at once, on 16 cores, regular calls took 28–31 ns on Linux, and cgo's 23–27 ns.

During a fast call the goroutine cannot be preempted, and a garbage collection waits for it to finish, so it suits only functions that return within microseconds and never block.

By default (`-mode auto`), zigo decides by analyzing each function's machine code, for each platform. If only some platforms can use the fast path, the generated code chooses with a constant, which costs nothing. zigo uses the fast path only for functions it proves bounded: nothing they can reach loops, recurses, makes a system call, calls or jumps through a pointer, or waits, and they can run at most 2,000 instructions, including in the functions they call. Code that jumps backward is not a loop unless it can repeat. A `switch` can use a jump table, if zigo can prove everywhere that it goes: it tracks what each register can hold, to find the table and how many entries it has. Anything the analysis cannot decode or does not recognize counts as unbounded, so it may miss bounded functions, but must never pass an unbounded one. Each generated call says which path it takes and why:

```go
func CountEntries(path string) int64 {
	// Regular path: on linux/amd64, it calls basic.countDir, which is
	// unbounded: it makes a system call.
	zigoR := zigoLib.Call2(__zigo__.Fn_count_entries, ...)
```

The analysis is tested two ways: hand-assembled code exercising each of its rules on both architectures, and [tests/fastmode](tests/fastmode), Zig functions named for what they really are (`bounded_*`, `unbounded_*`, or `maybe_*` for known misses), which a test checks the analysis against on each platform. For the jump tables, other tests change each thing that the proof needs, and compare which registers it thinks each instruction changes with Go's disassembler, for millions of random ones. For libghostty-vt it picks 70 of 209 functions, and for SQLite 42 of 276.

Some functions look quick, but are not safe to pick. Many of SQLite's simplest ones, such as `sqlite3_changes`, can wait for a lock. Ghostty's `_new` and `_free` functions call the allocator they are given. Functions that read a string or a list take longer for longer ones.

`-fast` forces the fast path for functions you know are short, and zigo warns about any it could not prove. Hand-written code can also choose per call: the Ghostty example writes small buffers through the fast path and large ones through the regular one. Libraries with `threadlocal` variables take the regular path for fast calls on Linux amd64, where swapping the thread pointer means blocking signals.

## Layout

| Package | What it is |
| --- | --- |
| `github.com/sprisa/zigo` | The `zigo` command |
| `github.com/sprisa/zigo/zig` | The source of the runtime that each library gets a copy of, and `zigo.zig`, the Zig module every library is built with. Generated code does not import it. |
| `github.com/sprisa/zigo/sqlite` | SQLite without cgo, in a Go module of its own |
| `github.com/sprisa/zigo/examples/...` | [Examples](#examples) |
| `github.com/sprisa/zigo/tests/...` | Libraries for zigo's tests |

## Portable libraries

A package with a zigo library works in any Go program, as any other dependency does, including when it is vendored. (If you move the package to another import path, run `go generate` again.) It needs no Zig, C compiler, libc or zigo, and does not depend on which versions of zigo other packages use.

That is because each library has its own copy of zigo's runtime. An image and its runtime must agree on details such as how a Zig stack is laid out, down to the byte. If packages shared one runtime, Go would choose its newest version for all of them, whichever version of zigo had built their images. Instead, zigo writes both at once, from [one definition](layout.go) of that layout. [tests/portable](tests/portable) tests libraries with different layouts running together in one program.

To upgrade a library to a new version of zigo, run `go generate` again.

Copies cost little. Each has 42 KB of source for a typical library. Thread-locals add 16 KB, streams 8 KB, allocators and Go types 3 KB, and errors 1 KB, but only to libraries that use them, as with the code for setting up libc. In a program, each adds 10–13 KB, and its library's calls have their own stacks. Libraries that zigo [generates together](#several-libraries) share one copy.

Since every library has its own types, what they have in common does not depend on them:

- Every library's panics have the same [method](#panics).
- Every library's `ErrUnsupported` is `errors.ErrUnsupported`, as far as `errors.Is` is concerned.

## Types

### `pub` functions

| Zig | Go |
| --- | --- |
| `u8` … `u64`, `i8` … `i64`, `usize`, `isize` | `uint8` … `uint64`, `int8` … `int64`, `uint`, `int` |
| Other integers up to 64 bits, such as `u21` | The next larger one, such as `uint32` |
| `bool`, `f32`, `f64` | `bool`, `float32`, `float64` |
| `[]const u8` | `string`. A parameter takes a `string` or a `[]byte`: see below. |
| Other slices, such as `[]u8`, `[]const f64` or `[]const []const u8` | `[]byte`, `[]float64`, `[]string` |
| `[4]u32` | `[4]uint32` |
| `enum { red, green }` | `type Color uint8`, with constants such as `ColorRed`. An enum with a size, such as `enum(i16)`, has that. |
| `struct` and `extern struct` | A struct with the same fields, in the same order |
| `packed struct(u16)` | The integer |
| A parameter or field that is optional, such as `?u32` or `?[]const u8` | A pointer, such as `*uint32` or `*string`. For other slices, such as `?[]const u32`, it is a slice, and null is nil. |
| A result that is optional, such as `?u32` or `!?u32` | `(uint32, bool)` or `(uint32, bool, error)`. The `bool` is false for null. |
| A parameter that is a pointer to a struct, such as `*T`, `*const T` or `?*T` | `*T`. Only a `?*T` can be nil. |
| `std.mem.Allocator` | Nothing: [zigo provides it](#allocators) |
| `std.Io` | [`ctx context.Context`](#waiting-and-cancelation), as the first parameter |
| Other pointers, and C's other types | As for [exported functions](#exported-functions) |

Structs can have any of these types in them except pointers and allocators, and can have themselves in their own slices.

**A `[]const u8` parameter takes a `string` or a `[]byte`**, or a type based on either, without copying it. The Go function is generic, with a type parameter for each one, so that a call can mix them. It is `T` for one, and named after its parameter for several:

```go
func Hash[T ~string | ~[]byte](data T) uint64
func Clone[TSrc, TDst ~string | ~[]byte](src TSrc, dst TDst) error
```

```go
lib.Hash("abc")      // A string, as before
lib.Hash(buf[:n])    // A []byte
```

Results, fields, slices of text such as `[]const []const u8`, and optional text such as `?[]const u8` stay as in the table. Go copies or converts those anyway. A `[]byte`'s bytes must not change during the call, including through another of its parameters, as Zig expects them not to. Bytes on a goroutine's stack move to the heap, as for any slice that Go passes. `[:0]const u8` is not supported, because Go's text does not end with a 0: take a `[]const u8`, and copy it in Zig, with `std.posix.toPosixPath` or `allocator.dupeSentinel`.

Results are copied to Go's memory, so they are safe to keep, whatever Zig does next. Short strings in the same result share blocks of up to 4 KiB, which stay as long as any of their strings do. To keep only a few, use `strings.Clone`. Parameters are not copied unless their types are laid out differently in Zig. Either way, Zig must not change or keep them, other than as below. A slice that is not optional is never nil in a result, and null and empty are different.

- **Zig can change a struct through a pointer** that is not `*const`. Go sees the changes after the call, even if it returns an error, but not if it panics. Zig usually has a copy of the struct, so it must not keep the pointer, and other goroutines must not use the struct during the call. That makes this a simple way to return more about an error:

  ```zig
  pub const Diagnostics = struct { path: []const u8 = "" };

  pub fn list(arena: std.mem.Allocator, dir: []const u8, diagnostics: ?*Diagnostics) ![]const Snapshot {
  ```

  ```go
  var d Diagnostics
  snapshots, err := List(dir, &d) // Or nil.
  ```

- **What Zig returns can point into what it was given**, including part of a struct that a pointer points to, such as `d.buf[0..d.len]`, as zigo copies it for Go first. zigo skips functions whose result is a pointer, rather than a slice, that could point into its copy of a struct, such as a `*const u64` into a struct with a `u64`.
- **Go passes every field.** A field that is not set is Go's zero value, rather than Zig's default.
- **If Zig returns pointers to a struct, it keeps them.** If any `pub fn` returns a `*T`, or puts one in a `**T`, then `T` is something that Zig keeps, and every pointer to it is an `unsafe.Pointer` or, as a result, a `uintptr`. So are pointers to a struct with something in it that Go cannot have, such as a pointer, a `std.atomic.Value` or a tagged union.
- **Slices that Go passes in structs must be `const`**, and so must other slices that have to be converted. A struct such as `std.ArrayList` also has a capacity, for memory after the end of its slice. Go's copy of the slice would not have that memory, so Zig would write past its end. zigo treats a pointer to one as something that Zig keeps.
- **A function can have 12 parameters**, with those that zigo adds: one for most results that are not just a number, or come with an error or `bool`, and one for memory, if it needs any.

A call that needs memory, for an allocator or to convert values, starts with 4 KiB that zigo reuses. On macOS arm64, returning a short string took 34 ns, or 64 ns with an allocator. A list of 10 structs, with two strings and an optional value each, took 430 ns. These were measured on a busy machine.

### Allocators

If a `pub fn` has a `std.mem.Allocator` parameter, Go's function does not. zigo provides one that lasts for the call:

```zig
pub fn repeat(allocator: std.mem.Allocator, text: []const u8, count: usize) ![]u8 {
```

```go
func Repeat(text string, count uint) ([]byte, error)
```

After copying the result to Go's memory, zigo frees everything that was allocated, including after an error or a panic. Freeing memory sooner is fine, but only makes a difference for what was allocated last. How zigo allocates it can change.

So a function must not keep anything that it allocates. zigo skips functions that could, with the reason in `zigo.go`, if their types show it. These have an allocator and:

- **A result that is a pointer which is not copied**, such as `!*Parser`. It would point to memory that was freed.
- **A pointer that they could use to keep something**, such as `*Parser` or `*std.ArrayList(u8)`. A `*const Parser` is fine if it has no pointers to anything that can change and keep memory. So is a pointer to a struct that Go can make, as what Zig puts there is copied.

Use another allocator for those, such as `std.heap.smp_allocator`. zigo cannot tell if a function keeps memory in a global variable, so check for that yourself.

### Waiting and cancelation

If a `pub fn` has a `std.Io` parameter, Go's function starts with a context, wherever the `std.Io` is:

```zig
pub fn pop(io: std.Io) std.Io.Cancelable!?u64 {
    try mutex.lock(io);
    defer mutex.unlock(io);
    while (length == 0) {
        if (closed) return null;
        try not_empty.wait(io, &mutex);
    }
```

```go
func Pop(ctx context.Context) (uint64, bool, error)
```

When Zig code waits, zigo saves its registers on its stack and returns to Go. Go waits as it does for a channel or a timer, then continues the Zig code, maybe on another thread. So a thousand waiting calls need a few threads, not a thousand. Each one does keep its stack.

When the context ends, the next function that can return `error.Canceled` does, or the one that is waiting. The rest is as `std.Io` says: only one function is canceled, unless the code calls `recancel`, and none are while `swapCancelProtection` blocks it. Code that is working rather than waiting can call `io.checkCancel()`.

- **If the function returns `error.Canceled` and the context has ended**, Go gets `ctx.Err()`, such as `context.Canceled`. If the context has not ended, it gets `ErrCanceled`. Other errors and results do not change, even if the context ended during the call.
- **If the context has already ended**, Go does not call functions that can return `error.Canceled`. It calls others, which are canceled as soon as they can be.

These work:

- `std.Io.Mutex`, `Condition`, `Event`, and others that use `futexWait` and `futexWake`. Calls from any goroutines can share them, but each library can only wake its own.
- `sleep`, timeouts and clocks. If a timeout uses the `boot` clock, or is a deadline on the `real` one, zigo looks at that clock at least once a second, as Go's timers do not count time when the system is suspended, or notice when someone sets the time. The `cpu_thread` clock is not available.
- `async`, `concurrent` and `Group`, which start [Zig tasks](#zig-tasks).

Others, such as those for files, networks and random numbers, fail with `error.OperationUnsupported` if they can. Most cannot, so they panic, with the function's name. Any other error could be mistaken for a real one, such as `error.FileNotFound`.

There are some limits:

- **A function must not keep its `std.Io`.** Using it after the call, or in another one, panics.
- **After waiting, code can be on another thread.** So it must not wait while it holds a lock that belongs to the thread, such as a C mutex, or expect C's `errno` to be the same on macOS. Threadlocal variables do keep their values.
- **On Linux amd64, a library cannot have both these functions and threadlocal variables**, such as those of `std.heap.smp_allocator`. zigo would have to change the thread pointer, which Go uses, whenever one waits. It says so when it builds the library, and `-platforms` can leave out that platform.
- **They always take the regular path**, even with `-fast`.

On an M4 Max, with macOS:

| | Time |
| --- | --- |
| A regular call | 17 ns |
| The same, with a `std.Io` | 21 ns |
| The same, with a context that can end, which it checks once | 192 ns |
| Each `checkCancel` after the first | 1.1 ns |
| Returning to Go and continuing, to wake something | 26 ns |
| Locking and unlocking a `std.Io.Mutex` that nothing else is using | 1.4 ns |

Using a `std.Io`, including for tasks, adds about 22 KB to a library's Linux images, and about 20 KB to its macOS ones, mostly for `std.Io`'s table of about 100 functions and the messages for those that are not supported. Only libraries that use it have this, and 23 KB more source in their copy of the runtime.

[examples/io](examples/io) shows the basics, and [tests/io](tests/io) tests all of these, except for tasks.

### Zig tasks

Functions that have a `std.Io` can run others at the same time, with Zig's own API. Each task is a goroutine, with its own Zig stack, so Go schedules it like any other:

```zig
pub fn hashAll(io: std.Io, files: []const []const u8, hashes: []u64) !void {
    var group: std.Io.Group = .init;
    defer group.cancel(io);
    for (files, hashes) |file, *hash| group.async(io, hashFile, .{ io, file, hash });
    try group.await(io);
}
```

They can use several processors, and do not hold a thread while they wait. Tasks that are in system calls hold one, as goroutines do, but not up others or the garbage collector.

- **`concurrent`** always starts a task. If there is no memory for its stack, it returns `error.ConcurrencyUnavailable`.
- **`async`** can also run the function before it returns. It does that if the call already has one fewer tasks than `GOMAXPROCS`, including those that wait, or there is no memory for a stack. With its caller, that makes up to `GOMAXPROCS` functions run at once, for each call. So to use a limited number of workers, start that many with `async`. They must not need each other to start.

**What tasks share must be safe to use at the same time**, even if they are started with `async`. Functions with a `std.Io` and an allocator can give their tasks that allocator. Each task starts with its own copies of threadlocal variables, with their initial values, and has a stack of the same size as calls do.

Cancelation is as `std.Io` says. The context only cancels the call itself. If that is awaiting tasks, they are canceled, and it still waits for them. Otherwise, it can cancel them when it is canceled, such as with `defer group.cancel(io)`. If it cleans up with tasks while `swapCancelProtection` blocks cancelation, they are not canceled, but it is afterwards. Tasks that work rather than wait can call `io.checkCancel()`.

All of a call's tasks end before it returns:

- **If a function does not await or cancel all of its tasks**, zigo cancels them and waits for them, and then the call panics. That is even if they have already ended, so that it does not depend on when they do. If one does not stop when it is canceled, the call does not return.
- **If a task panics**, or the function does, the call panics with the first one's message and stack, after the other tasks stop. Those that are waiting stop right away, and others do when they next wait, or end. As for other panics, this does not run their `defer` statements, so what they locked can stay locked.

Futures, groups and the `std.Io` itself only work in their own call.

On an M4 Max, with macOS:

| | Time |
| --- | --- |
| Starting a task and awaiting it | 0.58 µs (0.21 µs for a goroutine) |
| Starting one in a group | 0.49 µs |
| Work that takes 14.3 ms, in 8 tasks | 2.1 ms |
| Allocating and freeing, in each of 8 tasks at once | 2.4 ns (1.6 ns in a function without a `std.Io`) |
| `checkCancel`, in each of 8 tasks at once | 1.3 ns |

Each task that is waiting uses about 25 KB of memory there, mostly for its stack. Functions with a `std.Io` that start no tasks cost about the same as without this, but their libraries have its code: zigo cannot tell whether a library starts any, as that is through `std.Io`'s table of functions.

[tests/tasks](tests/tasks) tests all of these.

### Exported functions

These have the types that C's calling convention allows.

| Zig | Go |
| --- | --- |
| `u8` … `u64`, `i8` … `i64` | `uint8` … `uint64`, `int8` … `int64` |
| `usize`, `isize` | `uint`, `int` |
| `bool` | `bool` |
| `enum(u8)` and other sized enums | The matching integer, signed if any value is negative |
| `*T`, `[*]T`, `?*T` for integer, bool or float `T` | `*T` |
| Other pointers, such as `*anyopaque` | `unsafe.Pointer` |
| C typedefs of any of these, such as `int64_t` | The same as the type itself |
| `zigo.String` | `string` or `[]byte`, as for a `pub fn`'s `[]const u8`. Zig must not write to it. |
| `zigo.Slice(T)`, `zigo.Bytes` | `[]T`, `[]byte` |
| `f32`, `f64` | `float32`, `float64` |
| `extern struct` by value | A generated struct with the same fields. Pointers in it are `unsafe.Pointer`, and can point to Go memory. |
| `packed struct(u16)`, and other structs of one integer | The integer |
| `extern union` by value | A generated type, with a method for each member that returns a pointer to it, such as `*v.Active() = Coordinate{X: 1}` |

Results can be any of these except `zigo.String` and `zigo.Slice`. Pointer results are returned as `uintptr`, since they point into Zig memory. Functions can have any number of parameters.

zigo skips functions it cannot call correctly, and lists them with the reason at the top of `zigo.go`. These have:

- **A large struct or union as an `export fn`'s result.** A `pub fn` can return them. From an `export fn`, these are returned in memory, and Zig's debug info says that such functions return nothing, so zigo does not know the type. It finds these functions by their machine code. Return the value through a pointer parameter instead. C functions can return them.
- **A struct with bit-fields, its own alignment, SIMD vectors, or fields packed closer together than usual.** Pass a pointer to it.
- **A union with pointers**, which Go's garbage collector would not see.
- **A layout that depends on the platform.** Optimized builds do not always have the debug info to check this.
- **On macOS arm64, a Zig `packed struct` of less than 64 bits that could be passed on the stack**, because there are many parameters. There, other structs of one integer are passed differently, and one whose field is called `bits` looks the same in Zig's debug info.
- **A `va_list`**, which Go cannot make, or a 16, 80 or 128-bit float.

Calls with floats, with structs, or that need more than 6 registers go through an adapter. This is a small function zigo generates and compiles, which takes the values in a way zigo can pass, and makes the real call. So a compiler applies each platform's rules for passing values, rather than zigo. Functions compiled by Zig have adapters in Zig, and others in C, because the two do not always agree. For example, on arm64, Zig 0.17 passes `struct { a: [2][2]f32 }` differently from what C's rules say. If a call only needs an adapter for its floats, they are in registers. Otherwise, its parameters and result are in a block on the goroutine's stack, so it allocates nothing. If a struct in it has pointers, or the function has a `std.Io`, the block is on the heap. On an M4 Max, a fast call with a float took 8 ns, and one with a small struct 10 ns. [tests/byvalue](tests/byvalue) tests these with C and Zig.

zigo reads signatures from a Debug build of the library, because debug info from optimized code can leave out parameters. The images themselves are built with `-O`.

Zig must not keep a pointer to Go memory after the call returns. zigo keeps arguments alive and in place for the duration of the call, and moves any buffer that would live on a goroutine stack to the heap, because goroutine stacks can move. They cannot during a call without a `std.Io`, but a result can point into what the call was given, which must not move until Go has copied the result. What only zigo uses, such as the memory for a result, stays on the stack.

### Skipped functions

`go generate` prints each function that zigo skips, and `zigo.go` lists them. The reason says what to do instead. The most common:

| Reason | What to do |
| --- | --- |
| It is generic, or `inline` | Add a `pub fn` with concrete types that calls it |
| An integer of more than 64 bits, or a float other than `f32` and `f64` | Use one that Go has |
| A pointer in a struct, slice or result | Take it as a parameter of its own, or use a slice or an index |
| A tagged or packed union | Use an `extern union`, or a pointer to it |
| `@Vector`, or an array of no elements | Use an array, or leave it out |
| `[:0]const u8`, or another slice with a sentinel | Take a slice without one, and copy it in Zig, with `std.posix.toPosixPath` or `allocator.dupeSentinel` |
| A slice with `align` | Take one without, and copy it to aligned memory in Zig if it must be |
| `std.Io` or an allocator in a struct | Take it as a parameter of its own |
| What it allocates could outlast the call | Use an allocator of its own for what must last, such as `std.heap.smp_allocator` |
| More than 12 parameters, with those that zigo adds | Pass some of them in a struct |
| Different parameters on different platforms | Use types of the same size everywhere, such as `u32` rather than `c_long`, or `-platforms` |
| A struct or union by value that C passes in a way that zigo cannot | Pass a pointer to it |

If the reason says that zigo's debug info is not what it expects, that is a bug in zigo. Please report it.

## Streams and bulk input

A call from Go costs 6–20 ns, which adds up when there is one or more for each row. Instead, zigo can make the loop over the rows run in Zig, and pass many rows in each call. A library asks for this in its Zig code. There is no flag, and libraries that do not use it generate the same code as before.

**`zigo.stream` makes a Go iterator from a Zig one**, which is any type whose `next` function returns `?Row` or `!?Row`:

```zig
const User = struct { id: i64, name: []const u8, active: bool };

const Users = struct {
    // ...
    pub fn next(self: *Users) !?User {
        // ...
    }
};

comptime {
    zigo.stream("users", Users, .{});
}
```

zigo generates a Go struct, `User`, and this function. `context` is the `*Users`, which a function of your own can make, as [examples/streams](examples/streams) does:

```go
func Users(context unsafe.Pointer) iter.Seq2[User, error]
```

It is an `iter.Seq[User]` if `next` cannot fail. An error ends the rows, after the ones before it. It is an `Error`, which is its name in Zig, so `errors.Is(err, lib.Error("OutOfMemory"))` finds it. Its errors have [constants](#functions) too, such as `lib.ErrOutOfMemory`.

**`zigo.forEach` does the opposite**: it makes a Go function that calls a Zig one for each row of a Go iterator. The Zig function's parameters are a pointer and a row, and it returns `void` or `!void`:

```zig
comptime {
    zigo.forEach("add_users", Users.add, .{}); // fn add(self: *Users, user: User) !void
}
```

```go
n, err := lib.AddUsers(users, slices.Values(list))
```

It stops at the first row that fails. `n` is how many succeeded, so it is also that row's index. If the Zig function cannot fail, the Go one returns nothing.

Rows are structs of integers of 8, 16, 32 or 64 bits, `bool`, `f32`, `f64`, enums with such an integer type, and `[]const u8`, which is a Go `string`. Streams' rows can also have `[]u8` and `[:0]const u8`. Anything else is a compile error that says which field. Zig checks that an enum's value from Go is one it has, and panics if not.

Some things differ from a call for each row:

- **Streams read ahead.** A batch has up to 64 rows. The first has one, and they grow while they are quick, so slow rows still arrive soon after Zig returns them. `.{ .max_rows = 1 }` never reads ahead. Use it if `next` can wait for something, such as input, or if what it does must happen in step with Go's loop.
- **After a loop stops early, continue with the same iterator.** Another loop over it starts at the next row. Another call to `Users` makes a new iterator, which misses any rows the first had read ahead.
- **Bulk input waits for more rows.** Zig gets them 64 at a time, or sooner once they have 64 KiB of text, and at the end. So Go can have produced rows after one that fails, which are not used. If the Go iterator panics, those that Zig has not had are dropped. `.{ .max_rows = 1 }` passes each on its own.
- **A panic in `next` can lose rows** that came before it in the same batch. After one, using the iterator again panics too.
- **Text is safe to keep.** A stream copies it once, when `next` returns the row, or before any of your Go code runs again, so it only needs to stay valid until then. A batch's strings share one block of memory, usually up to 64 KiB, which stays as long as any of them does. To keep only a few, use `strings.Clone`. Bulk input copies nothing: Zig reads Go's strings, and must not keep them after it returns.
- **Batches always take the regular path**, whatever `-mode` and `-fast` say, since they can take a while.

Time per row on Linux arm64, for rows without text:

| | Batches | `max_rows = 1` |
| --- | --- | --- |
| `zigo.stream`, 1,000 rows | 4.3 ns | 31 ns |
| `zigo.forEach`, 1,000 rows | 3.4 ns | 29 ns |

A stream of only one row takes about 250 ns, most of it to make the iterator and find that there are no more rows. For that, use an ordinary function.

### Adding to an existing library

A project with a `build.zig` cannot import `zigo`. Instead, `-add` compiles a Zig file with zigo's module, and links it with the project's library. The file can declare the library's C functions as `extern fn`, and use them in streams. Its own `pub fn`s and `export fn`s become Go functions too, whatever `-export` says. This needs no changes to the project, and works for C libraries:

```go
//go:generate go run github.com/sprisa/zigo -export ghostty_ -trim ghostty_ -add cells.zig .
```

[examples/ghostty/cells.zig](examples/ghostty/cells.zig) uses this to read a terminal's cells. For each one, its text and colors take four calls to libghostty-vt. Reading an 80 by 24 screen takes 188 µs with those calls from Go, and 27 µs with a stream.

A panic in the added file becomes a Go panic, but without the Zig functions on the stack.

## Rules for the Zig library

Go runs Zig code inside its own process and threads, so the library has to fit in:

- **[libc](#libc) works, within limits.** On Linux, zigo links it only if the library needs it, and reports any function that nothing provides. On macOS, it is the system's.
- **No threads.** Get parallelism by calling Zig from several goroutines. libc's `pthread_create` fails with `ENOSYS`.
- **`threadlocal` variables last for one call.** Each call starts with their initial values, so they work for per-thread caches and hints, such as `std.heap.smp_allocator`'s, but not for state that must outlast a call.
- **No callbacks into Go.** Use batch or iterator-style APIs: Zig fills a buffer and returns, and Go calls again to continue. For many rows, [streams](#streams-and-bulk-input) do that for you.
- **Global variables work.** Zig may be running on several goroutines at once, so protect shared globals with atomics or `std.Thread.Mutex`, as in any threaded program.
- **Vtables work.** `std.mem.Allocator`, `std.Io.Writer`, `std.fmt` and other code that stores function pointers in data are fine.

zigo installs its own panic handler and `std_options` in the root module it builds, so library code needs nothing special. Import `zigo` only for [streams](#streams-and-bulk-input), and for `zigo.String` and `zigo.Slice`, which are for `export fn`s.

## macOS

zigo supports macOS 13 and later, on Apple silicon and Intel. Most libraries need no changes. Some things differ from Linux:

- **The system's libSystem is libc.** Every macOS program uses it, even without cgo, so binaries are not fully static. zigo finds the functions that a library uses when it loads it. If that version of macOS does not have one, the first call panics with its name. Libraries cannot use other system libraries or frameworks.
- **Libraries must use libSystem for system calls.** Zig compiles code that uses `std.os.linux` for macOS without an error, but its system calls would be different ones there. zigo reports an error if a library makes system calls itself. Use `std.c`, C functions, or other parts of `std`.
- **Programs with the hardened runtime**, which Apple requires to notarize them, need the entitlement `com.apple.security.cs.allow-unsigned-executable-memory`. zigo loads code into memory, which is not signed. Without it, on Apple silicon, macOS kills the program at its first call. The program cannot catch this or print an error: the crash report says `Code Signature Invalid`. `com.apple.security.cs.allow-jit` is not enough. Programs that `go build` makes do not use the hardened runtime. This has not been tested on Intel Macs.
- **C code's environment is the one the program started with.** Without cgo, `os.Setenv` does not change it.
- **Nothing can start threads**, as on Linux. That includes `pthread_create`, but zigo does not check for other ways, such as Grand Central Dispatch. Code must not use them.
- **Overflowing a Zig stack crashes with `SIGBUS`**, rather than `SIGSEGV`.

If a library does not support macOS, use `-platforms linux`. On macOS, its package still compiles, and `zigoLib.Available()` returns false.

## libc

This section is about libc on Linux. On macOS, libSystem is libc. There, zigo also turns `abort`, `exit` and failed `assert`s into Go panics, makes `pthread_create` fail, and stops if C code uses the functions that would break Go's runtime.

After compiling a library, zigo checks whether it uses functions that nothing in it provides. If so, zigo links the parts it needs of musl, a libc whose source comes with Zig. The program is still one static binary, and building it still needs only Go. [sqlite](sqlite) uses libc for 66 functions, and libghostty-vt, with SIMD off, for none.

libc normally keeps each thread's data, such as `errno`, where the CPU's thread pointer says, but that register belongs to Go's runtime. zigo changes the one function per architecture musl reads it with to find the data from the stack pointer instead, at the end of the Zig stack. So each call has its own `errno`, and calls cost the same as without libc. If a Zig update changes that function, zigo stops with an error. After linking, it also decodes the library's machine code, and stops if anything that should not use the thread pointer does.

Some things differ from a normal program:

- **Functions that would end or signal the process become Go panics**: `abort`, `exit`, `_exit`, `raise` and failed `assert`s. The call is abandoned where it was, so a mutex it held stays locked.
- **Some functions are build errors**, because they would break Go's runtime: starting processes (`fork`, `system`, `posix_spawn`), changing signal handling (`sigaction`, `sigprocmask`), changing users (`setuid`), and acting on threads (`pthread_exit`, `pthread_kill`). Use Go for these. zigo checks for calls to libc functions by name, not for system calls the library makes itself.
- **Data kept per thread does not reliably last between calls**, since each can run on a different stack. That includes `errno` and `pthread_setspecific` values. Destructors for those never run.
- **A mutex must be unlocked by the call that locked it.**
- **Constructors run before the first call.** Destructors and `atexit` functions never run, and output left in a `FILE`'s buffer when the program exits is lost, so use `fflush`.
- **The environment is a copy** of Go's from the first call. Later changes in Go do not reach C, or the other way around.
- **`malloc` is zigo's own**, in [zig/libc/malloc.zig](zig/libc/malloc.zig). It scales across cores, and keeps freed blocks of up to 8 MiB for reuse: at most 32 MiB of large ones, plus 2 MiB for each CPU. Small blocks are never returned to the kernel.
- Each library has its own libc, so memory one library allocates must be freed by the same library.

Building musl takes about 8 seconds per platform, once for each Zig version and `-stack` size. [tests/libc](tests/libc) tests the main parts of this.

musl is under the MIT license, whose notice programs that include it must carry.

## Memory functions

On Linux, Zig 0.17's `memcmp`, `bcmp`, `strlen`, `memchr`, `strcspn` and `strspn` work a byte at a time, and its `strcspn` first measures the whole string, so searching a long string for each match takes quadratic time. zigo links its own versions instead, from [zig/memory.zig](zig/memory.zig), into every Linux library that uses them, with or without libc. On macOS, libraries use libSystem's, which are already fast. They compare or search up to 16 bytes at a time, with instructions every amd64 and arm64 CPU has. If your library defines one of these functions itself, its own version is used.

## Panics

A Zig panic becomes a Go panic, which you can recover. Its value is a pointer to the package's own `Panic` type, with the message and the Zig functions on the stack:

```
panic: zig: index out of bounds: index 5, len 3

	zig stack:
	basic.lookup
		basic.zig:91

goroutine 1 [running]:
github.com/sprisa/zigo/tests/basic/__zigo__/zig.(*Library).call(0x18bc98, 0x11c74, 0x5, 0x0, 0x0, 0x0, 0x0, 0x0)
	/src/tests/basic/__zigo__/zig/call_native.go:42 +0x164
github.com/sprisa/zigo/tests/basic/__zigo__/zig.(*Library).Call1(...)
	/src/tests/basic/__zigo__/zig/call.go:13
github.com/sprisa/zigo/tests/basic.Lookup(...)
	/src/tests/basic/zigo.go:73
main.main()
	/src/main.go:5 +0x44
```

To find a panic from any zigo library, without importing it, look for the method they all have:

```go
defer func() {
	err, _ := recover().(error)
	var p interface{ error; ZigoPanic() string }
	if errors.As(err, &p) {
		log.Print(p.ZigoPanic()) // index out of bounds: index 5, len 3
	}
}()
```

The panicking Zig call is abandoned. Memory and globals stay valid, but anything the call held, such as an open file, is not released. Functions the compiler inlined appear as the function they were inlined into.

Crashes are reported too. A segfault inside Zig, including a stack overflow against the guard page below each Zig stack, gets Go's normal crash report with every goroutine's stack.

## How it works

The usual ways to call native code from Go all fall short of a single static binary without cgo:

- **cgo** needs a C toolchain for every target, and the system linker.
- **purego** loads a shared library at run time. On Linux that needs libc, so the binary is no longer static.
- **Translating to Go**, as `modernc.org/sqlite` does with C, cannot handle Zig's generated C well, and the result is several times slower.

zigo splits the job into two parts.

**Building, with Zig.** zigo compiles the library for each platform and links it with Zig's bundled linker into a position-independent executable that needs no interpreter. Linking resolves every address except the absolute pointers stored in data, such as vtables, which the linker lists for later. zigo packs the memory image, that list, and tables of function names and source lines into one file, and generates the Go code that uses it, including a copy of the runtime.

For macOS, Zig's own linker makes a Mach-O dynamic library, and zigo turns it into the same kind of image. Its pointers to libSystem become another table in the file. Its debug info is in the object files it was linked from, so zigo works out where the linker moved each function.

**Running, with Go's runtime.** On the first call, zigo maps memory, copies the image in, adds the load address to each absolute pointer, and makes the code executable, the way a dynamic loader would. On macOS, it also sets the pointers to libSystem, which it finds with `dlsym`. Each call then:

1. Takes a Zig stack, of 1 MiB unless `-stack` says otherwise, from a pool, which keeps a spare one for each processor so that parallel calls do not contend. The stacks are mapped outside Go's heap, with a guard region below each. Each is in a slot aligned to its size, 2 MiB for a 1 MiB stack, so code running on a stack can find its end from the stack pointer.
2. Calls `runtime.entersyscall`, the hook Go uses around its own system calls, so the scheduler and garbage collector carry on while Zig runs.
3. Runs a short assembly routine, the call routine. It writes a panic record at the top of the Zig stack, switches to that stack, puts the arguments where Zig expects them, and calls the function.
4. Calls `runtime.exitsyscall` and returns the result.

On a panic, zigo's handler finds the panic record from the stack pointer, saves the message and the return addresses it finds by following frame pointers, restores Go's registers and jumps back into the call routine, which returns to Go with a panic flag set. Go then panics with the decoded message and stack.

Signals are not blocked during calls. Go's signal handler needs to find the current goroutine: on amd64 it reads the per-thread data the FS register points to, which Zig code without `threadlocal` variables never touches, and on arm64 it reads register x28, which zigo builds Zig never to use. On macOS, the handler always finds the goroutine through the thread pointer, so libSystem can use x28. After a panic, zigo restores it.

**CPU features.** On Linux, Zig's standard library reads the page size, CPU features and the vDSO through `getauxval`, which libc would provide. zigo provides it from the Go process's own values, so code that picks an implementation by CPU feature sees the real ones, and clocks are read through the vDSO without a system call. Values that point into the Go binary, such as its program headers, are left out.

**Thread-locals.** On Linux, a library with `threadlocal` variables needs the thread pointer, the register (FS on amd64, TPIDR_EL0 on arm64) through which each thread finds its own copy of them, and which Go's runtime also uses. For each call, zigo sets up a fresh block with the variables' initial values at the top of the Zig stack, and the call routine points the thread pointer at it, restoring Go's afterwards, panic or not. Go's signal handler reads the thread pointer on amd64, and on arm64 in programs that use cgo, so there zigo blocks signals during the call, which costs two system calls. On macOS, code finds these variables by calling a function, so zigo provides one that finds the block from the stack pointer. Calls leave the thread pointer and signals alone, so thread-locals only add about 2 ns to a call.

## Performance

Measured on Linux arm64 (Docker on Apple silicon), calling a function that adds two integers:

| | Per call | Allocations |
| --- | --- | --- |
| Plain Go function | 0.9 ns | 0 |
| cgo | 15 ns | 0 |
| zigo | 19 ns | 0 |

Calling a function that adds two integers through the [fast path](#fast-calls) takes 6.1 ns.

Writing a line of terminal output to libghostty-vt, built the same way (ReleaseSafe, SIMD off):

| | Per write |
| --- | --- |
| go-libghostty, through cgo | 374–421 ns |
| examples/ghostty, through zigo | 362 ns, using the fast path |

### Making calls faster

- **Do more in each call.** Even a fast call takes several nanoseconds, so for small pieces of work, it can take longer than the work. [Streams and bulk input](#streams-and-bulk-input) do this for rows.
- **Return results directly.** A result without strings, slices or pointers needs no allocation, whether or not the function can also return an error. Returning a struct from a fast call takes about 9 ns, and it stays as fast on each goroutine when several call it at once. Strings and slices are copied to Go's memory, which allocates. Calls with a `std.Io` need one more allocation for a result.
- **Split long work into short fast calls, if it can be.** During a regular call that takes more than about 20 µs, Go can give the goroutine's processor to another, and getting one back takes a few microseconds. [examples/xxh64](examples/xxh64) hashes 32 KiB in each fast call, which was faster than one regular call for 1 MiB, and does not hold up the garbage collector.

### SIMD

Zig's vectors (`@Vector`, `std.simd`) compile to NEON, SSE and AVX instructions in the image like any other code. zigo builds for each architecture's baseline CPU, which includes NEON on arm64 but only SSE2 on amd64.

libghostty-vt's `simd` option is a different matter: it adds the C++ libraries simdutf and Highway. The example leaves it off. zigo can now link the libc they need, but has not been tried with C++.

### Build cost

zigo reports each build's time and peak memory, and `-stats` writes them per step as JSON. `TestExamplesUpToDate` fails if building an example, or a library for the tests, takes more memory than its budget, and on GitHub Actions adds each one's build time and peak memory to the job summary.

| Library | Cold | Warm |
| --- | --- | --- |
| tests/basic | 15 s, 431 MiB (builds compiler-rt once) | 0.7 s |
| tests/libc | 16 s, 347 MiB (builds libc once, with compiler-rt already built) | 0.8 s |
| examples/ghostty | 188 s, 1.6 GiB on Linux (downloads and builds Ghostty five times) | 3.5 s |
| tests/portable | 15 s, 345 MiB (builds libc once for its larger stacks, with compiler-rt already built) | 0.6 s |
| tests/byvalue | 17 s, 399 MiB on macOS; 66 s, 1.7 GiB on Linux | 1.5 s |
| examples/modules | 60 s, 1.7 GiB on Linux (46 s of it for Zig to compile its build system, once) | 0.9 s on macOS |
| [sqlite](sqlite) | 70 s, 1 GiB on macOS (builds SQLite five times) | 1.3 s |

Zig's cache does most of the work on later runs. zigo keeps compiler-rt, libc, its own Zig sources and the program that reads modules from `build.zig` in its directory under the user cache directory, so Zig can reuse them. Zig's cache for code that zigo compiles itself is there too, unless `ZIG_LOCAL_CACHE_DIR` says otherwise.

Memory use is close to cgo's. Zig's stacks are not part of Go's heap, so they don't affect when the garbage collector runs. During a 5-second Zig call, the longest garbage collection pause measured was under 50 ms.

## Caveats

- zigo's runtime links to Go runtime internals: `runtime.entersyscall`, `runtime.exitsyscall`, `runtime.procPin`, `runtime.procUnpin`, on Linux `runtime.getAuxv`, and on Linux arm64, for libraries with thread-locals, `runtime.iscgo`. They are not a public API, but widely used packages such as gvisor and purego depend on them, and the Go team has promised not to change them ([go.dev/issue/67401](https://go.dev/issue/67401)). A future Go release could still need a zigo update, and libraries generated again with it.
- The call routines are hand-written assembly, one per architecture.
- Tested with Zig 0.17.1 and Go 1.26–1.27.

## Examples

Each example is a Go package with a Zig library. The first four have `Example` functions, which `go doc` shows, and which their tests check.

| Example | What it shows |
| --- | --- |
| [hello](examples/hello) | Zig functions that Go calls as its own, with strings, errors and an allocator. Start here. |
| [values](examples/values) | Zig's structs, enums, slices and optional values, as Go's |
| [io](examples/io) | Functions that take a `std.Io`, which Go cancels with a context, and Zig's tasks, which run on goroutines |
| [streams](examples/streams) | A log parser that Go reads as a stream, many entries in each call |
| [words](examples/words) | Private functions and types, which the package's own Go code wraps |
| [shared](examples/shared) | Two libraries generated together, which share one runtime |
| [modules](examples/modules) | A library that imports modules from its `build.zig`, and a panic in one |
| [xxh64](examples/xxh64) | XXH64 in Zig, with the API of [cespare/xxhash](https://github.com/cespare/xxhash), which uses Go assembly, and which its [bench](examples/xxh64/bench) module compares it with. On an Apple M4 Max, `Sum64` takes about the same time for 16 KiB or more, and up to 5% longer for 4 KiB. Each call costs more, so smaller data takes longer: 44 ns instead of 38 ns for 1 KiB, and 8.6 ns instead of 2.0 ns for 4 bytes. Small `Digest` hashes make several calls, so they take up to about four times as long. While another goroutine hashes 256 MiB, a garbage collection takes 0.15 ms instead of 47 ms on macOS, and 2–3 ms instead of 49–57 ms on Linux in Docker, as hashing is split into short calls. |
| [ghostty](examples/ghostty) | libghostty-vt, an existing Zig project built with its own `build.zig`, with all 209 of its C API functions, and a stream of a screen's cells from an added Zig file. [readme/main.go](examples/ghostty/readme/main.go) is go-libghostty's README example with only the import changed, and a test builds it with `CGO_ENABLED=0`, checks the binary is static, and runs it. |

The libraries in [tests](tests) are for zigo's own tests, of cases such as every type that an `export fn` can have, panics, threadlocal variables, libc, calls by value, and the analysis that picks fast calls.

## Development

```sh
go generate ./examples/... ./tests/...   # needs Zig
go test -timeout 30m ./...                # also regenerates every library and checks it is up to date

(cd sqlite/lib && go generate) && (cd sqlite && go test ./...)   # SQLite, a module of its own
```

The libraries in [tests](tests) have the tests that call Zig and check the results, the Go runtime's behavior during calls, and panics. `TestExamplesUpToDate` regenerates every example and test library, and SQLite, the way its `go:generate` line does and compares the output with the committed files, so a change to the generator shows up as a diff. The CI workflow in [.github/workflows](.github/workflows) is turned off for now, so the tests run by hand on the platforms in [Platforms](#platforms).

The tests that call Zig skip on unsupported platforms. They run on macOS and Linux. On macOS, run the Linux ones in a container, and those for Intel Macs with Rosetta:

```sh
docker run --rm -v "$PWD":/src -w /src golang:1.27 go test ./...
GOARCH=amd64 CGO_ENABLED=0 go test ./examples/... ./tests/...
```

## License

[Mozilla Public License 2.0](LICENSE)
