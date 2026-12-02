package financeexport

import (
	"bytes"
	"compress/zlib"
	"encoding/csv"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"
)

func TestCSVAndXLSX(t *testing.T) {
	values := []string{"=1+1", "+1", "-1", "@x", "\t=test", "\r=test", "  =1", "\n=x", "Đặng Thị Ánh", "000042", "2026-12-02T10:00:00+07:00", "a,\"b\"\nnext", "\uff1d1"}
	table := Table{Headers: []string{"=Nhãn", "Số tiền VND"}}
	for _, value := range values {
		table.Rows = append(table.Rows, []Cell{Text(value), Integer(-12000)})
	}
	data, err := CSV(table)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("\xef\xbb\xbf\"'=Nhãn\",\"Số tiền VND\"\r\n")) || !bytes.HasSuffix(data, []byte("\r\n")) {
		t.Fatal("CSV lacks BOM, escaped header or CRLF")
	}
	records, err := csv.NewReader(bytes.NewReader(data[3:])).ReadAll()
	if err != nil {
		t.Fatal(err)
	}

	data, err = XLSX(table)
	if err != nil {
		t.Fatal(err)
	}
	book, err := excelize.OpenReader(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	defer book.Close()
	for i, value := range values {
		want := value
		if i < 8 || i == len(values)-1 {
			want = "'" + want
		}
		if got := records[i+1]; got[0] != want || got[1] != "-12000" {
			t.Errorf("CSV row %d: %q", i, got)
		}
		for j, want := range []string{value, "-12000"} {
			address, _ := excelize.CoordinatesToCellName(j+1, i+2)
			got, err := book.GetCellValue("Sheet1", address, excelize.Options{RawCellValue: true})
			if err != nil || got != want {
				t.Errorf("XLSX %s: %q, %v, want %q", address, got, err, want)
			}
			formula, err := book.GetCellFormula("Sheet1", address)
			if err != nil || formula != "" {
				t.Errorf("XLSX %s formula: %q, %v", address, formula, err)
			}
			kind, err := book.GetCellType("Sheet1", address)
			if err != nil || j == 0 && kind != excelize.CellTypeSharedString || j == 1 && kind != excelize.CellTypeNumber && kind != excelize.CellTypeUnset {
				t.Errorf("XLSX %s type: %v, %v", address, kind, err)
			}
		}
	}
}

func TestPDFSummary(t *testing.T) {
	table := Table{Headers: []string{"Khách hàng", "Số tiền VND", "Mã"}}
	for range 40 {
		table.Rows = append(table.Rows, []Cell{Text("Đặng Thị Ánh"), Integer(-12000), Text("000042")})
	}
	table.Rows = append(table.Rows, []Cell{Text(""), Integer(0), Text("dòng 1\r\ndòng 2")})
	data, err := PDF(table)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(data, []byte("%PDF-")) || !bytes.Contains(data, []byte("/FontFile2")) || !bytes.Contains(data, []byte("%%EOF")) {
		t.Fatal("expected complete PDF with embedded TrueType font")
	}

	// Recover displayed text from the content streams using the emitted CMap.
	mapping := make(map[string]rune)
	for _, match := range regexp.MustCompile("<([0-9A-F]{4})><[0-9A-F]{4}><([0-9A-F]{4})>").FindAllSubmatch(data, -1) {
		value, _ := strconv.ParseInt(string(match[2]), 16, 32)
		mapping[string(match[1])] = rune(value)
	}
	var text strings.Builder
	streams := regexp.MustCompile("(?s)/Filter\\s*/FlateDecode.*?stream\r?\n(.*?)\r?\n?endstream").FindAllSubmatch(data, -1)
	for _, stream := range streams {
		zipper, err := zlib.NewReader(bytes.NewReader(stream[1]))
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(zipper)
		zipper.Close()
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range regexp.MustCompile("(?i)<([0-9a-f]+)>\\s*(?:-?\\d+|Tj|\\])").FindAllSubmatch(body, -1) {
			for i := 0; i+4 <= len(match[1]); i += 4 {
				text.WriteRune(mapping[strings.ToUpper(string(match[1][i:i+4]))])
			}
			text.WriteByte('\n')
		}
	}
	for _, want := range []string{"Đặng Thị Ánh", "-12000", "000042", "dòng 1", "dòng 2"} {
		if !strings.Contains(text.String(), want) {
			t.Errorf("PDF missing %q in %q", want, text.String())
		}
	}
	if got := strings.Count(text.String(), "Số tiền VND"); got != 2 {
		t.Errorf("expected repeated headers on two pages, got %d", got)
	}
}

func TestBounds(t *testing.T) {
	for name, render := range map[string]func(Table) ([]byte, error){"CSV": CSV, "XLSX": XLSX, "PDF": PDF} {
		t.Run(name, func(t *testing.T) {
			table := Table{Headers: []string{"Mã", "Tiền"}}
			if _, err := render(table); err != nil {
				t.Fatal(err)
			}
			for _, bad := range [][]Cell{{Text("missing cell")}, {Text("invalid\x00"), Integer(1)}, {Text("precision"), Integer(1_000_000_000_000_000)}} {
				table.Rows = [][]Cell{bad}
				if data, err := render(table); data != nil || err == nil {
					t.Fatal("expected validation error")
				}
			}
			table.Rows = make([][]Cell, MaxRows+1)
			for i := range table.Rows {
				table.Rows[i] = []Cell{Text(fmt.Sprintf("%05d", i)), Integer(int64(i))}
			}
			if data, err := render(table); data != nil || err == nil {
				t.Fatal("expected row limit error")
			}
			table.Rows = table.Rows[:MaxRows]
			if data, err := render(table); len(data) == 0 || err != nil {
				t.Fatalf("failed at limit: %v", err)
			}
		})
	}
}
