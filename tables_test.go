package main

import (
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/sprisa/zigo/zig"
)

func testTables() *image {
	rng := rand.New(rand.NewPCG(1, 2))
	img := &image{files: []string{"a.zig", "", "std/größe.zig"}}
	var addr uint64
	for i := range 500 {
		img.relocs = append(img.relocs, uint32(addr))
		size := rng.Uint64N(1 << (1 + i%20))
		img.functions = append(img.functions, function{addr, addr + size, string(rune('a'+i%26)) + ".fn"})
		// Lines go down as well as up, and can repeat an address.
		img.lines = append(img.lines, line{addr, uint32(i % 3), rng.Uint32N(1 << (1 + i%31))},
			line{addr, 0, 0}, line{addr + size/2, 1, 1<<32 - 1})
		addr += size
	}
	return img
}

// The runtime reads back the tables the command writes.
func TestTables(t *testing.T) {
	for name, img := range map[string]*image{"empty": {}, "full": testTables()} {
		t.Run(name, func(t *testing.T) {
			packed, err := img.packRelocs()
			if err != nil {
				t.Fatal(err)
			}
			if relocs, err := zig.DecodeRelocs(string(packed)); err != nil || !slices.Equal(relocs, img.relocs) {
				t.Errorf("relocations differ: %v", err)
			}
			if packed, err = img.packSymbols(); err != nil {
				t.Fatal(err)
			}
			got, err := zig.DecodeSymbols(string(packed))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.Files, img.files) {
				t.Errorf("files are %q, want %q", got.Files, img.files)
			}
			if !slices.EqualFunc(got.Functions, img.functions, func(a zig.Function, b function) bool {
				return uint64(a.Start) == b.start && uint64(a.End) == b.end && a.Name == b.name
			}) {
				t.Error("functions differ")
			}
			if !slices.EqualFunc(got.Lines, img.lines, func(a zig.Line, b line) bool {
				return uint64(a.Offset) == b.addr && a.File == b.file && a.Line == b.line
			}) {
				t.Error("lines differ")
			}
		})
	}
}

// Damaged tables give errors, without panicking or allocating what a
// damaged count asks for.
func TestDamagedTables(t *testing.T) {
	img := testTables()
	relocs, err := img.packRelocs()
	if err != nil {
		t.Fatal(err)
	}
	symbols, err := img.packSymbols()
	if err != nil {
		t.Fatal(err)
	}
	for n := range len(relocs) {
		if _, err := zig.DecodeRelocs(string(relocs[:n])); err == nil {
			t.Fatalf("decoded relocations cut to %d of %d bytes", n, len(relocs))
		}
	}
	for n := 0; n < len(symbols); n += 7 {
		if _, err := zig.DecodeSymbols(string(symbols[:n])); err == nil {
			t.Fatalf("decoded symbols cut to %d of %d bytes", n, len(symbols))
		}
	}
	for _, s := range []string{
		"", "\xff\xff\xff\xff\x0f", "\xff\xff\xff\xff\x7f", "\xff\xff\xff\xff\xff\xff", "\x01", "\x00\x00",
		string(relocs) + "\x00",
	} {
		if _, err := zig.DecodeRelocs(s); err == nil {
			t.Errorf("decoded relocations from %q", s[:min(len(s), 10)])
		}
	}
	rng := rand.New(rand.NewPCG(3, 4))
	for range 5000 {
		damaged := slices.Clone(symbols)
		for range 1 + rng.IntN(3) {
			damaged[rng.IntN(len(damaged))] = byte(rng.Uint32())
		}
		zig.DecodeSymbols(string(damaged))
		damaged = slices.Clone(relocs)
		damaged[rng.IntN(len(damaged))] = byte(rng.Uint32())
		zig.DecodeRelocs(string(damaged))
	}
}

func TestImports(t *testing.T) {
	img := &image{imports: []machoImport{
		{slot: 8, name: "malloc"}, {slot: 16, name: "_exit", weak: true}, {slot: 1 << 30, name: "realpath$DARWIN_EXTSN", addend: -1 << 31},
		{slot: 1<<30 + 8, name: "environ", addend: 1<<31 - 1},
	}}
	table := img.packImports()
	got, err := zig.DecodeImports(string(table))
	if err != nil || len(got) != len(img.imports) {
		t.Fatal(got, err)
	}
	for i, im := range img.imports {
		if want := (zig.Import{Offset: im.slot, Weak: im.weak, Addend: int32(im.addend), Name: im.name}); got[i] != want {
			t.Errorf("import %d is %+v, want %+v", i, got[i], want)
		}
	}
	for n := range len(table) {
		if _, err := zig.DecodeImports(string(table[:n])); err == nil {
			t.Errorf("decoded imports cut to %d of %d bytes", n, len(table))
		}
	}
	if got, err := zig.DecodeImports(string((&image{}).packImports())); err != nil || len(got) != 0 {
		t.Errorf("no imports became %v, %v", got, err)
	}
	// Only 32 bits fit.
	if err := checkImport(machoImport{name: "a", addend: 1 << 31}); err == nil {
		t.Error("an addend that does not fit has no error")
	}
}

func TestUnsortedTables(t *testing.T) {
	for name, img := range map[string]*image{
		"relocations": {relocs: []uint32{8, 0}},
		"functions":   {functions: []function{{8, 16, "a"}, {0, 8, "b"}}},
		"function":    {functions: []function{{8, 4, "a"}}},
		"lines":       {lines: []line{{addr: 8}, {addr: 4}}},
	} {
		_, relocErr := img.packRelocs()
		_, symbolErr := img.packSymbols()
		if relocErr == nil && symbolErr == nil {
			t.Errorf("packed an image with bad %s", name)
		}
	}
}
