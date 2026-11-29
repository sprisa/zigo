package main

import (
	"debug/dwarf"
	"strings"
	"testing"
)

// Regression test: C enums with negative values, such as Ghostty's error
// codes, were once mapped to unsigned Go integers.
func TestEnumTypes(t *testing.T) {
	enum := func(size int64, vals ...int64) *dwarf.EnumType {
		e := &dwarf.EnumType{EnumName: "E"}
		e.ByteSize = size
		for _, v := range vals {
			e.Val = append(e.Val, &dwarf.EnumValue{Val: v})
		}
		return e
	}
	for _, c := range []struct {
		typ  *dwarf.EnumType
		want string
	}{
		{enum(1, 0, 1, 2), "uint8"},
		{enum(4, 0, 7), "uint32"},
		{enum(4, 0, -1, -8), "int32"},
		{enum(2, -1), "int16"},
	} {
		got, err := mapType(c.typ)
		if err != nil || got.name != c.want {
			t.Errorf("enum of %d bytes with values %v: %s, %v; want %s", c.typ.ByteSize, c.typ.Val, got.name, err, c.want)
		}
	}
}

// Regression test: zigo once skipped functions that use C typedefs of
// integers, such as SQLite's sqlite3_int64.
func TestTypedefs(t *testing.T) {
	int64Type := &dwarf.IntType{BasicType: dwarf.BasicType{CommonType: dwarf.CommonType{ByteSize: 8, Name: "long long"}}}
	typedef := func(name string, t dwarf.Type) *dwarf.TypedefType {
		return &dwarf.TypedefType{CommonType: dwarf.CommonType{Name: name}, Type: t}
	}
	sqliteInt64 := typedef("sqlite3_int64", typedef("sqlite_int64", int64Type))
	for _, c := range []struct {
		typ  dwarf.Type
		want string
	}{
		{sqliteInt64, "int64"},
		{&dwarf.QualType{Qual: "const", Type: sqliteInt64}, "int64"},
		{&dwarf.PtrType{Type: sqliteInt64}, "*int64"},
		{typedef("?*u8", &dwarf.PtrType{Type: int64Type}), "*int64"},
		{typedef("handle", &dwarf.PtrType{Type: &dwarf.VoidType{}}), "unsafe.Pointer"},
	} {
		got, err := mapType(c.typ)
		if err != nil || got.name != c.want {
			t.Errorf("%v: %s, %v; want %s", c.typ, got.name, err, c.want)
		}
	}
	real := func(size int64, name string) dwarf.Type {
		return typedef("real", &dwarf.FloatType{BasicType: dwarf.BasicType{CommonType: dwarf.CommonType{ByteSize: size, Name: name}}})
	}
	if got, err := mapType(real(8, "double")); err != nil || got.name != "float64" || got.kind != kindFloat {
		t.Errorf("a double typedef: %+v, %v; want float64", got, err)
	}
	// Still unsupported, and named by the typedef.
	if _, err := mapType(real(16, "long double")); err == nil || !strings.Contains(err.Error(), "real") {
		t.Errorf("a long double typedef: %v, want an error naming it", err)
	}
}
