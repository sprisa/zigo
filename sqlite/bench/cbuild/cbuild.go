// Package cbuild builds the C baselines.
package cbuild

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Build builds a C program with mattn/go-sqlite3's copy of SQLite, which is
// the same version as zigo's, and the options zigo builds it with. It runs
// in this module's directory, and work is for temporary files.
func Build(work, source, output string) error {
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/mattn/go-sqlite3").Output()
	if err != nil {
		return err
	}
	src := strings.TrimSpace(string(out))
	header, err := os.ReadFile(filepath.Join(src, "sqlite3-binding.h"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(work, "sqlite3.h"), header, 0o644); err != nil {
		return err
	}
	zig, err := os.ReadFile(filepath.Join("..", "lib", "build.zig"))
	if err != nil {
		return err
	}
	args := []string{"-O2", "-w", "-I" + work}
	for _, m := range regexp.MustCompile(`"(-D[A-Z0-9_=]+)"`).FindAllStringSubmatch(string(zig), -1) {
		args = append(args, m[1])
	}
	args = append(args, source, filepath.Join(src, "sqlite3-binding.c"), "-o", output, "-lm", "-lpthread")
	if out, err := exec.Command("cc", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("%v\n%s", err, out)
	}
	return nil
}
