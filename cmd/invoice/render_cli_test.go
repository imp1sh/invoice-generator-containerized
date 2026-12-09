package main

// In-process tests of renderDocument: how files are written, whatever
// command asked for them.

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
	"github.com/imp1sh/invoice-generator-containerized/internal/render"
)

// testDocument is a complete, valid invoice with an e-invoice seller id.
func testDocument() (*config.Config, *locale.Locale) {
	cfg := &config.Config{
		Language: "en",
		Currency: "EUR",
		Company:  config.Company{Name: "Test GmbH", VatID: "DE123456789", Address: "Street 1", ZIP: "12345", City: "Berlin", Country: "DE"},
		Customer: config.Customer{Name: "Acme Corp", Address: "Road 1", ZIP: "54321", City: "Munich", Country: "DE"},
		Invoice:  config.InvInfo{Number: "inv-2026-001", Date: "2026-12-09", DueDate: "2026-12-23"},
		Items:    []config.Item{{Description: "Work", Quantity: 1, Price: 10}},
		PayTerms: "Payable within 14 days.",
	}
	return cfg, locale.Resolve(cfg.Language, locale.Formatting{})
}

func TestRenderZugferdKeepsHTMLTemplateRenderer(t *testing.T) {
	if render.FindChrome() == "" {
		t.Skip("Chrome is not available")
	}
	dir := t.TempDir()
	custom := filepath.Join(dir, "custom.html")
	if err := os.WriteFile(custom, []byte(`<html><body>HTML TEMPLATE {{.CompanyName}}</body></html>`), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "zugferd.pdf")
	arg := out
	if runtime.GOOS != "windows" {
		// The OS resolves "ro/link/.." through the symlink to dir/a, while
		// lexical cleaning gives the read-only ro: every step must agree
		// with the OS.
		ro := filepath.Join(dir, "ro")
		for _, d := range []string{filepath.Join(dir, "a", "b"), ro} {
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(filepath.Join(dir, "a", "b"), filepath.Join(ro, "link")); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(ro, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(ro, 0700) })
		arg = filepath.Join(ro, "link") + "/../zugferd.pdf"
		out = filepath.Join(dir, "a", "zugferd.pdf")
	}
	cfg, loc := testDocument()
	res, err := renderDocument(cfg, config.DocInvoice, loc, renderOptions{Output: arg, Template: custom, Zugferd: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Chrome {
		t.Fatal("expected the HTML template renderer with the e-invoice")
	}
	pdfCtx := readFacturXPDF(t, out)
	catalog, err := pdfCtx.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	// Chrome 154+ tags PDFs unless told not to, which bloats invoices.
	if _, tagged := catalog.Find("StructTreeRoot"); tagged {
		t.Fatal("Chrome output must stay an untagged PDF")
	}
}

// Only a missing browser may fall back to the built-in renderer; a
// failing Chrome is an error and leaves earlier files untouched.
func TestRenderChromeFailureIsAnError(t *testing.T) {
	t.Setenv("INVOICE_CHROME", binPath) // an executable that is not Chrome
	dir := t.TempDir()
	previous := map[string]string{"x.pdf": "previous PDF", "x_factur-x.xml": "<previous/>", "x.yaml": "previous: snapshot\n"}
	for name, content := range previous {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, loc := testDocument()
	_, err := renderDocument(cfg, config.DocInvoice, loc, renderOptions{Output: filepath.Join(dir, "x.pdf"), Zugferd: true})
	if err == nil || !strings.Contains(err.Error(), "rendering PDF via Chrome failed") {
		t.Fatalf("expected the Chrome error, got %v", err)
	}
	for name, content := range previous {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != content {
			t.Errorf("the failed render changed %s: %q, %v", name, got, err)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != len(previous) {
		t.Errorf("the failed render left extra files: %v", entries)
	}
}

func TestRenderOutputsAreOwnerOnlyOnRerun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	requireFonts(t)
	dir := t.TempDir()
	// Files left by an earlier run, or created under a loose umask.
	outputs := []string{"x.pdf", "x.html", "x_factur-x.xml", "x.yaml"}
	for _, name := range outputs {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	cfg, loc := testDocument()
	if _, err := renderDocument(cfg, config.DocInvoice, loc, renderOptions{Output: filepath.Join(dir, "x.pdf"), FPDF: true, Zugferd: true, HTML: true}); err != nil {
		t.Fatal(err)
	}
	for _, name := range outputs {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0600 {
			t.Errorf("%s has mode %o, want 600: it contains customer data", name, perm)
		}
	}
}

func TestRenderOutputThroughSymlinkUpdatesTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on Windows")
	}
	requireFonts(t)
	dir := t.TempDir()
	target := filepath.Join(dir, "archive.pdf")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "latest.pdf")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	cfg, loc := testDocument()
	if _, err := renderDocument(cfg, config.DocInvoice, loc, renderOptions{Output: link, FPDF: true, Zugferd: true}); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the render replaced the symlink (err: %v)", err)
	}
	readFacturXPDF(t, target)
}

// Only ".pdf" is stripped for sidecar names: "x.HTML" gets "x.HTML.html",
// and dotted names keep sidecars of their own.
func TestRenderSidecarsNeverOverwriteThePDF(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	for _, out := range []string{"x.HTML", "Rechnung 2026.001", "Rechnung 2026.002"} {
		cfg, loc := testDocument()
		if _, err := renderDocument(cfg, config.DocInvoice, loc, renderOptions{Output: filepath.Join(dir, out), FPDF: true, Zugferd: true, HTML: true}); err != nil {
			t.Fatalf("%s: %v", out, err)
		}
		pdf, err := os.ReadFile(filepath.Join(dir, out))
		if err != nil || !strings.HasPrefix(string(pdf), "%PDF") {
			t.Fatalf("%s is not the PDF (err %v)", out, err)
		}
		for _, sidecar := range []string{out + ".html", out + "_factur-x.xml", out + ".yaml"} {
			if _, err := os.Stat(filepath.Join(dir, sidecar)); err != nil {
				t.Errorf("missing sidecar: %v", err)
			}
		}
	}
}

// The default name carries the issue date, so a resumed issue writes
// the same file.
func TestRenderDefaultNameUsesTheIssueDate(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	cfg, loc := testDocument()
	res, err := renderDocument(cfg, config.DocInvoice, loc, renderOptions{OutDir: dir, FPDF: true})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "20261209_Test_GmbH_Rechnung_inv-2026-001.pdf"); res.PDF != want {
		t.Errorf("PDF name %s, want %s", res.PDF, want)
	}
}

func TestRenderRefusesAnEInvoiceOnAnOffer(t *testing.T) {
	cfg, loc := testDocument()
	_, err := renderDocument(cfg, config.DocQuote, loc, renderOptions{Output: filepath.Join(t.TempDir(), "o.pdf"), FPDF: true, Zugferd: true})
	if err == nil || !strings.Contains(err.Error(), "refusing to attach an e-invoice") {
		t.Fatalf("an offer with an e-invoice must be refused, got %v", err)
	}
}

func TestLineDiff(t *testing.T) {
	got := lineDiff("a\nb\nc\n", "a\nB\nc\nd\n")
	want := "  - b\n  + B\n  + d\n"
	if got != want {
		t.Errorf("lineDiff:\n%q\nwant\n%q", got, want)
	}
	if lineDiff("same\n", "same\n") != "  (no line changes)\n" {
		t.Error("identical texts")
	}
}

func TestDefinitionID(t *testing.T) {
	cases := []struct {
		cfg     config.Config
		name    string
		want    string
		wantErr bool
	}{
		{config.Config{}, "acme-hosting.yaml", "acme-hosting", false},
		{config.Config{ID: "kept"}, "renamed.yaml", "kept", false},
		{config.Config{Schedule: &config.Schedule{ID: "legacy"}}, "x.yaml", "legacy", false},
		{config.Config{ID: "a", Schedule: &config.Schedule{ID: "b"}}, "x.yaml", "", true},
		{config.Config{}, "with space.yaml", "", true},
		{config.Config{ID: "../up"}, "x.yaml", "", true},
	}
	for _, c := range cases {
		got, err := definitionID(&c.cfg, c.name)
		if (err != nil) != c.wantErr || got != c.want {
			t.Errorf("definitionID(%+v, %q) = %q, %v", c.cfg.ID, c.name, got, err)
		}
	}
}

func TestParsePeriodKey(t *testing.T) {
	for key, want := range map[string]string{
		"2026-12-09": "2026-12-09",
		"2026-12":    "2026-12-01",
		"2026":       "2026-01-01",
		"2026-Q4":    "2026-10-01",
		"2026-W01":   "2025-12-29",
	} {
		got, err := parsePeriodKey(key)
		if err != nil || got.Format("2006-01-02") != want {
			t.Errorf("parsePeriodKey(%q) = %v, %v; want %s", key, got, err, want)
		}
	}
	if _, err := parsePeriodKey("someday"); err == nil {
		t.Error("an unknown key must fail")
	}
}
