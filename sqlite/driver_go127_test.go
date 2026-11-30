//go:build go1.27

package sqlite

import (
	"database/sql"
	"database/sql/driver"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// The driver's shortcuts for scanning give exactly what database/sql would,
// for every kind of value and destination, over old contents.
func TestScanMatchesDatabaseSQL(t *testing.T) {
	c := openTest(t, ":memory:")
	mustExec(t, c, "CREATE TABLE t(plain, at DATETIME, ok BOOLEAN)")
	values := []string{"NULL", "0", "1", "2", "-1", "2147483647", "2147483648", "-2147483649", "9223372036854775807",
		"0.0", "1.0", "1.5", "-1e300", "9e999", "''", "'1'", "'text'", "'1.5'", "'true'", "'2024-02-29 01:02:03'", "x''", "x'31'", "x'00ff'"}
	for _, v := range values {
		mustExec(t, c, fmt.Sprintf("INSERT INTO t VALUES(%s, %s, %s)", v, v, v))
	}
	dests := []func() any{
		func() any { v := int64(7); return &v },
		func() any { v := int(7); return &v },
		func() any { v := int32(7); return &v },
		func() any { v := uint8(7); return &v },
		func() any { v := "old"; return &v },
		func() any { v := []byte("old"); return &v },
		func() any { v := sql.RawBytes("old"); return &v },
		func() any { v := 7.5; return &v },
		func() any { v := true; return &v },
		func() any { var v any = "old"; return &v },
		func() any { v := time.Unix(7, 0); return &v },
		func() any { return &sql.NullInt64{Int64: 7, Valid: true} },
		func() any { return &sql.NullInt32{Int32: 7, Valid: true} },
		func() any { return &sql.NullString{String: "old", Valid: true} },
		func() any { return &sql.NullFloat64{Float64: 7, Valid: true} },
		func() any { return &sql.NullBool{Bool: true, Valid: true} },
		func() any { return &sql.NullTime{Valid: true} },
		func() any { return (*int64)(nil) },
		func() any { return (*string)(nil) },
		func() any { return (*sql.NullInt64)(nil) },
	}
	s := mustPrepare(t, c, "SELECT * FROM t")
	dr, err := newRows(s, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	defer dr.Close()
	r := dr.(*rows)
	scan := func(f func() error) (err error, panicked any) {
		defer func() { panicked = recover() }()
		return f(), nil
	}
	for _, v := range values {
		if err := r.NextRow(); err != nil {
			t.Fatal(err)
		}
		for column := range 3 {
			for _, newDest := range dests {
				got, want := newDest(), newDest()
				// RawBytes needs a *sql.Rows to hold its memory.
				if _, ok := got.(*sql.RawBytes); ok && r.s.cell(column).typ != Text && r.s.cell(column).typ != Blob {
					continue
				}
				gotErr, gotPanic := scan(func() error { return r.ScanColumn(driver.ScanContext{}, column, got) })
				wantErr, wantPanic := scan(func() error { return sql.ConvertAssign(driver.ScanContext{}, want, r.value(column)) })
				if want, ok := want.(*sql.RawBytes); ok {
					// For an empty string, either can be nil, depending on
					// where its memory comes from. Compare contents.
					got := got.(*sql.RawBytes)
					*got, *want = append(sql.RawBytes{}, *got...), append(sql.RawBytes{}, *want...)
				}
				if (gotErr == nil) != (wantErr == nil) || (gotPanic == nil) != (wantPanic == nil) ||
					gotErr == nil && gotPanic == nil && !reflect.DeepEqual(got, want) {
					t.Errorf("%s in column %d into %T: got %#v, %v, panic %v; database/sql gives %#v, %v, panic %v",
						v, column, got, reflect.Indirect(reflect.ValueOf(got)), gotErr, gotPanic,
						reflect.Indirect(reflect.ValueOf(want)), wantErr, wantPanic)
				}
			}
		}
	}
}

// Scanning into common types does not allocate for each value.
func TestScanAllocations(t *testing.T) {
	db := openDB(t, ":memory:")
	dbExec(t, db, "CREATE TABLE t(i INTEGER, f REAL, b INTEGER)")
	const rowCount = 1000
	for i := range rowCount {
		dbExec(t, db, "INSERT INTO t VALUES(?,?,?)", i+1000, float64(i)+0.5, i%2)
	}
	var id sql.NullInt64
	var f float64
	var b bool
	allocs := testing.AllocsPerRun(5, func() {
		rows, err := db.Query("SELECT i, f, b FROM t")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			if err := rows.Scan(&id, &f, &b); err != nil {
				t.Fatal(err)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
	})
	// database/sql may allocate once per row for Scan's arguments.
	if perRow := allocs / rowCount; perRow > 2 {
		t.Errorf("%.1f allocations per row of 3 numbers, want at most 2", perRow)
	}
}
