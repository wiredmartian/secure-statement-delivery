package pdf

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestFormatAmount(t *testing.T) {
	for in, want := range map[string]string{
		"0": "0.00", "5": "5.00", "12.5": "12.50", "-3.10": "-3.10", "1234": "1,234.00",
		"-1234567.89": "-1,234,567.89", "100000": "100,000.00", "-0.00": "0.00", "999.999": "999.99",
	} {
		if got := formatAmount(in); got != want {
			t.Errorf("formatAmount(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLayoutCapacity(t *testing.T) {
	if firstPageRows != 40 || nextPageRows != 48 {
		t.Fatalf("rows per page changed: first=%d next=%d", firstPageRows, nextPageRows)
	}
}

func TestPageCountMatchesPagesWritten(t *testing.T) {
	for _, n := range []int{0, 1, firstPageRows, firstPageRows + 1, firstPageRows + nextPageRows, firstPageRows + nextPageRows + 1, 1000} {
		var buf bytes.Buffer
		s := writeStatement(t, &buf, n, "Payment")
		if got := s.pdf.GetNumberOfPages(); got != pageCount(n) {
			t.Errorf("%d lines: wrote %d pages, pageCount says %d", n, got, pageCount(n))
		}
		if !bytes.HasPrefix(buf.Bytes(), []byte("%PDF-")) || !bytes.Contains(buf.Bytes(), []byte("%%EOF")) {
			t.Errorf("%d lines: output is not a complete PDF", n)
		}
	}
}

func TestUnusualTextDoesNotFail(t *testing.T) {
	var buf bytes.Buffer
	writeStatement(t, &buf, 3, "Café € – 日本 (ref) \\ "+strings.Repeat("very long ", 30))
}

func TestTruncateFitsWidth(t *testing.T) {
	var buf bytes.Buffer
	s := writeStatement(t, &buf, 0, "")
	long := strings.Repeat("A very long transaction description ", 4)
	got := s.truncate(fontRegular, fontSize, long, descriptionWidth)
	if !strings.HasSuffix(got, "...") || s.width(fontRegular, fontSize, got) > descriptionWidth {
		t.Fatalf("truncate: %q", got)
	}
	if s.truncate(fontRegular, fontSize, "short", descriptionWidth) != "short" {
		t.Fatal("short text must be unchanged")
	}
}

func TestCloseRejectsLineCountMismatch(t *testing.T) {
	var buf bytes.Buffer
	s, err := NewStatement(&buf, StatementHeader{TransactionCount: 2})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Add(StatementLine{Date: time.Now(), Amount: "1", Balance: "1"})
	if err := s.Close(); err == nil {
		t.Fatal("expected error when fewer lines than declared")
	}
}

func writeStatement(t *testing.T, buf *bytes.Buffer, n int, desc string) *StatementWriter {
	t.Helper()
	from := time.Date(2026, 5, 22, 0, 0, 0, 0, time.UTC)
	s, err := NewStatement(buf, StatementHeader{
		BankName: "Test Bank", HolderName: "Demo User", AccountNumber: "62012345678",
		AccountType: "current", Currency: "ZAR", From: from, To: from.AddDate(0, 6, -1),
		GeneratedAt: time.Now(), OpeningBalance: "1000", TotalCredits: "500", TotalDebits: "-200",
		ClosingBalance: "1300", TransactionCount: n,
	})
	if err != nil {
		t.Fatal(err)
	}
	for i := range n {
		if err := s.Add(StatementLine{Date: from.AddDate(0, 0, i%180), Description: fmt.Sprintf("%s %d", desc, i), Amount: "-12.34", Balance: "987.66"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return s
}
