// Package pdf renders bank statements with the gopdf library, using the
// embedded Go fonts (BSD licensed) so no font files are needed at runtime.
//
// Transactions are added one at a time, so callers can stream rows from the
// database in batches. gopdf, however, assembles the whole document in memory
// and writes it out on Close, so memory grows with statement size: roughly
// 3 KB per row (about 75 MB peak heap for 25,000 transactions, 285 MB for
// 100,000). Size worker concurrency and task memory with that in mind.
package pdf

import (
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/signintech/gopdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

// StatementHeader is everything printed before the transaction table. Amounts
// are decimal strings (e.g. "-1234.50") so no floating point is involved.
type StatementHeader struct {
	BankName         string
	HolderName       string
	AccountNumber    string
	AccountType      string
	Currency         string
	From, To         time.Time // inclusive dates
	GeneratedAt      time.Time
	OpeningBalance   string
	TotalCredits     string
	TotalDebits      string
	ClosingBalance   string
	TransactionCount int // used to print "Page X of Y" while rows are still arriving
}

// StatementLine is one transaction row.
type StatementLine struct {
	Date        time.Time
	Description string
	Amount      string
	Balance     string
}

const (
	fontRegular = "go-regular"
	fontBold    = "go-bold"
)

// Layout in points, measured from the top-left corner of an A4 page.
const (
	pageWidth  = 595.0
	pageHeight = 842.0
	margin     = 40.0
	rowHeight  = 14.0
	fontSize   = 8.5

	firstTableTop  = 205.0 // top of the table header band on page 1
	nextTableTop   = 92.0  // ... on later pages
	firstRowOffset = 26.0  // from the table top to the first row's baseline
	lastRowY       = pageHeight - 56.0
	footerY        = pageHeight - 28.0

	colDate          = margin
	colDescription   = margin + 62
	colAmountRight   = pageWidth - margin - 95
	colBalanceRight  = pageWidth - margin
	descriptionWidth = colAmountRight - 80 - colDescription
)

func rowsBelow(top float64) int { return int((lastRowY-(top+firstRowOffset))/rowHeight) + 1 }

var (
	firstPageRows = rowsBelow(firstTableTop)
	nextPageRows  = rowsBelow(nextTableTop)
)

// pageCount is exact because every page holds a fixed number of rows.
func pageCount(lines int) int {
	if lines <= firstPageRows {
		return 1
	}
	rest := lines - firstPageRows
	return 1 + (rest+nextPageRows-1)/nextPageRows
}

// StatementWriter lays out a bank statement one row at a time.
type StatementWriter struct {
	pdf        *gopdf.GoPdf
	out        io.Writer
	h          StatementHeader
	pageNo     int
	totalPages int
	y          float64 // baseline of the next row
	rowsLeft   int
	written    int
	err        error // first drawing error; checked by Add and Close
}

// NewStatement starts the document and draws the first page header.
func NewStatement(out io.Writer, h StatementHeader) (*StatementWriter, error) {
	p := &gopdf.GoPdf{}
	p.Start(gopdf.Config{PageSize: *gopdf.PageSizeA4, Unit: gopdf.UnitPT})
	if err := p.AddTTFFontData(fontRegular, goregular.TTF); err != nil {
		return nil, fmt.Errorf("pdf: load regular font: %w", err)
	}
	if err := p.AddTTFFontData(fontBold, gobold.TTF); err != nil {
		return nil, fmt.Errorf("pdf: load bold font: %w", err)
	}
	p.SetInfo(gopdf.PdfInfo{
		Title:        fmt.Sprintf("Statement %s %s to %s", h.AccountNumber, isoDate(h.From), isoDate(h.To)),
		Author:       h.BankName,
		Producer:     "secure-statement-delivery",
		CreationDate: h.GeneratedAt,
	})

	s := &StatementWriter{pdf: p, out: out, h: h, totalPages: pageCount(h.TransactionCount)}
	s.startPage()
	if s.err != nil {
		return nil, s.err
	}
	return s, nil
}

// Add appends one transaction, starting a new page when the current one is full.
func (s *StatementWriter) Add(l StatementLine) error {
	if s.err != nil {
		return s.err
	}
	if s.written >= s.h.TransactionCount {
		return fmt.Errorf("pdf: more lines than the %d declared in the header", s.h.TransactionCount)
	}
	if s.rowsLeft == 0 {
		s.drawFooter()
		s.startPage()
	}
	if s.written%2 == 1 {
		s.fillRect(margin, s.y-rowHeight+4, pageWidth-2*margin, rowHeight, 0.96)
	}
	s.text(colDate, s.y, fontRegular, fontSize, l.Date.Format("02 Jan 2006"))
	s.text(colDescription, s.y, fontRegular, fontSize, s.truncate(fontRegular, fontSize, l.Description, descriptionWidth))
	s.textRight(colAmountRight, s.y, fontRegular, fontSize, formatAmount(l.Amount))
	s.textRight(colBalanceRight, s.y, fontRegular, fontSize, formatAmount(l.Balance))
	s.y += rowHeight
	s.rowsLeft--
	s.written++
	return s.err
}

// Close finishes the last page and writes the document to out.
func (s *StatementWriter) Close() error {
	if s.err != nil {
		return s.err
	}
	if s.written != s.h.TransactionCount {
		return fmt.Errorf("pdf: wrote %d lines, header declared %d", s.written, s.h.TransactionCount)
	}
	if s.written == 0 {
		s.text(colDescription, s.y, fontRegular, fontSize, "No transactions in this period.")
	}
	s.drawFooter()
	if s.err != nil {
		return s.err
	}
	if _, err := s.pdf.WriteTo(s.out); err != nil {
		return fmt.Errorf("pdf: write document: %w", err)
	}
	return nil
}

func (s *StatementWriter) startPage() {
	s.pdf.AddPage()
	s.pageNo++

	top := nextTableTop
	s.rowsLeft = nextPageRows
	if s.pageNo == 1 {
		s.drawFirstPageHeader()
		top = firstTableTop
		s.rowsLeft = firstPageRows
	} else {
		s.text(margin, margin+10, fontBold, 11, s.h.BankName)
		s.textRight(pageWidth-margin, margin+10, fontRegular, 9,
			fmt.Sprintf("Account %s  |  %s to %s", s.h.AccountNumber, displayDate(s.h.From), displayDate(s.h.To)))
		s.line(margin, margin+20, pageWidth-margin, margin+20, 0.5, 0.6)
	}
	s.drawTableHeader(top)
	s.y = top + firstRowOffset
}

func (s *StatementWriter) drawFirstPageHeader() {
	h := s.h
	y := margin + 14
	s.text(margin, y, fontBold, 16, h.BankName)
	s.textRight(pageWidth-margin, y, fontBold, 13, "Account Statement")
	y += 14
	s.textRight(pageWidth-margin, y, fontRegular, 9, "Generated "+h.GeneratedAt.UTC().Format("02 Jan 2006 15:04 UTC"))
	y += 12
	s.line(margin, y, pageWidth-margin, y, 0.8, 0.3)

	// Account details on the left, period summary in a shaded box on the right.
	y += 22
	left := [][2]string{
		{"Account holder", h.HolderName},
		{"Account number", h.AccountNumber},
		{"Account type", titleCase(h.AccountType)},
		{"Currency", h.Currency},
		{"Statement period", displayDate(h.From) + " to " + displayDate(h.To)},
	}
	right := [][2]string{
		{"Opening balance", formatAmount(h.OpeningBalance)},
		{"Total credits", formatAmount(h.TotalCredits)},
		{"Total debits", formatAmount(h.TotalDebits)},
		{"Closing balance", formatAmount(h.ClosingBalance)},
		{"Transactions", fmt.Sprintf("%d", h.TransactionCount)},
	}
	summaryX := pageWidth/2 + 30
	s.fillRect(summaryX-10, y-16, pageWidth-margin-summaryX+10, float64(len(right))*16+12, 0.95)
	for i := range left {
		ry := y + float64(i)*16
		s.text(margin, ry, fontBold, 9, left[i][0])
		s.text(margin+90, ry, fontRegular, 9, s.truncate(fontRegular, 9, left[i][1], summaryX-margin-110))
		s.text(summaryX, ry, fontBold, 9, right[i][0])
		font := fontRegular
		if right[i][0] == "Closing balance" {
			font = fontBold
		}
		s.textRight(pageWidth-margin-8, ry, font, 9, right[i][1])
	}
}

func (s *StatementWriter) drawTableHeader(top float64) {
	s.fillRect(margin, top, pageWidth-2*margin, rowHeight+2, 0.85)
	y := top + rowHeight - 3
	s.text(colDate, y, fontBold, fontSize, "Date")
	s.text(colDescription, y, fontBold, fontSize, "Description")
	s.textRight(colAmountRight, y, fontBold, fontSize, "Amount ("+s.h.Currency+")")
	s.textRight(colBalanceRight, y, fontBold, fontSize, "Balance ("+s.h.Currency+")")
}

func (s *StatementWriter) drawFooter() {
	s.line(margin, footerY-12, pageWidth-margin, footerY-12, 0.5, 0.6)
	s.text(margin, footerY, fontRegular, 7.5,
		"Account "+s.h.AccountNumber+"  |  Confidential: this statement is intended for the account holder only.")
	s.textRight(pageWidth-margin, footerY, fontRegular, 7.5, fmt.Sprintf("Page %d of %d", s.pageNo, s.totalPages))
}

// --- drawing helpers; they record the first error and become no-ops after it ---

func (s *StatementWriter) setFont(font string, size float64) {
	if s.err == nil {
		s.err = s.pdf.SetFont(font, "", size)
	}
}

// text draws str with its baseline at y.
func (s *StatementWriter) text(x, y float64, font string, size float64, str string) {
	s.setFont(font, size)
	if s.err != nil {
		return
	}
	s.pdf.SetXY(x, y)
	s.err = s.pdf.Text(str)
}

// textRight draws str so that it ends at xRight.
func (s *StatementWriter) textRight(xRight, y float64, font string, size float64, str string) {
	s.text(xRight-s.width(font, size, str), y, font, size, str)
}

func (s *StatementWriter) width(font string, size float64, str string) float64 {
	s.setFont(font, size)
	if s.err != nil {
		return 0
	}
	w, err := s.pdf.MeasureTextWidth(str)
	if err != nil {
		s.err = err
	}
	return w
}

// truncate shortens str with an ellipsis so it fits within maxWidth.
func (s *StatementWriter) truncate(font string, size float64, str string, maxWidth float64) string {
	if s.width(font, size, str) <= maxWidth {
		return str
	}
	runes := []rune(str)
	for len(runes) > 0 && s.err == nil {
		runes = runes[:len(runes)-1]
		candidate := strings.TrimRight(string(runes), " ") + "..."
		if s.width(font, size, candidate) <= maxWidth {
			return candidate
		}
	}
	return ""
}

func (s *StatementWriter) fillRect(x, y, w, h, gray float64) {
	if s.err != nil {
		return
	}
	s.pdf.SetGrayFill(gray)
	s.pdf.RectFromUpperLeftWithStyle(x, y, w, h, "F")
	s.pdf.SetGrayFill(0) // gopdf uses the fill colour for text too
}

func (s *StatementWriter) line(x1, y1, x2, y2, width, gray float64) {
	if s.err != nil {
		return
	}
	s.pdf.SetLineWidth(width)
	s.pdf.SetGrayStroke(gray)
	s.pdf.Line(x1, y1, x2, y2)
	s.pdf.SetGrayStroke(0)
}

// formatAmount adds thousands separators to a decimal string: "-1234567.8" -> "-1,234,567.80".
func formatAmount(v string) string {
	v = strings.TrimSpace(v)
	sign := ""
	if strings.HasPrefix(v, "-") {
		sign, v = "-", v[1:]
	}
	whole, frac, _ := strings.Cut(v, ".")
	if whole == "" {
		whole = "0"
	}
	frac = (frac + "00")[:2]
	var b strings.Builder
	for i, c := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(c)
	}
	if sign == "-" && strings.Trim(whole+frac, "0") == "" {
		sign = ""
	}
	return sign + b.String() + "." + frac
}

func displayDate(t time.Time) string { return t.Format("02 Jan 2006") }
func isoDate(t time.Time) string     { return t.Format(time.DateOnly) }

func titleCase(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
