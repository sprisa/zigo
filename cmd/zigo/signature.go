package main

import (
	"debug/dwarf"
	"fmt"
	"strings"
)

// export is an exported Zig function and its Go signature.
type export struct {
	name   string
	addr   uint64
	params []param
	result *goType // nil for void.
}

type param struct {
	name string
	typ  goType
}

// kind is how a value crosses the call boundary.
type kind int

const (
	kindInt     kind = iota // An integer, enum or bool in one register.
	kindBool                // A bool in one register.
	kindPointer             // A pointer in one register.
	kindString              // zigo.String: pointer and length registers.
	kindSlice               // zigo.Slice(T): pointer and length registers.
)

type goType struct {
	kind kind
	// name is the Go type: uint64, *uint32, unsafe.Pointer, string, []byte...
	name string
	// size of an integer in bytes, for kindInt.
	size int64
}

// registers returns how many argument registers t takes.
func (t goType) registers() int {
	if t.kind == kindString || t.kind == kindSlice {
		return 2
	}
	return 1
}

// maxRegisters is the number of argument registers zigo passes. Arguments
// beyond the registers go on the stack, which zigo does not support.
const maxRegisters = 6

// readSignatures finds each export's parameters and result in the debug
// info, matching functions by address.
func (img *image) readSignatures(d *dwarf.Data) error {
	byAddr := map[uint64]*export{}
	for i := range img.exports {
		byAddr[img.exports[i].addr] = &img.exports[i]
	}
	found := map[uint64]bool{}
	r := d.Reader()
	for {
		entry, err := r.Next()
		if err != nil {
			return err
		}
		if entry == nil {
			break
		}
		if entry.Tag != dwarf.TagSubprogram {
			continue
		}
		low, ok := entry.Val(dwarf.AttrLowpc).(uint64)
		e := byAddr[low]
		if !ok || e == nil || found[low] {
			if entry.Children {
				r.SkipChildren()
			}
			continue
		}
		found[low] = true
		if err := readSignature(d, r, entry, e); err != nil {
			return fmt.Errorf("export fn %s: %w", e.name, err)
		}
	}
	for _, e := range img.exports {
		if !found[e.addr] {
			return fmt.Errorf("export fn %s: no debug info for its signature", e.name)
		}
	}
	return nil
}

func readSignature(d *dwarf.Data, r *dwarf.Reader, entry *dwarf.Entry, e *export) error {
	if off, ok := entry.Val(dwarf.AttrType).(dwarf.Offset); ok {
		t, err := d.Type(off)
		if err != nil {
			return err
		}
		if _, void := t.(*dwarf.VoidType); !void && t.Size() != 0 {
			gt, err := mapType(t)
			if err != nil {
				return fmt.Errorf("result: %w", err)
			}
			if gt.kind == kindString || gt.kind == kindSlice {
				return fmt.Errorf("result: returning %s is not supported; fill a zigo.Slice parameter instead", gt.name)
			}
			e.result = &gt
		}
	}
	if !entry.Children {
		return nil
	}
	registers := 0
	for {
		child, err := r.Next()
		if err != nil {
			return err
		}
		if child == nil || child.Tag == 0 {
			break
		}
		if child.Tag != dwarf.TagFormalParameter {
			if child.Children {
				r.SkipChildren()
			}
			continue
		}
		name, _ := child.Val(dwarf.AttrName).(string)
		off, ok := child.Val(dwarf.AttrType).(dwarf.Offset)
		if !ok {
			return fmt.Errorf("parameter %s: no type in debug info", name)
		}
		t, err := d.Type(off)
		if err != nil {
			return err
		}
		gt, err := mapType(t)
		if err != nil {
			return fmt.Errorf("parameter %s: %w", name, err)
		}
		registers += gt.registers()
		e.params = append(e.params, param{name: name, typ: gt})
	}
	if registers > maxRegisters {
		return fmt.Errorf("its parameters need %d registers; zigo passes at most %d (zigo.String and zigo.Slice take 2)",
			registers, maxRegisters)
	}
	return nil
}

// mapType maps a Zig parameter or result type to how it crosses to Go.
func mapType(t dwarf.Type) (goType, error) {
	switch t := t.(type) {
	case *dwarf.BoolType:
		return goType{kind: kindBool, name: "bool", size: 1}, nil
	case *dwarf.UintType:
		return intType(t.Name, t.ByteSize, false)
	case *dwarf.IntType:
		return intType(t.Name, t.ByteSize, true)
	case *dwarf.EnumType:
		return intType(t.EnumName, t.ByteSize, false)
	case *dwarf.CharType:
		return intType(t.Name, t.ByteSize, true)
	case *dwarf.UcharType:
		return intType(t.Name, t.ByteSize, false)
	case *dwarf.PtrType:
		if elem, ok := elemType(t.Type); ok {
			return goType{kind: kindPointer, name: "*" + elem}, nil
		}
		return goType{kind: kindPointer, name: "unsafe.Pointer"}, nil
	case *dwarf.TypedefType:
		// Zig names optional pointers this way: ?*T.
		if p, ok := t.Type.(*dwarf.PtrType); ok {
			return mapType(p)
		}
		return goType{}, fmt.Errorf("type %s is not supported", t.Name)
	case *dwarf.StructType:
		return sliceType(t)
	case *dwarf.FloatType:
		return goType{}, fmt.Errorf("floating-point %s is not supported yet; pass it through a pointer", t.Name)
	}
	return goType{}, fmt.Errorf("type %s is not supported; use integers, bools, pointers, zigo.String or zigo.Slice", t)
}

func intType(name string, size int64, signed bool) (goType, error) {
	if size != 1 && size != 2 && size != 4 && size != 8 {
		return goType{}, fmt.Errorf("integer type %s of %d bytes is not supported", name, size)
	}
	switch {
	case name == "usize":
		return goType{kind: kindInt, name: "uint", size: size}, nil
	case name == "isize":
		return goType{kind: kindInt, name: "int", size: size}, nil
	case signed:
		return goType{kind: kindInt, name: fmt.Sprintf("int%d", 8*size), size: size}, nil
	}
	return goType{kind: kindInt, name: fmt.Sprintf("uint%d", 8*size), size: size}, nil
}

// elemType returns the Go type for elements a pointer points to, when it is
// a plain integer, bool or float.
func elemType(t dwarf.Type) (string, bool) {
	switch t := t.(type) {
	case *dwarf.BoolType:
		return "bool", true
	case *dwarf.UintType, *dwarf.IntType:
		gt, err := mapType(t)
		return gt.name, err == nil
	case *dwarf.FloatType:
		switch t.ByteSize {
		case 4:
			return "float32", true
		case 8:
			return "float64", true
		}
	}
	return "", false
}

// sliceType maps zigo.String and zigo.Slice(T): extern structs of a pointer
// and a usize length, passed in two registers.
func sliceType(t *dwarf.StructType) (goType, error) {
	name := strings.TrimPrefix(t.StructName, "zigo.")
	isString := name == "String"
	if !isString && !strings.HasPrefix(name, "Slice(") {
		return goType{}, fmt.Errorf("struct %s by value is not supported; pass a pointer, or use zigo.String or zigo.Slice", t.StructName)
	}
	if len(t.Field) != 2 || t.Field[0].Name != "ptr" || t.Field[1].Name != "len" || t.ByteSize != 16 {
		return goType{}, fmt.Errorf("struct %s is not zigo's %s", t.StructName, name)
	}
	if isString {
		return goType{kind: kindString, name: "string"}, nil
	}
	p, ok := t.Field[0].Type.(*dwarf.PtrType)
	if !ok {
		return goType{}, fmt.Errorf("struct %s is not zigo's Slice", t.StructName)
	}
	elem, ok := elemType(p.Type)
	if !ok {
		return goType{}, fmt.Errorf("%s: only slices of integers, bools and floats are supported", t.StructName)
	}
	if elem == "uint8" {
		elem = "byte"
	}
	return goType{kind: kindSlice, name: "[]" + elem}, nil
}
