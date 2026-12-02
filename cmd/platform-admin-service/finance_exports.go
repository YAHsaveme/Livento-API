package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/livento/livento/pkg/financeexport"
)

var errFinanceExportTooLarge = errors.New("finance export row limit exceeded")

type financeColumn struct {
	name    string
	integer bool
}

var movementExportColumns = []financeColumn{
	{"movement_id", false}, {"kind", false}, {"order_id", false}, {"merchant_id", false},
	{"amount_vnd", true}, {"currency", false}, {"effective_at", false}, {"effective_at_source", false},
	{"provenance", false}, {"channel", false}, {"reference_masked", false}, {"beneficiary_account_last4", false},
	{"beneficiary_match", false}, {"claim_id", false}, {"recorded_at", false}, {"has_evidence", false}, {"classification", false},
}

func renderFinanceExport(report, format string, result any) ([]byte, string, error) {
	var table financeexport.Table
	switch report {
	case "cash":
		cash, ok := result.(cashReport)
		if !ok {
			return nil, "", errors.New("invalid cash result")
		}
		table = cashExportTable(cash)
	case "movements":
		movements, ok := result.(financeList)
		if !ok {
			return nil, "", errors.New("invalid movement result")
		}
		if movements.HasMore || len(movements.Items) > financeexport.MaxRows {
			return nil, "", errFinanceExportTooLarge
		}
		columns := movementExportColumns
		if format == "pdf" {
			columns = []financeColumn{
				{"movement_id", false}, {"kind", false}, {"order_id", false}, {"merchant_id", false},
				{"amount_vnd", true}, {"currency", false}, {"effective_at", false}, {"provenance", false},
				{"reference_masked", false}, {"beneficiary_account_last4", false}, {"beneficiary_match", false}, {"classification", false},
			}
		}
		var err error
		table, err = movementExportTable(movements, columns)
		if err != nil {
			return nil, "", err
		}
	default:
		return nil, "", errors.New("invalid export report")
	}
	if len(table.Rows) > financeexport.MaxRows {
		return nil, "", errFinanceExportTooLarge
	}
	switch format {
	case "csv":
		data, err := financeexport.CSV(table)
		return data, "text/csv; charset=utf-8", err
	case "xlsx":
		data, err := financeexport.XLSX(table)
		return data, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", err
	case "pdf":
		data, err := financeexport.PDF(table)
		return data, "application/pdf", err
	}
	return nil, "", errors.New("invalid export format")
}

func cashExportTable(cash cashReport) financeexport.Table {
	table := financeexport.Table{Headers: []string{"row", "at", "gross_vnd", "refunds_vnd", "net_vnd", "settlement_count", "refund_count", "paying_merchants"}}
	row := func(label, at string, a cashAmounts, net, payers financeexport.Cell) {
		table.Rows = append(table.Rows, []financeexport.Cell{financeexport.Text(label), financeexport.Text(at), financeexport.Integer(a.Gross),
			financeexport.Integer(a.Refunds), net, financeexport.Integer(a.Settlements), financeexport.Integer(a.RefundCount), payers})
	}
	for _, point := range cash.Series {
		row("bucket", point.At.Format(time.RFC3339), point.cashAmounts, financeexport.Integer(point.Net), financeexport.Integer(point.Payers))
	}
	row("total", "", cash.Totals.cashAmounts, financeexport.Integer(cash.Totals.Net), financeexport.Integer(cash.Totals.Payers))
	for _, class := range []string{"internal", "test", "demo"} {
		row(class, "", cash.Excluded[class], financeexport.Text(""), financeexport.Text(""))
	}
	return table
}

func movementExportTable(list financeList, columns []financeColumn) (financeexport.Table, error) {
	var table financeexport.Table
	for _, column := range columns {
		table.Headers = append(table.Headers, column.name)
	}
	for _, item := range list.Items {
		fields := map[string]json.RawMessage{}
		if err := json.Unmarshal(item, &fields); err != nil {
			return table, err
		}
		row := make([]financeexport.Cell, 0, len(columns))
		for _, column := range columns {
			field := fields[column.name]
			if len(field) == 0 || string(field) == "null" {
				row = append(row, financeexport.Text(""))
				continue
			}
			if column.integer {
				value, err := strconv.ParseInt(string(field), 10, 64)
				if err != nil {
					return table, err
				}
				row = append(row, financeexport.Integer(value))
				continue
			}
			value := string(field)
			if field[0] == '"' {
				if err := json.Unmarshal(field, &value); err != nil {
					return table, err
				}
			}
			row = append(row, financeexport.Text(value))
		}
		table.Rows = append(table.Rows, row)
	}
	return table, nil
}

func writeFinanceExport(w http.ResponseWriter, report, format, mime string, q financeQuery, data []byte) {
	filename := fmt.Sprintf("livento-finance-%s-%s-%s.%s", report, inBusinessZone(q.From).Format("20060102"), inBusinessZone(q.To.Add(-time.Nanosecond)).Format("20060102"), format)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", filename))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Type", mime)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}
