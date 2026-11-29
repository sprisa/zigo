//go:build go1.27

package sqlite

import (
	"database/sql"
	"database/sql/driver"
)

var _ driver.RowsColumnScanner = (*rows)(nil)

// ScanColumn copies a column straight into the caller's variable. Before Go
// 1.27, each value is converted to an interface first, which allocates.
func (r *rows) ScanColumn(ctx driver.ScanContext, i int, dest any) error {
	if r.scan(i, dest) {
		return nil
	}
	if _, ok := dest.(*sql.RawBytes); ok {
		// RawBytes may refer to the driver's memory until the next row.
		if c := r.s.cell(i); r.kinds[i] == plainColumn && (c.typ == Text || c.typ == Blob) {
			return sql.ConvertAssign(ctx, dest, r.s.bytes(c))
		}
	}
	return sql.ConvertAssign(ctx, dest, r.value(i))
}
