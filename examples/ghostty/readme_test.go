package ghostty

import (
	"debug/elf"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

// TestReadmeProgram builds readme/main.go the way a user would, with
// CGO_ENABLED=0, checks that for Linux, the binary is static, and runs it on
// this platform.
func TestReadmeProgram(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	dir := t.TempDir()
	build := func(goos string) string {
		t.Helper()
		bin := filepath.Join(dir, "readme-"+goos)
		cmd := exec.Command("go", "build", "-o", bin, "./readme")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+goos, "GOARCH="+runtime.GOARCH)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build: %v\n%s", err, out)
		}
		return bin
	}

	f, err := elf.Open(build("linux"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP {
			t.Fatal("the binary needs a dynamic loader; want a static binary")
		}
	}
	if libs, _ := f.ImportedLibraries(); len(libs) > 0 {
		t.Fatalf("the binary links %v; want a static binary", libs)
	}

	requireZig(t)
	out, err := exec.Command(build(runtime.GOOS)).CombinedOutput()
	if err != nil {
		t.Fatalf("running it: %v\n%s", err, out)
	}
	if string(out) != "Hello, world!\n" {
		t.Fatalf("output %q, want %q", out, "Hello, world!\n")
	}
}
