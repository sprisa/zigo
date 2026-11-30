package main

import (
	"crypto/sha256"
	"debug/elf"
	"embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Some libraries need libc. zigo links them with musl, whose source comes
// with Zig, adapted to run inside a Go process.
//
// libc finds each thread's data, such as errno, through the thread pointer,
// which Go's runtime also uses. musl reads it in one function per
// architecture, __get_tp. zigo builds musl with one that finds the data from
// the stack pointer instead, at the end of the Zig stack's aligned slot (see
// zig/stack_native.go), so calls leave Go's thread pointer alone.
//
// zig/libc holds the rest: init.c replaces musl's startup, support.zig
// replaces functions that do not suit a Go process, and malloc.zig replaces
// Zig's malloc, which keeps a threadlocal variable.

//go:embed zig/libc/init.c zig/libc/support.zig zig/libc/malloc.zig
var libcSources embed.FS

// threadPointerPatch replaces how musl reads the thread pointer on one
// architecture.
type threadPointerPatch struct {
	old, new string
}

// The new code masks the stack pointer with the slot's size, then adds where
// the thread pointer points in the slot. zig/libc/init.c checks that musl's
// struct pthread fits there.
var threadPointerPatches = map[string]threadPointerPatch{
	"aarch64": {
		old: `__asm__ ("mrs %0,tpidr_el0" : "=r"(tp));
	return tp;`,
		new: `__asm__ ("mov %0,sp" : "=r"(tp));
	return (tp & -%#xUL) + %#xUL;`,
	},
	"x86_64": {
		old: `__asm__ ("mov %%fs:0,%0" : "=r" (tp) );
	return tp;`,
		new: `__asm__ ("mov %%rsp,%0" : "=r" (tp));
	return (tp & -%#xUL) + %#xUL;`,
	},
}

// patchThreadPointer patches musl's pthread_arch.h for an architecture. It
// fails if the file is not what zigo expects, as after a musl update.
func patchThreadPointer(zigArch, source string, l layout) (string, error) {
	p, ok := threadPointerPatches[zigArch]
	if !ok {
		return "", fmt.Errorf("zigo has no libc patch for %s", zigArch)
	}
	if strings.Count(source, p.old) != 1 {
		return "", errors.New("this Zig version's musl reads the thread pointer in a way zigo does not know how to patch; " +
			"zigo needs an update to link libc with it")
	}
	// Not fmt.Sprintf: the assembly in the code has % signs of its own.
	code := strings.Replace(p.new, "%#x", fmt.Sprintf("%#x", l.value("slotSize")), 1)
	code = strings.Replace(code, "%#x", fmt.Sprintf("%#x", l.value("libcThreadPointerAt")), 1)
	return strings.Replace(source, p.old, code, 1), nil
}

// libcInitName and threadInitName are init.c's entry points.
const (
	libcInitName   = "zigo_libc_init"
	threadInitName = "zigo_thread_init"
)

// libc returns the objects and libraries to link for libc on t, in order.
// Building them takes seconds, so zigo builds them once per platform and Zig
// version, and keeps them in cacheDir.
func libc(cacheDir string, t target, zig zigEnv, l layout) ([]string, error) {
	header := filepath.Join("libc", "musl", "arch", t.zigArch, "pthread_arch.h")
	original, err := os.ReadFile(filepath.Join(zig.libDir, header))
	if err != nil {
		return nil, fmt.Errorf("reading Zig's copy of musl: %w", err)
	}
	patched, err := patchThreadPointer(t.zigArch, string(original), l)
	if err != nil {
		return nil, err
	}

	names := []string{"init.o", "support.o", "libc.a", "libzigc.a"}
	sources := []string{"init.c", "support.zig", "malloc.zig"}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s\x00%s\x00", version, zig.version, t.zigArch, t.cpu, patched)
	contents := map[string][]byte{"layout.h": []byte(l.cSource()), "layout.zig": []byte(l.zigSource())}
	for _, name := range append([]string{"layout.h", "layout.zig"}, sources...) {
		if contents[name] == nil {
			if contents[name], err = libcSources.ReadFile("zig/libc/" + name); err != nil {
				return nil, err
			}
		}
		fmt.Fprintf(h, "%d\x00%s", len(contents[name]), contents[name])
	}
	dir := filepath.Join(cacheDir, fmt.Sprintf("libc-%s-%x", t.goarch, h.Sum(nil)[:8]))
	var inputs []string
	for _, name := range names {
		inputs = append(inputs, filepath.Join(dir, name))
	}
	if _, err := os.Stat(dir); err == nil {
		return inputs, nil
	}

	work, err := os.MkdirTemp(cacheDir, "libc-build-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	lib := filepath.Join(work, "lib")
	if err := overlay(zig.libDir, lib, header, []byte(patched)); err != nil {
		return nil, err
	}
	out := filepath.Join(work, "out")
	if err := os.Mkdir(out, 0o755); err != nil {
		return nil, err
	}
	for name, data := range contents {
		if err := os.WriteFile(filepath.Join(work, name), data, 0o644); err != nil {
			return nil, err
		}
	}

	// Zig builds libc for any program that links it, and leaves it in its
	// cache. A cache of our own holds only this build's.
	empty := filepath.Join(work, "main.c")
	if err := os.WriteFile(empty, []byte("int main(void) { return 0; }\n"), 0o644); err != nil {
		return nil, err
	}
	zigCache := filepath.Join(work, "cache")
	if err := run("", t.String()+" libc", "zig", "build-exe", empty, "-lc",
		"-target", t.zigTarget(true), "-mcpu="+t.cpu, "-OReleaseFast", "-fPIE", "-static",
		"--zig-lib-dir", lib, "--cache-dir", zigCache, "--global-cache-dir", zigCache,
		"-femit-bin="+filepath.Join(work, "main")); err != nil {
		return nil, err
	}
	for _, name := range []string{"libc.a", "libzigc.a"} {
		found, err := filepath.Glob(filepath.Join(zigCache, "o", "*", name))
		if err != nil {
			return nil, err
		}
		if len(found) != 1 {
			return nil, fmt.Errorf("%s: Zig built %d copies of %s, want 1; zigo needs an update to link libc with this Zig version",
				t.goarch, len(found), name)
		}
		if err := os.Rename(found[0], filepath.Join(out, name)); err != nil {
			return nil, err
		}
	}

	musl := filepath.Join(lib, "libc", "musl")
	if err := run("", t.String()+" libc init", "zig", "cc", "-c", filepath.Join(work, "init.c"),
		"-target", t.zigTarget(true), "-mcpu="+t.cpu,
		"-std=c99", "-D_XOPEN_SOURCE=700", "-O2", "-fPIC", "-ffunction-sections",
		"-fno-stack-protector", "-fno-sanitize=all",
		"-I"+filepath.Join(musl, "arch", t.zigArch), "-I"+filepath.Join(musl, "arch", "generic"),
		"-I"+filepath.Join(musl, "src", "include"), "-I"+filepath.Join(musl, "src", "internal"),
		"-o", filepath.Join(out, "init.o")); err != nil {
		return nil, err
	}
	args := append([]string{"build-obj"}, compileFlags(t, "ReleaseFast", false)...)
	args = append(args, "-Mroot="+filepath.Join(work, "support.zig"), "-femit-bin="+filepath.Join(out, "support.o"))
	if err := run("", t.String()+" libc support", "zig", args...); err != nil {
		return nil, err
	}

	if err := os.Rename(out, dir); err != nil {
		// Another zigo may have built it meanwhile.
		if _, statErr := os.Stat(dir); statErr != nil {
			return nil, err
		}
	}
	return inputs, nil
}

// overlay makes dst look like the directory src, with the file at the
// relative path file replaced. Everything else is a symbolic link.
func overlay(src, dst, file string, data []byte) error {
	if err := os.Mkdir(dst, 0o755); err != nil {
		return err
	}
	first, rest, nested := strings.Cut(filepath.ToSlash(file), "/")
	entries, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != first {
			if err := os.Symlink(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
	}
	if nested {
		return overlay(filepath.Join(src, first), filepath.Join(dst, first), filepath.FromSlash(rest), data)
	}
	return os.WriteFile(filepath.Join(dst, first), data, 0o644)
}

// missingSymbols returns the symbols that objects use and neither they nor
// provided define, sorted. If there are any, the library needs libc.
func missingSymbols(objects []string, provided map[string]bool) ([]string, error) {
	defined, used := map[string]bool{}, map[string]bool{}
	for _, o := range objects {
		d, err := definedSymbols(o)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(o), err)
		}
		for name := range d {
			defined[name] = true
		}
		_, undefined, err := objectSymbols(o, "")
		if err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(o), err)
		}
		for _, name := range undefined {
			used[name] = true
		}
	}
	var missing []string
	for name := range used {
		if !defined[name] && !provided[name] && !linkerSymbols[name] {
			missing = append(missing, name)
		}
	}
	slices.Sort(missing)
	return missing, nil
}

// linkerSymbols are symbols the linker defines.
var linkerSymbols = map[string]bool{
	"_GLOBAL_OFFSET_TABLE_": true,
	"_DYNAMIC":              true,
	"__ehdr_start":          true,
	"__executable_start":    true,
	"__dso_handle":          true,
	"_end":                  true,
	"end":                   true,
	"_etext":                true,
	"etext":                 true,
	"_edata":                true,
	"edata":                 true,
	"__bss_start":           true,
}

// unsafeFunctions are the libc functions a library inside a Go process must
// not call, and why.
var unsafeFunctions = func() map[string]string {
	m := map[string]string{}
	for reason, names := range map[string]string{
		"starts a process by copying only one thread of the Go program": "fork vfork _Fork forkpty daemon system popen wordexp " +
			"posix_spawn posix_spawnp",
		"replaces the Go program": "execl execle execlp execv execve execvp execvpe fexecve",
		"changes signal handling, which Go's runtime controls": "sigaction signal bsd_signal __sysv_signal sigset sigignore " +
			"sighold sigrelse siginterrupt sigpause sigsuspend sigprocmask pthread_sigmask sigaltstack " +
			"sigwait sigwaitinfo sigtimedwait",
		"sends signals that Go's runtime would not expect": "alarm ualarm setitimer timer_create",
		"acts on threads, and Go moves calls between them": "pthread_exit thrd_exit pthread_cancel pthread_kill pthread_detach " +
			"pthread_setschedparam pthread_setschedprio pthread_getschedparam pthread_getcpuclockid pthread_setname_np " +
			"pthread_getname_np pthread_getattr_np pthread_setaffinity_np pthread_getaffinity_np",
		"changes every thread's user or group by interrupting them with signals": "setuid setgid seteuid setegid setreuid " +
			"setregid setresuid setresgid setgroups initgroups",
		"needs the kernel's thread ID, which zigo's libc does not use": "pthread_mutexattr_setrobust pthread_mutexattr_setprotocol",
	} {
		for _, name := range strings.Fields(names) {
			m[name] = reason
		}
	}
	return m
}()

// checkUnsafe returns an error if the library itself calls an unsafe libc
// function: one that is missing from its objects, and that the linker kept.
// Code the library includes but cannot reach does not count.
func checkUnsafe(linked string, missing []string) error {
	var called []string
	for _, name := range missing {
		if unsafeFunctions[name] != "" {
			called = append(called, name)
		}
	}
	if len(called) == 0 {
		return nil
	}
	f, err := elf.Open(linked)
	if err != nil {
		return err
	}
	defer f.Close()
	symbols, err := f.Symbols()
	if err != nil {
		return err
	}
	kept := map[string]bool{}
	for _, s := range symbols {
		if s.Section != elf.SHN_UNDEF {
			kept[s.Name] = true
		}
	}
	var problems []string
	for _, name := range called {
		if kept[name] {
			problems = append(problems, unsafeProblem(name))
		}
	}
	return unsafeError(problems)
}

func unsafeProblem(name string) string { return "\n  " + name + " " + unsafeFunctions[name] }

func unsafeError(problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("the library calls libc functions that are not safe inside a Go program:%s", strings.Join(problems, ""))
}
