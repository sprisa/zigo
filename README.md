# zigo

Call Zig from Go without cgo.

zigo builds a Zig library into a small memory image, generates Go functions for its `export fn`s, and loads the image when your program first calls it. Your program stays a single static binary built with `CGO_ENABLED=0`, and building it needs only Go: the generated files are committed.

```zig
// walk.zig
const zigo = @import("zigo");

export fn count_byte(s: zigo.String, byte: u8) usize {
    var n: usize = 0;
    for (s.slice()) |c| n += @intFromBool(c == byte);
    return n;
}
```

```go
//go:generate go run github.com/sprisa/zigo/cmd/zigo walk.zig

n := CountByte("banana", 'a') // 3
```

**Status:** experimental. Linux on amd64 and arm64 only. On other platforms the generated code compiles, and calls panic with `zigo.ErrUnsupported`.

## Requirements

- Go 1.26 or newer.
- Zig 0.17 to generate. Building the Go package afterwards needs only Go.

## Usage

Put the Zig source in a Go package directory, then add a `go:generate` line to one of the package's Go files:

```go
//go:generate go run github.com/sprisa/zigo/cmd/zigo walk.zig
```

`go generate` writes these files. Commit them all:

| File | Contents |
| --- | --- |
| `zigo.go` | A Go function for each `export fn` |
| `zigo_linux_<arch>.go` | The image's layout and the exported functions' offsets |
| `zigo_linux_<arch>.img` | The image's contents |
| `zigo_other.go` | Stubs for platforms zigo does not support yet |

Flags:

| Flag | Default | Meaning |
| --- | --- | --- |
| `-o` | `.` | Output Go package directory |
| `-pkg` | `$GOPACKAGE` | Go package name |
| `-O` | `ReleaseSafe` | Zig optimize mode. `ReleaseSafe` keeps bounds and overflow checks, which become Go panics. |
| `-trim` | | Prefix to remove from Zig names, so `-trim ct_` turns `ct_walk` into `Walk` |

Each package holds one zigo library. `zigoLib.Available()` reports whether the current platform supports it.

## Types

Exported functions take up to six registers' worth of arguments. `zigo.String` and `zigo.Slice` take two each.

| Zig | Go |
| --- | --- |
| `u8` … `u64`, `i8` … `i64` | `uint8` … `uint64`, `int8` … `int64` |
| `usize`, `isize` | `uint`, `int` |
| `bool` | `bool` |
| `enum(u8)` and other sized enums | The matching unsigned integer |
| `*T`, `[*]T`, `?*T` for integer, bool or float `T` | `*T` |
| Other pointers, such as `*anyopaque` | `unsafe.Pointer` |
| `zigo.String` | `string`. Zig must not write to it. |
| `zigo.Slice(T)`, `zigo.Bytes` | `[]T`, `[]byte` |

Results can be integers, bools, enums or pointers. Pointer results are returned as `uintptr`, since they point into Zig memory. Floats and structs passed by value are not supported yet. Pass them through a pointer instead.

Zig must not keep a pointer to Go memory after the call returns. zigo keeps arguments alive and in place for the duration of the call, and moves any buffer that would live on a goroutine stack to the heap, because goroutine stacks can move.

## Rules for the Zig library

Go runs Zig code inside its own process and threads, so the library has to fit in:

- **No libc.** Use `std.posix` or `std.os.linux` for system calls. zigo reports any function the library calls that nothing provides.
- **No threads, no `threadlocal`.** Get parallelism by calling Zig from several goroutines. Go's runtime owns each thread's thread pointer.
- **No callbacks into Go.** Use batch or iterator-style APIs: Zig fills a buffer and returns, and Go calls again to continue. Calls cost about as much as cgo calls, so calling often is fine.
- **Global variables work.** Zig may be running on several goroutines at once, so protect shared globals with atomics or `std.Thread.Mutex`, as in any threaded program.
- **Vtables work.** `std.mem.Allocator`, `std.Io.Writer`, `std.fmt` and other code that stores function pointers in data are fine.

zigo installs its own panic handler and `std_options` in the root module it builds, so library code needs nothing special. Import `zigo` only for `zigo.String` and `zigo.Slice`.

## Panics

A Zig panic becomes a Go panic carrying a `*zigo.ZigPanic`, which you can recover:

```
panic: zig: index out of bounds: index 5, len 3

	zig stack:
	basic.lookup
		basic.zig:84

goroutine 1 [running]:
github.com/sprisa/zigo.(*Library).Call(0x187308, 0x11c4c, 0x5, 0x0, 0x0, 0x0, 0x0, 0x0)
	/src/call_linux.go:40 +0x104
github.com/sprisa/zigo/examples/basic.Lookup(...)
	/src/examples/basic/zigo.go:72
main.main()
	/src/main.go:5 +0x44
```

The panicking Zig call is abandoned. Memory and globals stay valid, but anything the call held, such as an open file, is not released. Functions the compiler inlined appear as the function they were inlined into.

Crashes are reported too. A segfault inside Zig, including a stack overflow against the guard page below each Zig stack, gets Go's normal crash report with every goroutine's stack.

## How it works

The usual ways to call native code from Go all fall short of a single static binary without cgo:

- **cgo** needs a C toolchain for every target, and the system linker.
- **purego** loads a shared library at run time. On Linux that needs libc, so the binary is no longer static.
- **Translating to Go**, as `modernc.org/sqlite` does with C, cannot handle Zig's generated C well, and the result is several times slower.

zigo splits the job into two parts.

**Building, with Zig.** zigo compiles the library for each platform and links it with Zig's bundled linker into a position-independent executable that needs no interpreter. Linking resolves every address except the absolute pointers stored in data, such as vtables, which the linker lists for later. zigo copies the memory image, that list, and tables of function names and source lines into the generated files.

**Running, with Go's runtime.** On the first call, zigo maps memory, copies the image in, adds the load address to each absolute pointer, and makes the code executable, the way a dynamic loader would. Each call then:

1. Takes a 1 MiB Zig stack from a pool. The stacks are mapped outside Go's heap, with a guard region below each.
2. Calls `runtime.entersyscall`, the hook Go uses around its own system calls, so the scheduler and garbage collector carry on while Zig runs.
3. Runs a short assembly routine, the call routine. It writes a panic record at the top of the Zig stack, switches to that stack, puts the arguments where Zig expects them, and calls the function.
4. Calls `runtime.exitsyscall` and returns the result.

On a panic, zigo's handler follows Zig's frame pointers up to the panic record, saves the message and return addresses there, restores Go's registers and jumps back into the call routine, which returns to Go with a panic flag set. Go then panics with the decoded message and stack.

Signals are not blocked during calls. Go's signal handler needs to find the current goroutine: on amd64 it reads thread-local storage, which Zig never touches, and on arm64 it reads register x28, which zigo builds Zig never to use.

## Performance

Measured on Linux arm64 (Docker on Apple silicon), calling a function that adds two integers:

| | Per call | Allocations |
| --- | --- | --- |
| Plain Go function | 0.9 ns | 0 |
| cgo | 17 ns | 0 |
| zigo | 19 ns | 0 |

Memory use is close to cgo's. Zig's stacks are not part of Go's heap, so they don't affect when the garbage collector runs. During a 5-second Zig call, the longest garbage collection pause measured was under 50 ms.

## Caveats

- zigo links to two Go runtime internals, `runtime.entersyscall` and `runtime.exitsyscall`. They are not a public API, but widely used packages such as gvisor depend on them, and the Go team has promised not to change them ([go.dev/issue/67401](https://go.dev/issue/67401)). A future Go release could still need a zigo update.
- The call routines are hand-written assembly, one per architecture.
- Tested with Zig 0.17.1 and Go 1.26–1.27.

## Development

```sh
go generate ./examples/...   # needs Zig
go test ./...                # regenerates the examples and checks they are up to date
```

The tests that call Zig skip on unsupported platforms. On macOS, run them in a Linux container:

```sh
docker run --rm -v "$PWD":/src -w /src golang:1.27 go test ./...
```

## License

[Mozilla Public License 2.0](LICENSE)
