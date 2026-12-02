package financeexport

import (
	"bytes"
	_ "embed"
	"fmt"
	"strings"
	"time"

	"github.com/signintech/gopdf"
	"golang.org/x/text/unicode/norm"
)

// Noto Sans from notofonts/noto-fonts v20201206-phase3, licensed in OFL.txt.
//
//go:embed NotoSans-Regular.ttf
var notoSans []byte

// PDF returns a paginated landscape summary with repeated headers. Use up to
// 12 columns. Text wraps, and rows that cannot fit on a page return an error.
// The embedded font supports Vietnamese. Unsupported glyphs return an error.
func PDF(table Table) ([]byte, error) {
	if err := table.validate(); err != nil {
		return nil, err
	}
	if len(table.Headers) > 12 {
		return nil, fmt.Errorf("PDF finance summary supports at most 12 columns")
	}
	var doc gopdf.GoPdf
	const pageWidth, pageHeight = 842, 595
	const margin, padding, leading = 26, 4, 12
	doc.Start(gopdf.Config{PageSize: gopdf.Rect{W: pageWidth, H: pageHeight}})
	doc.SetInfo(gopdf.PdfInfo{CreationDate: time.Unix(0, 0).UTC()})
	var missing rune
	options := gopdf.TtfOption{OnGlyphNotFound: func(r rune) { missing = r }}
	if err := doc.AddTTFFontByReaderWithOption("Noto Sans", bytes.NewReader(notoSans), options); err != nil {
		return nil, err
	}
	if err := doc.SetFont("Noto Sans", "", 9); err != nil {
		return nil, err
	}
	width := float64(pageWidth-2*margin) / float64(len(table.Headers))
	layout := func(values []string) ([][]string, float64, error) {
		result := make([][]string, len(values))
		height := float64(leading + 2*padding)
		for i, value := range values {
			// Display tabs as spacing and normalize Vietnamese combining marks.
			value = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\t", "    ").Replace(norm.NFC.String(value))
			for _, part := range strings.Split(value, "\n") {
				if part == "" {
					result[i] = append(result[i], "")
					continue
				}
				lines, err := doc.SplitText(part, width-2*padding)
				if err != nil {
					return nil, 0, err
				}
				if missing != 0 {
					return nil, 0, fmt.Errorf("unsupported glyph %U in PDF finance summary", missing)
				}
				result[i] = append(result[i], lines...)
				if len(lines) == 0 {
					result[i] = append(result[i], "")
				}
			}
			height = max(height, float64(len(result[i])*leading+2*padding))
		}
		return result, height, nil
	}
	header, headerHeight, err := layout(table.Headers)
	if err != nil {
		return nil, err
	}
	const bottom = pageHeight - margin
	if margin+headerHeight > bottom {
		return nil, fmt.Errorf("finance summary header exceeds PDF page height")
	}
	y := float64(margin)
	draw := func(cells [][]string, height float64, heading bool) error {
		for column, lines := range cells {
			x := margin + width*float64(column)
			border := "D"
			if heading {
				doc.SetFillColor(232, 237, 242)
				border = "DF"
			}
			doc.RectFromUpperLeftWithStyle(x, y, width, height, border)
			doc.SetTextColor(0, 0, 0)
			for i, line := range lines {
				doc.SetXY(x+padding, y+padding+float64(i*leading))
				if err := doc.Cell(&gopdf.Rect{W: width - 2*padding, H: leading}, line); err != nil {
					return err
				}
			}
		}
		y += height
		return nil
	}
	newPage := func() error {
		doc.AddPage()
		y = margin
		return draw(header, headerHeight, true)
	}
	if err := newPage(); err != nil {
		return nil, err
	}
	for index, row := range table.Rows {
		values := make([]string, len(row))
		for i, cell := range row {
			values[i] = cell.value()
		}
		cells, height, err := layout(values)
		if err != nil {
			return nil, err
		}
		if margin+headerHeight+height > bottom {
			return nil, fmt.Errorf("finance export row %d exceeds PDF page height", index+1)
		}
		if y+height > bottom {
			if err := newPage(); err != nil {
				return nil, err
			}
		}
		if err := draw(cells, height, false); err != nil {
			return nil, err
		}
	}
	return doc.GetBytesPdfReturnErr()
}
