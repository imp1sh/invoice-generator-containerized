package main

// The EPC QR code (GiroCode) on an invoice, end to end: what the operator
// is told when there is none, and which documents carry one.

import (
	"bytes"
	"compress/zlib"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// withBank adds a bank account to the fixture company.yaml.
func withBank(t *testing.T, data, iban string) {
	t.Helper()
	path := filepath.Join(data, "company.yaml")
	company := readFile(t, path)
	if !strings.Contains(company, "  vat_id: DE123456789\n") {
		t.Fatalf("unexpected fixture:\n%s", company)
	}
	company = strings.Replace(company, "  vat_id: DE123456789\n",
		"  vat_id: DE123456789\n  bank:\n    iban: \""+iban+"\"\n    bic: COBADEFFXXX\n", 1)
	if err := os.WriteFile(path, []byte(company), 0600); err != nil {
		t.Fatal(err)
	}
}

// hasQRCode reports whether the PDF carries the EPC QR code: a filled path
// of many rectangles (m, three l, h), which nothing else in an invoice is.
func hasQRCode(t *testing.T, pdf []byte) bool {
	t.Helper()
	path := regexp.MustCompile(`(?:[\d.]+ [\d.]+ m\n(?:[\d.]+ [\d.]+ l\n){3}h\n){100,}f\n`)
	for _, m := range regexp.MustCompile(`(?s)stream\r?\n(.*?)\r?\nendstream`).FindAllSubmatch(pdf, -1) {
		zr, err := zlib.NewReader(bytes.NewReader(m[1]))
		if err != nil {
			continue
		}
		if data, err := io.ReadAll(zr); err == nil && path.Match(data) {
			return true
		}
	}
	return false
}

// An invoice that cannot have a code because of its bank data says so;
// when the document is the reason, or the operator opted out, it is silent.
func TestCLIEPCQRNote(t *testing.T) {
	const noCode = "no EPC QR code"
	dryRun := func(t *testing.T, dir string, env []string, definition string) string {
		t.Helper()
		_, stderr, code := runEnv(t, dir, env, "issue", "--dry-run", "-fpdf", definition)
		if code != 0 {
			t.Fatalf("dry run failed (%d): %s", code, stderr)
		}
		return stderr
	}

	t.Run("no IBAN", func(t *testing.T) {
		dir, data, env := setupDataDir(t)
		writeDefinition(t, data, "hosting", hostingInvoice)
		if stderr := dryRun(t, dir, env, "hosting"); !strings.Contains(stderr, "Note: hosting.yaml: no EPC QR code: company.bank.iban is not set") {
			t.Errorf("stderr: %q", stderr)
		}
	})
	t.Run("a mistyped IBAN", func(t *testing.T) {
		dir, data, env := setupDataDir(t)
		withBank(t, data, "DE89 3704 0044 0532 0130 01")
		writeDefinition(t, data, "hosting", hostingInvoice)
		if stderr := dryRun(t, dir, env, "hosting"); !strings.Contains(stderr, noCode) || !strings.Contains(stderr, "check digits") {
			t.Errorf("stderr: %q", stderr)
		}
	})
	t.Run("a valid IBAN needs no note", func(t *testing.T) {
		dir, data, env := setupDataDir(t)
		withBank(t, data, "DE89 3704 0044 0532 0130 00")
		writeDefinition(t, data, "hosting", hostingInvoice)
		if stderr := dryRun(t, dir, env, "hosting"); strings.Contains(stderr, noCode) {
			t.Errorf("stderr: %q", stderr)
		}
	})
	t.Run("silent where there can be no code", func(t *testing.T) {
		dir, data, env := setupDataDir(t) // no IBAN: the only reason a note would appear
		writeDefinition(t, data, "optout", "epc_qr: false\n"+hostingInvoice)
		writeDefinition(t, data, "offer", "kind: offer\n"+hostingInvoice)
		writeDefinition(t, data, "dollars", "currency: USD\n"+hostingInvoice)
		for _, definition := range []string{"optout", "offer", "dollars"} {
			if stderr := dryRun(t, dir, env, definition); strings.Contains(stderr, noCode) {
				t.Errorf("%s: stderr %q", definition, stderr)
			}
		}
	})
}

// Which issued PDFs carry the code: every invoice, unless a definition or
// the company file opts out — and never an offer.
func TestCLIIssuedInvoicesCarryTheEPCQRCode(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	withBank(t, data, "DE89 3704 0044 0532 0130 00")
	// Different items, so the duplicate-content guard has nothing to say.
	writeDefinition(t, data, "standard", hostingInvoice)
	writeDefinition(t, data, "optout", "epc_qr: false\ncustomer: acme\nitems:\n  - product: hosting\n    quantity: 2\n")
	writeDefinition(t, data, "offer", "kind: offer\ncustomer: acme\nitems:\n  - product: hosting\n    quantity: 3\n")
	mustRun(t, dir, env, "issue", "-fpdf", "standard", "optout", "offer")

	pdfOf := func(number string) []byte {
		t.Helper()
		return []byte(readFile(t, outFile(t, data, "*"+number+".pdf")))
	}
	if !hasQRCode(t, pdfOf(num("inv", 1))) {
		t.Error("an invoice carries the EPC QR code by default")
	}
	if hasQRCode(t, pdfOf(num("inv", 2))) {
		t.Error("epc_qr: false in the definition must leave it out")
	}
	if hasQRCode(t, pdfOf(num("off", 1))) {
		t.Error("an offer is not paid: no code")
	}

	// The company file switches it off for every invoice, a definition
	// switches it back on for one.
	appendCompany(t, data, "epc_qr: false\n")
	writeDefinition(t, data, "company-off", "customer: acme\nitems:\n  - product: hosting\n    quantity: 4\n")
	writeDefinition(t, data, "back-on", "epc_qr: true\ncustomer: acme\nitems:\n  - product: hosting\n    quantity: 5\n")
	mustRun(t, dir, env, "issue", "-fpdf", "company-off", "back-on")
	if hasQRCode(t, pdfOf(num("inv", 3))) {
		t.Error("epc_qr: false in company.yaml applies to every invoice")
	}
	if !hasQRCode(t, pdfOf(num("inv", 4))) {
		t.Error("a definition's epc_qr: true wins over the company file")
	}
}
