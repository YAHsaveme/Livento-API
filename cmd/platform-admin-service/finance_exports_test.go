package main

import (
	"archive/zip"
	"bytes"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const financeExportFixture = `{"movement_id":"000123","amount_vnd":25000,"reference_masked":"=TEST","effective_at":"2020-01-01T00:00:00Z"}`

func financeSheet(t *testing.T, data []byte) string {
	t.Helper()
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range z.File {
		if part.Name != "xl/worksheets/sheet1.xml" {
			continue
		}
		r, err := part.Open()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		contents, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		return string(contents)
	}
	t.Fatal("missing worksheet")
	return ""
}

func TestFinanceExportFormats(t *testing.T) {
	cfg := testConfig()
	cfg.FinanceReadSubjects = map[string]bool{operatorSubject: true}
	token := adminToken(t, cfg)
	store := &financeStub{result: financeList{Items: []json.RawMessage{json.RawMessage(financeExportFixture)}}}
	h := newHandler(cfg, store, time.Now)
	for format, mime := range map[string]string{"csv": "text/csv; charset=utf-8", "xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", "pdf": "application/pdf"} {
		t.Run(format, func(t *testing.T) {
			path := adminPrefix + "finance/movements." + format + "?from=2020-01-01T00:00:00Z&to=2020-01-02T00:00:00Z"
			w := request(h, http.MethodGet, path, token)
			header := w.Header()
			if w.Code != 200 || header.Get("Content-Type") != mime || header.Get("Cache-Control") != "no-store" ||
				header.Get("X-Content-Type-Options") != "nosniff" || header.Get("Content-Disposition") != `attachment; filename="livento-finance-movements-20200101-20200102.`+format+`"` {
				t.Fatalf("HTTP %d, headers %v", w.Code, header)
			}
			switch format {
			case "csv":
				if !bytes.HasPrefix(w.Body.Bytes(), []byte{0xef, 0xbb, 0xbf}) {
					t.Fatal("missing CSV BOM")
				}
				records, err := csv.NewReader(bytes.NewReader(w.Body.Bytes()[3:])).ReadAll()
				if err != nil || len(records) != 2 || records[1][0] != "000123" || records[1][4] != "25000" || records[1][10] != "'=TEST" {
					t.Fatalf("CSV rows %v, %v", records, err)
				}
			case "xlsx":
				sheet := financeSheet(t, w.Body.Bytes())
				if !strings.Contains(sheet, `r="A2" t="s"><v>17</v>`) ||
					!strings.Contains(sheet, `r="E2"><v>25000</v>`) || strings.Contains(sheet, "<f>") {
					t.Fatal(sheet)
				}
			case "pdf":
				if !bytes.HasPrefix(w.Body.Bytes(), []byte("%PDF-")) {
					t.Fatal("invalid PDF")
				}
			}
		})
	}
}

func TestFinanceExportBoundsAndRenderFailure(t *testing.T) {
	cfg := testConfig()
	cfg.FinanceReadSubjects = map[string]bool{operatorSubject: true}
	token := adminToken(t, cfg)
	rows := make([]json.RawMessage, 10000)
	for i := range rows {
		rows[i] = json.RawMessage(financeExportFixture)
	}
	store := &financeStub{result: financeList{Items: rows}}
	h := newHandler(cfg, store, time.Now)
	path := adminPrefix + "finance/movements.csv"
	if w := request(h, http.MethodGet, path, token); w.Code != 200 {
		t.Fatalf("10,000 rows returned %d", w.Code)
	}
	store.result = financeList{Items: rows, HasMore: true}
	if w := request(h, http.MethodGet, path, token); w.Code != 422 || !strings.Contains(w.Body.String(), "EXPORT_TOO_LARGE") || w.Header().Get("Content-Disposition") != "" {
		t.Fatalf("overflow returned %d", w.Code)
	}
	store.result = financeList{Items: []json.RawMessage{json.RawMessage(`{"amount_vnd":9999999999999999}`)}}
	if w := request(h, http.MethodGet, path, token); w.Code != 503 || w.Header().Get("Content-Disposition") != "" {
		t.Fatalf("render failure returned %d", w.Code)
	}
}

func TestFinanceExportFilenameBusinessDates(t *testing.T) {
	q := financeQuery{businessQuery: businessQuery{
		From: time.Date(2026, time.November, 30, 17, 0, 0, 0, time.UTC),
		To:   time.Date(2026, time.December, 31, 17, 0, 0, 0, time.UTC),
	}}
	w := httptest.NewRecorder()
	writeFinanceExport(w, "movements", "csv", "text/csv; charset=utf-8", q, nil)
	const want = "attachment; filename=\"livento-finance-movements-20261201-20261231.csv\""
	if got := w.Header().Get("Content-Disposition"); got != want {
		t.Fatalf("Content-Disposition = %q, want %q", got, want)
	}
}
