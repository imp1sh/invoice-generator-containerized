package render

import (
	"html"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
)

func sampleConfig() *config.Config {
	return &config.Config{
		Language: "en",
		Color:    "#5B9BD5",
		Currency: "EUR",
		Company: config.Company{
			Name:    "Test GmbH",
			Address: "Main St 1",
			ZIP:     "12345",
			City:    "Berlin",
			Email:   "info@test.de",
			Phone:   "+49 30 123456",
			Website: "https://test.de",
			VatID:   "DE123456789",
			Bank:    config.BankInfo{Name: "Test Bank", IBAN: "DE89370400440532013000", BIC: "COBADEFFXXX"},
		},
		Customer: config.Customer{
			Name:    "Client GmbH",
			Contact: "Jane Doe",
			Email:   "jane@client.de",
			Address: "Client Rd 42",
			ZIP:     "54321",
			City:    "Munich",
			Country: "DE",
			VatID:   "DE987654321",
		},
		Invoice: config.InvInfo{
			Number:     "2026-001",
			Date:       "01.03.2026",
			DueDate:    "15.03.2026",
			ValidUntil: "31.03.2026",
			Status:     "SENT",
		},
		Items: []config.Item{
			{Description: "Web Development", Details: "Landing page", Quantity: 10, Unit: "hours", Price: 85.00},
			{Description: "Server Maintenance", Quantity: 1, Unit: "flat", Price: 150.00},
		},
		VAT:      config.VATConfig{Liable: true, Rate: 19.0},
		Notes:    "Thank you.",
		PayTerms: "Payable within 14 days.",
	}
}

func resolveLoc(cfg *config.Config) *locale.Locale { return cfg.Locale() }

// format.currency_symbol belongs to its document: a second document in
// the same process prints the standard symbol again (B12).
func TestCurrencySymbolStaysWithItsDocument(t *testing.T) {
	custom := sampleConfig()
	custom.Formatting.CurrencySymbol = "Euro"
	plain := sampleConfig()

	d := PrepareTplData(custom, resolveLoc(custom), config.DocInvoice)
	if d.GrossTotal != "Euro1,190.00" || d.Rows[0].Amt != "Euro850.00" {
		t.Errorf("the document with the override prints %q / %q", d.GrossTotal, d.Rows[0].Amt)
	}
	d = PrepareTplData(plain, resolveLoc(plain), config.DocInvoice)
	if d.GrossTotal != "€1,190.00" || d.Rows[0].Amt != "€850.00" {
		t.Errorf("a later document prints %q / %q, want the standard symbol", d.GrossTotal, d.Rows[0].Amt)
	}
}

// The EPC QR code reaches the template as an inline SVG with its caption,
// and only for a document that can have one.
func TestPrepareTplDataCarriesTheEPCQRCode(t *testing.T) {
	cfg := sampleConfig()
	d := PrepareTplData(cfg, resolveLoc(cfg), config.DocInvoice)
	if !strings.HasPrefix(string(d.EPCQR), "<svg ") || !strings.HasSuffix(string(d.EPCQR), "</svg>") {
		t.Fatalf("EPCQR = %.80q, want an SVG", d.EPCQR)
	}
	if want := locale.Get("en").Labels.EPCQR; want == "" || d.EPCQRLabel != want {
		t.Errorf("EPCQRLabel = %q, want %q", d.EPCQRLabel, want)
	}

	no := false
	for name, mutate := range map[string]func(*config.Config){
		"epc_qr: false":   func(c *config.Config) { c.EPCQR = &no },
		"not in EUR":      func(c *config.Config) { c.Currency = "USD" },
		"without an IBAN": func(c *config.Config) { c.Company.Bank.IBAN = "" },
		"already paid":    func(c *config.Config) { c.Invoice.Status = "PAID" },
	} {
		cfg := sampleConfig()
		mutate(cfg)
		if d := PrepareTplData(cfg, resolveLoc(cfg), config.DocInvoice); d.EPCQR != "" || d.EPCQRLabel != "" {
			t.Errorf("%s: the template data still has a QR code", name)
		}
	}
	if d := PrepareTplData(cfg, resolveLoc(cfg), config.DocQuote); d.EPCQR != "" {
		t.Error("an offer is not paid: no QR code")
	}
}

func TestDefaultTemplatePlacesTheEPCQRCode(t *testing.T) {
	render := func(mutate func(*config.Config)) string {
		t.Helper()
		cfg := sampleConfig()
		cfg.PayTerms = "Payable within 14 days."
		mutate(cfg)
		page, err := HTML(cfg, resolveLoc(cfg), config.DocInvoice, "", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return page
	}
	no := false

	// The code stands in the summary row, before (left of) the totals box.
	page := render(func(*config.Config) {})
	start, box := strings.Index(page, `<div class="sum-area">`), strings.Index(page, `<div class="sum">`)
	if start < 0 || box < start {
		t.Fatal("the page has no summary row")
	}
	for _, want := range []string{`<div class="epc">`, `<svg `, "Scan with your banking app (EPC QR)"} {
		if !strings.Contains(page[start:box], want) {
			t.Errorf("the summary row lacks %q before the totals box", want)
		}
	}
	// The payment sentence stays where it was.
	if !strings.Contains(page, `<div class="pay-note">Payable within 14 days.`) {
		t.Error("the page lacks the payment sentence")
	}

	page = render(func(c *config.Config) { c.EPCQR = &no })
	if strings.Contains(page, `<div class="epc">`) || !strings.Contains(page, `<div class="sum">`) {
		t.Error("with epc_qr: false the summary row is the totals box alone")
	}
	// The code does not depend on payment terms.
	page = render(func(c *config.Config) { c.PayTerms, c.PayMethod = "", "" })
	if !strings.Contains(page, `<div class="epc">`) || strings.Contains(page, `<div class="pay-note">`) {
		t.Error("without payment terms: the code, and no payment sentence")
	}
}

// The language attribute is the language, however it was written.
func TestHTMLLangIsNormalized(t *testing.T) {
	for language, want := range map[string]string{"EN_us": "en", "de-DE": "de", "": "de"} {
		cfg := sampleConfig()
		cfg.Language = language
		page, err := HTML(cfg, resolveLoc(cfg), config.DocInvoice, "", t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(page, `<html lang="`+want+`">`) {
			t.Errorf("language %q: the page lacks lang=%q", language, want)
		}
	}
}

func TestPrepareTplDataTotals(t *testing.T) {
	cfg := sampleConfig()
	loc := resolveLoc(cfg)
	d := PrepareTplData(cfg, loc, config.DocInvoice)

	if !d.HasVAT {
		t.Error("expected HasVAT to be true")
	}
	if d.Subtotal != "€1,000.00" {
		t.Errorf("Subtotal = %q, want %q", d.Subtotal, "€1,000.00")
	}
	if d.GrossTotal != "€1,190.00" {
		t.Errorf("GrossTotal = %q, want %q", d.GrossTotal, "€1,190.00")
	}
	if len(d.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(d.Rows))
	}
	if d.Rows[0].Amt != "€850.00" {
		t.Errorf("row 0 amount = %q, want %q", d.Rows[0].Amt, "€850.00")
	}
	if !d.HasBank {
		t.Error("expected HasBank to be true (IBAN set)")
	}
	if d.Title != "Invoice" {
		t.Errorf("expected invoice title, got %q", d.Title)
	}
	if d.DueDate == "" {
		t.Error("expected due date to be set for an invoice")
	}
}

func TestPrepareTplDataAddressBlocks(t *testing.T) {
	cfg := sampleConfig()
	cfg.Company.Country = "DE"
	loc := resolveLoc(cfg)
	d := PrepareTplData(cfg, loc, config.DocInvoice)

	// sampleConfig uses Language: "en", so the country resolves to its
	// English display name.
	wantCompany := []string{"Main St 1", "12345 Berlin", "Germany"}
	if !reflect.DeepEqual(d.CompanyAddrLines, wantCompany) {
		t.Errorf("CompanyAddrLines = %#v, want %#v", d.CompanyAddrLines, wantCompany)
	}

	// Customer address (Country: "DE") must appear as three separate
	// lines (Street / ZIP City / Country) within CustLines, not merged
	// onto one line — and the country must be shown even though it
	// matches the seller's country (both sender and recipient always
	// get the full ISO-style block).
	joined := strings.Join(d.CustLines, "|")
	if !strings.Contains(joined, "Client Rd 42|54321 Munich|Germany") {
		t.Errorf("expected a clean 3-line customer address block, got CustLines=%#v", d.CustLines)
	}
}

func TestPrepareTplDataQuoteUsesValidUntil(t *testing.T) {
	cfg := sampleConfig()
	loc := resolveLoc(cfg)
	d := PrepareTplData(cfg, loc, config.DocQuote)

	if d.Title != "Quote" {
		t.Errorf("expected quote title, got %q", d.Title)
	}
	if d.LB.DueDate != "Valid Until" {
		t.Errorf("expected LB.DueDate swapped to 'Valid Until' label, got %q", d.LB.DueDate)
	}
	wantDate := loc.FormatDate(cfg.Invoice.ValidUntil)
	if d.DueDate != wantDate {
		t.Errorf("expected quote date value from ValidUntil (%q), got %q", wantDate, d.DueDate)
	}
}

func TestPrepareTplDataQuoteFallsBackToDueDate(t *testing.T) {
	cfg := sampleConfig()
	cfg.Invoice.ValidUntil = ""
	loc := resolveLoc(cfg)
	d := PrepareTplData(cfg, loc, config.DocQuote)

	wantDate := loc.FormatDate(cfg.Invoice.DueDate)
	if d.DueDate != wantDate {
		t.Errorf("expected quote to fall back to DueDate (%q) when ValidUntil is empty, got %q", wantDate, d.DueDate)
	}
}

func TestPrepareTplDataNoVAT(t *testing.T) {
	cfg := sampleConfig()
	cfg.VAT = config.VATConfig{Liable: false}
	loc := resolveLoc(cfg)
	d := PrepareTplData(cfg, loc, config.DocInvoice)
	if d.HasVAT {
		t.Error("expected HasVAT to be false when not VAT liable")
	}
	if d.GrossTotal != d.Subtotal {
		t.Errorf("without VAT, gross (%q) should equal subtotal (%q)", d.GrossTotal, d.Subtotal)
	}
}

func TestPrepareTplDataStatusClasses(t *testing.T) {
	cases := map[string]string{"PAID": "paid", "OVERDUE": "overdue", "DRAFT": "draft", "SENT": "", "": ""}
	for status, want := range cases {
		cfg := sampleConfig()
		cfg.Invoice.Status = status
		loc := resolveLoc(cfg)
		d := PrepareTplData(cfg, loc, config.DocInvoice)
		if d.StatusClass != want {
			t.Errorf("status %q => class %q, want %q", status, d.StatusClass, want)
		}
	}
}

func TestLoadTemplateSrcPriority(t *testing.T) {
	dir := t.TempDir()

	src, err := loadTemplateSrc("", dir)
	if err != nil {
		t.Fatalf("loadTemplateSrc failed: %v", err)
	}
	if src != defaultTemplateHTML {
		t.Error("expected embedded default template when none provided")
	}

	localTpl := filepath.Join(dir, "template.html")
	if err := os.WriteFile(localTpl, []byte("<html>LOCAL</html>"), 0600); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	src, err = loadTemplateSrc("", dir)
	if err != nil {
		t.Fatalf("loadTemplateSrc failed: %v", err)
	}
	if src != "<html>LOCAL</html>" {
		t.Errorf("expected local template.html to be used, got %q", src)
	}

	explicit := filepath.Join(dir, "custom.html")
	if err := os.WriteFile(explicit, []byte("<html>EXPLICIT</html>"), 0600); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	src, err = loadTemplateSrc(explicit, dir)
	if err != nil {
		t.Fatalf("loadTemplateSrc failed: %v", err)
	}
	if src != "<html>EXPLICIT</html>" {
		t.Errorf("expected explicit template to be used, got %q", src)
	}

	if _, err := loadTemplateSrc(filepath.Join(dir, "missing.html"), dir); err == nil {
		t.Error("expected error for missing explicit template path")
	}
}

func TestHTMLProducesValidOutput(t *testing.T) {
	cfg := sampleConfig()
	loc := resolveLoc(cfg)
	dir := t.TempDir()

	html, err := HTML(cfg, loc, config.DocInvoice, "", dir)
	if err != nil {
		t.Fatalf("HTML failed: %v", err)
	}
	for _, want := range []string{"Test GmbH", "Client GmbH", "Web Development", "€1,190.00"} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered HTML missing expected content %q", want)
		}
	}
	if strings.Contains(html, "{{") || strings.Contains(html, "}}") {
		t.Error("rendered HTML still contains unresolved template directives")
	}
}

func TestHTMLBodyHasNoInlineFooter(t *testing.T) {
	// The repeating footer is now rendered by Chrome's native
	// Page.printToPDF footerTemplate (see FromTemplate), not baked into
	// the document body — verify it stays that way.
	cfg := sampleConfig()
	loc := resolveLoc(cfg)
	dir := t.TempDir()

	html, err := HTML(cfg, loc, config.DocInvoice, "", dir)
	if err != nil {
		t.Fatalf("HTML failed: %v", err)
	}
	if strings.Contains(html, "https://test.de") {
		t.Error("expected the document body to no longer embed footer/contact content")
	}
}

func TestFooterTemplateHTMLHasThreeColumns(t *testing.T) {
	cfg := sampleConfig()
	loc := resolveLoc(cfg)
	data := PrepareTplData(cfg, loc, config.DocInvoice)

	footerHTML, err := footerTemplateHTML(data)
	if err != nil {
		t.Fatalf("footerTemplateHTML failed: %v", err)
	}
	// The footer must surface company/address, website/email/phone, and
	// bank/tax-ID details — matching the reference three-column layout.
	for _, want := range []string{"Test GmbH", "https://test.de", "info@test.de", "+49 30 123456", "Test Bank", "DE89370400440532013000"} {
		if !strings.Contains(html.UnescapeString(footerHTML), want) {
			t.Errorf("footer template missing expected content %q", want)
		}
	}
	if !strings.Contains(footerHTML, `class="pageNumber"`) || !strings.Contains(footerHTML, `class="totalPages"`) {
		t.Error("expected footer template to use Chrome's pageNumber/totalPages placeholders")
	}
}

func TestFooterTemplateHTMLPreservesPlainText(t *testing.T) {
	// html/template may encode "+" as "&#43;"; what matters is the text
	// Chrome displays after decoding entities.
	cfg := sampleConfig()
	loc := resolveLoc(cfg)
	data := PrepareTplData(cfg, loc, config.DocInvoice)

	footerHTML, err := footerTemplateHTML(data)
	if err != nil {
		t.Fatalf("footerTemplateHTML failed: %v", err)
	}
	if !strings.Contains(html.UnescapeString(footerHTML), "+49 30 123456") {
		t.Errorf("expected phone number to display unmangled, got: %s", footerHTML)
	}
}

func TestHTMLEscapesConfigText(t *testing.T) {
	cfg := sampleConfig()
	cfg.Customer.Name = "Müller <Zweigstelle Nord> GmbH"
	cfg.Items[0].Details = `<iframe src="file:///etc/hosts"></iframe>`
	cfg.Company.Name = `A "quoted" & Co`
	out, err := HTML(cfg, resolveLoc(cfg), config.DocInvoice, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "<iframe") || strings.Contains(out, "<Zweigstelle") {
		t.Errorf("config text must be HTML-escaped, got raw markup in: %s", out)
	}
	if !strings.Contains(out, "Müller &lt;Zweigstelle Nord&gt; GmbH") {
		t.Error("expected escaped customer name to be present")
	}
	footer, err := footerTemplateHTML(PrepareTplData(cfg, resolveLoc(cfg), config.DocInvoice))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(footer, `"quoted"`) {
		t.Errorf("footer must escape company name, got: %s", footer)
	}
}

func TestHTMLQuoteUsesQuoteNumberLabel(t *testing.T) {
	cfg := sampleConfig()
	cfg.Language = "de"
	out, err := HTML(cfg, resolveLoc(cfg), config.DocQuote, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "Rechnung Nr.") || !strings.Contains(out, "Angebot Nr.") {
		t.Error("quote must be labelled \"Angebot Nr.\", not \"Rechnung Nr.\"")
	}
}

func TestPrepareTplDataNormalizesColorAndLogoURL(t *testing.T) {
	cfg := sampleConfig()
	cfg.Color = "1F4E79"
	dir := filepath.Join(t.TempDir(), "Firma #2 100%")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg.Logo = filepath.Join(dir, "logo.png")
	if err := os.WriteFile(cfg.Logo, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	d := PrepareTplData(cfg, resolveLoc(cfg), config.DocInvoice)
	if d.Color != "#1f4e79" {
		t.Errorf("Color = %q, want #1f4e79", d.Color)
	}
	if !strings.Contains(string(d.LogoPath), "Firma%20%232%20100%25") {
		t.Errorf("logo URL must be percent-encoded, got %q", d.LogoPath)
	}
	out, err := HTML(cfg, resolveLoc(cfg), config.DocInvoice, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "--ac: #1f4e79") || !strings.Contains(out, `src="file:///`) {
		t.Errorf("color/logo not emitted as expected")
	}
}

func TestPrepareTplDataCompanyContactFields(t *testing.T) {
	cfg := sampleConfig()
	loc := resolveLoc(cfg)
	d := PrepareTplData(cfg, loc, config.DocInvoice)

	if d.CompanyWebsite != "https://test.de" {
		t.Errorf("CompanyWebsite = %q, want %q", d.CompanyWebsite, "https://test.de")
	}
	if d.CompanyEmail != "info@test.de" {
		t.Errorf("CompanyEmail = %q, want %q", d.CompanyEmail, "info@test.de")
	}
	if d.CompanyPhone != "+49 30 123456" {
		t.Errorf("CompanyPhone = %q, want %q", d.CompanyPhone, "+49 30 123456")
	}
}

func TestHTMLQuoteTitle(t *testing.T) {
	cfg := sampleConfig()
	loc := resolveLoc(cfg)
	dir := t.TempDir()

	html, err := HTML(cfg, loc, config.DocQuote, "", dir)
	if err != nil {
		t.Fatalf("HTML failed: %v", err)
	}
	if !strings.Contains(html, "Quote") {
		t.Error("expected rendered quote HTML to contain the quote title")
	}
}

func TestHTMLInvalidTemplate(t *testing.T) {
	cfg := sampleConfig()
	loc := resolveLoc(cfg)
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad.html")
	os.WriteFile(bad, []byte("{{ .DoesNotExist.Nested }}"), 0600)

	if _, err := HTML(cfg, loc, config.DocInvoice, bad, dir); err == nil {
		t.Error("expected error for template referencing unknown field")
	}
}

func TestFindChromeEnvOverride(t *testing.T) {
	dir := t.TempDir()
	fakeChrome := filepath.Join(dir, "fake-chrome")
	if err := os.WriteFile(fakeChrome, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	t.Setenv("INVOICE_CHROME", fakeChrome)
	if got := FindChrome(); got != fakeChrome {
		t.Errorf("FindChrome() = %q, want %q (INVOICE_CHROME override)", got, fakeChrome)
	}
}

func TestWriteTempHTMLReturnsAbsolutePathForRelativeTMPDIR(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := os.Mkdir("tmp", 0700); err != nil {
		t.Fatalf("setup failed: %v", err)
	}
	for _, key := range []string{"TMPDIR", "TMP", "TEMP"} {
		t.Setenv(key, "tmp")
	}

	_, path, err := writeTempHTML("<p>x</p>")
	if err != nil {
		t.Fatalf("writeTempHTML: %v", err)
	}
	if !filepath.IsAbs(path) {
		t.Fatalf("path %q is not absolute", path)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading temp file: %v", err)
	}
	if string(got) != "<p>x</p>" {
		t.Errorf("temp file content = %q", got)
	}
}

func TestWriteTempHTMLResolvesSymlinkBeforeDotDot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows resolves .. lexically")
	}
	base := t.TempDir()
	for _, dir := range []string{"real/sub", "real/tmp"} {
		if err := os.MkdirAll(filepath.Join(base, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(base, "real", "sub"), filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	// Not filepath.Join: it would clean "link/.." before the OS sees it.
	t.Setenv("TMPDIR", filepath.Join(base, "link")+"/../tmp")

	name, path, err := writeTempHTML("<p>x</p>")
	if err != nil {
		t.Fatalf("writeTempHTML: %v", err)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != "<p>x</p>" {
		t.Fatalf("path %q does not hold the temp file: %q, %v", path, got, err)
	}
	if err := os.Remove(name); err != nil {
		t.Fatalf("name %q does not remove the temp file: %v", name, err)
	}
	if entries, _ := os.ReadDir(filepath.Join(base, "real", "tmp")); len(entries) != 0 {
		t.Fatalf("temp HTML left behind: %v", entries)
	}
}

func TestFindChromeEnvOverrideIgnoredWhenMissing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "does-not-exist")
	t.Setenv("INVOICE_CHROME", missing)
	if got := FindChrome(); got == missing {
		t.Error("FindChrome should not return a nonexistent INVOICE_CHROME path")
	}
}

func TestCustomPrintFooter(t *testing.T) {
	cfg := sampleConfig()
	dir := t.TempDir()
	src := `<html>{{.CompanyName}}</html>{{define "footer"}}<div>{{.BankIBAN}} / {{.CompanyPhone}}</div>{{end}}`
	path := filepath.Join(dir, "template.html")
	if err := os.WriteFile(path, []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	data := PrepareTplData(cfg, resolveLoc(cfg), config.DocInvoice)
	footer, err := customFooterHTML(data, "", dir)
	if err != nil {
		t.Fatal(err)
	}
	if html.UnescapeString(footer) != "<div>DE89370400440532013000 / +49 30 123456</div>" {
		t.Fatalf("unexpected custom footer: %s", footer)
	}
	body, err := HTML(cfg, resolveLoc(cfg), config.DocInvoice, "", dir)
	if err != nil || strings.Contains(body, cfg.Company.Bank.IBAN) {
		t.Fatalf("print footer must not appear in HTML body: %s / %v", body, err)
	}
}

func TestCustomPrintFooterFallsBackAndReportsErrors(t *testing.T) {
	data := PrepareTplData(sampleConfig(), locale.Get("en"), config.DocInvoice)
	dir := t.TempDir()
	want, err := footerTemplateHTML(data)
	if err != nil {
		t.Fatal(err)
	}
	got, err := customFooterHTML(data, "", dir)
	if err != nil || got != want {
		t.Fatalf("default footer changed: %v", err)
	}
	path := filepath.Join(dir, "custom.html")
	for _, src := range []string{`{{define "footer"`, `{{define "footer"}}{{.Unknown}}{{end}}`} {
		if err := os.WriteFile(path, []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := customFooterHTML(data, path, dir); err == nil {
			t.Fatalf("expected an error for %q", src)
		}
	}
}

func TestCustomPrintFooterEmptyDefinitionSuppressesChromeFooter(t *testing.T) {
	data := PrepareTplData(sampleConfig(), locale.Get("en"), config.DocInvoice)
	dir := t.TempDir()
	for _, def := range []string{`{{define "footer"}}{{end}}`, `{{define "footer"}}  {{end}}`} {
		path := filepath.Join(dir, "custom.html")
		if err := os.WriteFile(path, []byte(`<html></html>`+def), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := customFooterHTML(data, path, dir)
		if err != nil {
			t.Fatal(err)
		}
		// An empty footerTemplate makes Chrome print its default footer,
		// which contains the local temp file path.
		if got != "<span></span>" {
			t.Fatalf("%s: empty footer must become a blank element, got %q", def, got)
		}
	}
}

func TestHTMLQuoteHasNoInvoiceLabels(t *testing.T) {
	cfg := sampleConfig()
	cfg.Language = "de"
	html, err := HTML(cfg, resolveLoc(cfg), config.DocQuote, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, label := range []string{"Rechnungsdatum", "RECHNUNG AN"} {
		if strings.Contains(html, label) {
			t.Errorf("quote contains invoice label %q", label)
		}
	}
	for _, label := range []string{"Angebotsdatum", "ANGEBOT AN"} {
		if !strings.Contains(html, label) {
			t.Errorf("quote lacks %q", label)
		}
	}
}

func TestHTMLLabelsTaxNumberAndStatus(t *testing.T) {
	cfg := sampleConfig()
	cfg.Language = "fr"
	cfg.Company.VatID = ""
	cfg.Company.TaxNumber = "12/345/67890"
	data := PrepareTplData(cfg, resolveLoc(cfg), config.DocInvoice)
	if data.TaxIDLabel != "N° fiscal" {
		t.Errorf("TaxIDLabel = %q: a tax number is not a VAT ID", data.TaxIDLabel)
	}
	html, err := HTML(cfg, resolveLoc(cfg), config.DocInvoice, "", t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, ">Statut<") {
		t.Error("status label is not localized")
	}
}

func TestChromeNoSandbox(t *testing.T) {
	tests := []struct {
		name     string
		euid     int
		envValue string
		// On non-Windows platforms root forces the sandbox off regardless
		// of the environment; on Windows it never turns off (no sandbox
		// path there at all).
		wantOff bool
	}{
		{name: "unprivileged without env keeps sandbox", euid: 1000, envValue: "", wantOff: false},
		{name: "unprivileged with off-value 1", euid: 1000, envValue: "1", wantOff: true},
		{name: "unprivileged with off-value true", euid: 1000, envValue: "true", wantOff: true},
		{name: "unprivileged with off-value yes", euid: 1000, envValue: "yes", wantOff: true},
		{name: "unprivileged with unrelated value keeps sandbox", euid: 1000, envValue: "0", wantOff: false},
		{name: "unprivileged with garbage keeps sandbox", euid: 1000, envValue: "maybe", wantOff: false},
		{name: "root always off", euid: 0, envValue: "", wantOff: true},
		{name: "root with off-value", euid: 0, envValue: "1", wantOff: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// The root cases only hold on non-Windows platforms, where
			// running as root forces the inner sandbox off.
			if tc.euid == 0 && runtime.GOOS == "windows" {
				tc.wantOff = false
			}
			if got := chromeNoSandbox(tc.euid, tc.envValue); got != tc.wantOff {
				t.Errorf("chromeNoSandbox(euid=%d, env=%q) = %v, want %v",
					tc.euid, tc.envValue, got, tc.wantOff)
			}
		})
	}
}
