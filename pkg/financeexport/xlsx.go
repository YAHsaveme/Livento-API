package financeexport

import "github.com/xuri/excelize/v2"

// XLSX returns an Excel workbook containing a single report sheet. All text
// goes through the explicit string setter, so it can never become a formula.
func XLSX(table Table) ([]byte, error) {
	if err := table.validate(); err != nil {
		return nil, err
	}
	book := excelize.NewFile()
	defer book.Close()
	const sheet = "Sheet1"
	for column, header := range table.Headers {
		address, err := excelize.CoordinatesToCellName(column+1, 1)
		if err != nil {
			return nil, err
		}
		if err := book.SetCellStr(sheet, address, header); err != nil {
			return nil, err
		}
	}
	for row, cells := range table.Rows {
		for column, cell := range cells {
			address, err := excelize.CoordinatesToCellName(column+1, row+2)
			if err != nil {
				return nil, err
			}
			if cell.numeric {
				err = book.SetCellInt(sheet, address, cell.number)
			} else {
				err = book.SetCellStr(sheet, address, cell.text)
			}
			if err != nil {
				return nil, err
			}
		}
	}
	out, err := book.WriteToBuffer()
	if err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
