// Package financeexport renders caller-verified finance reports without I/O
// beyond the returned bytes. Callers own report selection, grants, contact
// masking, audit logging, and any report totals.
package financeexport

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxRows limits data rows. The header is additional.
const MaxRows = 10_000

// Cell holds either text or an exact integer. The zero value is empty text.
type Cell struct {
	text    string
	number  int64
	numeric bool
}

// Text preserves identifiers, formatted dates and other strings as text in XLSX.
func Text(value string) Cell { return Cell{text: value} }

// Integer creates an exact integer cell, for example a VND amount or count.
// Exports reject values outside Excel's 15-digit precision. Format larger
// exact values or source currency decimals as text to preserve their digits.
func Integer(value int64) Cell { return Cell{number: value, numeric: true} }

// Table holds an ordered snapshot with one cell per header in every row.
// An empty report still requires headers. Dates and currencies are already
// formatted or labelled by the caller, including any report timezone.
type Table struct {
	Headers []string
	Rows    [][]Cell
}

func (c Cell) value() string {
	if c.numeric {
		return strconv.FormatInt(c.number, 10)
	}
	return c.text
}

func (t Table) validate() error {
	if len(t.Rows) > MaxRows {
		return fmt.Errorf("finance export exceeds %d data rows", MaxRows)
	}
	if len(t.Headers) == 0 || len(t.Headers) > 16384 {
		return fmt.Errorf("finance export requires 1 to 16384 columns")
	}
	for column, header := range t.Headers {
		if !validText(header) {
			return fmt.Errorf("invalid export header at column %d", column+1)
		}
	}
	for index, row := range t.Rows {
		if len(row) != len(t.Headers) {
			return fmt.Errorf("invalid column count at export row %d", index+1)
		}
		for column, cell := range row {
			if cell.number < -999_999_999_999_999 || cell.number > 999_999_999_999_999 || !validText(cell.text) {
				return fmt.Errorf("invalid export value at row %d, column %d", index+1, column+1)
			}
		}
	}
	return nil
}

func validText(value string) bool {
	if !utf8.ValidString(value) {
		return false
	}
	units := 0
	for _, r := range value {
		if r < 32 && r != '\n' && r != '\r' && r != '\t' || r == 0xfffe || r == 0xffff {
			return false
		}
		units++
		if r > 0xffff {
			units++
		}
	}
	return units <= 32767
}

// CSV returns a UTF-8 BOM and RFC 4180-style quoted records with CRLF
// terminators. For spreadsheet safety, formula-like text gets an apostrophe
// prefix. CSV has no cell types, so import identifier columns as text.
func CSV(table Table) ([]byte, error) {
	if err := table.validate(); err != nil {
		return nil, err
	}
	var out strings.Builder
	out.WriteString("\xef\xbb\xbf")
	writeRecord := func(count int, cellAt func(int) Cell) {
		for i := range count {
			if i > 0 {
				out.WriteByte(',')
			}
			cell := cellAt(i)
			value := cell.value()
			out.WriteByte('"')
			if !cell.numeric {
				probe := strings.TrimLeftFunc(value, func(r rune) bool { return unicode.IsSpace(r) && r != '\t' && r != '\r' })
				first, _ := utf8.DecodeRuneInString(probe)
				if len(probe) > 0 && strings.ContainsRune("=+-@\t\r＝＋－＠", first) {
					out.WriteByte('\'')
				}
			}
			out.WriteString(strings.ReplaceAll(value, "\"", "\"\""))
			out.WriteByte('"')
		}
		out.WriteString("\r\n")
	}
	writeRecord(len(table.Headers), func(i int) Cell { return Text(table.Headers[i]) })
	for _, row := range table.Rows {
		writeRecord(len(row), func(i int) Cell { return row[i] })
	}
	return []byte(out.String()), nil
}
