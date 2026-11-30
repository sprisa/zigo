package main

import (
	"debug/elf"
	"debug/macho"
	"fmt"
	"os"
	"strings"
)

// objectSymbol is a symbol in an object file, either ELF or Mach-O.
type objectSymbol struct {
	name string // As in C: without the _ that Mach-O adds.
	// undefined is whether another file must define it. weak is whether its
	// definition gives way to others, or it can stay undefined.
	undefined, weak bool
	local           bool // Only for this file.
	exported        bool // Not hidden from other libraries, or local.
	function        bool
	// data is what follows it in its section, or for ELF, what it has.
	data []byte
}

// readObject returns an object file's symbols.
func readObject(path string) ([]objectSymbol, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if m, err := macho.NewFile(f); err == nil {
		return machoSymbols(m)
	}
	e, err := elf.NewFile(f)
	if err != nil {
		return nil, err
	}
	return elfSymbols(e)
}

func elfSymbols(f *elf.File) ([]objectSymbol, error) {
	symbols, err := f.Symbols()
	if err != nil {
		return nil, err
	}
	var out []objectSymbol
	for _, s := range symbols {
		bind := elf.ST_BIND(s.Info)
		o := objectSymbol{
			name:      s.Name,
			undefined: s.Section == elf.SHN_UNDEF,
			weak:      bind == elf.STB_WEAK,
			local:     bind == elf.STB_LOCAL,
			exported:  bind != elf.STB_LOCAL && elf.ST_VISIBILITY(s.Other) == elf.STV_DEFAULT,
			function:  elf.ST_TYPE(s.Info) == elf.STT_FUNC,
		}
		if strings.HasPrefix(s.Name, schemaPrefix) && !o.undefined && int(s.Section) < len(f.Sections) {
			data, err := f.Sections[s.Section].Data()
			if err != nil {
				return nil, err
			}
			if s.Value > uint64(len(data)) || s.Size > uint64(len(data))-s.Value {
				return nil, fmt.Errorf("%s is outside its section", s.Name)
			}
			o.data = data[s.Value : s.Value+s.Size]
		}
		out = append(out, o)
	}
	return out, nil
}

// Mach-O symbols' types and descriptions, which debug/macho does not name.
const (
	machoStab        = 0xe0 // In any of these bits, it is for debuggers.
	machoPrivate     = 0x10 // Hidden.
	machoTypeMask    = 0x0e
	machoSection     = 0x0e // Defined in a section.
	machoExternal    = 0x01
	machoWeakRef     = 0x40
	machoWeakDef     = 0x80
	machoSectionType = 0xff
	// For sections with code.
	machoInstructions = 0x80000000 | 0x400
)

// machoName returns the name in C or Zig of a symbol that debug/macho read.
// Mach-O adds a _ to each, but debug/macho has already removed it from those
// with a dot, as most of Zig's have.
func machoName(name string) string {
	if strings.Contains(name, ".") {
		return name
	}
	return strings.TrimPrefix(name, "_")
}

func machoSymbols(f *macho.File) ([]objectSymbol, error) {
	if f.Symtab == nil {
		return nil, nil
	}
	var out []objectSymbol
	for _, s := range f.Symtab.Syms {
		if s.Type&machoStab != 0 {
			continue
		}
		external := s.Type&machoExternal != 0
		o := objectSymbol{
			name:      machoName(s.Name),
			undefined: s.Type&machoTypeMask == 0,
			weak:      s.Desc&(machoWeakRef|machoWeakDef) != 0,
			local:     !external,
			exported:  external && s.Type&machoPrivate == 0,
		}
		if o.undefined && s.Value != 0 {
			o.undefined = false // A C variable, which the linker makes room for.
		}
		if s.Type&machoTypeMask == machoSection && s.Sect > 0 && int(s.Sect) <= len(f.Sections) {
			section := f.Sections[s.Sect-1]
			o.function = section.Flags&machoInstructions != 0
			if strings.HasPrefix(o.name, schemaPrefix) {
				data, err := section.Data()
				if err != nil {
					return nil, err
				}
				if s.Value < section.Addr || s.Value-section.Addr > uint64(len(data)) {
					return nil, fmt.Errorf("%s is outside its section", o.name)
				}
				o.data = data[s.Value-section.Addr:]
			}
		}
		out = append(out, o)
	}
	return out, nil
}
