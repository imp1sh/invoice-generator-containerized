// Package render turns a Config into invoice HTML (via Go's html/template)
// and, optionally, into a PDF by driving headless Chrome/Chromium/Edge.
package render

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"html/template"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/epcqr"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
)

//go:embed template_default.html
var defaultTemplateHTML string

// DefaultTemplate returns the embedded default HTML template source,
// e.g. for `invoice init template` to extract it for customization.
func DefaultTemplate() string {
	return defaultTemplateHTML
}

// ErrChromeNotFound is returned by FromTemplate when no Chrome/Chromium/Edge
// binary is installed — the only case in which callers should fall back to
// the built-in renderer. Real Chrome failures are reported as errors.
var ErrChromeNotFound = errors.New("Chrome/Chromium/Edge not found – install one, set INVOICE_CHROME, or use -fpdf flag")

// chromeNoSandbox decides whether Chrome runs without its inner sandbox.
// As root it must (Chrome refuses its sandbox when running as root); an
// operator can opt in explicitly for hosts that block unprivileged user
// namespaces (Talos Linux sets user.max_user_namespaces=0, so the userns
// sandbox can never start there — the container boundary then provides
// the isolation). Any other value keeps the sandbox enabled.
func chromeNoSandbox(euid int, envValue string) bool {
	noSandbox := runtime.GOOS != "windows" && euid == 0
	switch envValue {
	case "1", "true", "yes":
		noSandbox = true
	}
	return noSandbox
}

// chromeAllowNetwork reports whether Chrome may use the network while it
// renders. It may not by default: an invoice is rendered from local
// files, and a template, a logo or an injected image that reaches out
// would carry customer data to wherever it points — this is what keeps
// "offline by default" true for Chrome. INVOICE_CHROME_ALLOW_NETWORK=1
// opts in, for a custom template that loads a web font or an image from a
// server you trust.
func chromeAllowNetwork(envValue string) bool {
	switch envValue {
	case "1", "true", "yes":
		return true
	}
	return false
}

// offlineOptions cut Chrome off from the network: every request of the
// page goes to a proxy that is not there and fails at once. A file: URL
// never uses a proxy, so the invoice, its logo and the fonts of the
// system still load. The bypass list removes Chrome's default exception
// for loopback, which would let a page reach services on this very host.
var offlineOptions = []chromedp.ExecAllocatorOption{
	chromedp.ProxyServer("socks5://127.0.0.1:1"),
	chromedp.Flag("proxy-bypass-list", "<-loopback>"),
}

// chromeTimeout bounds how long headless Chrome may run for a single
// PDF render, so a stuck/hanging browser process cannot block indefinitely.
const chromeTimeout = 60 * time.Second

// TplData holds pre-formatted values for the HTML template.
type TplData struct {
	Lang      string
	Color     string
	ColorDark string
	Title     string
	LB        locale.Labels
	LogoPath  template.URL // file:// URL; marked safe because html/template rejects non-http(s) schemes

	// Company
	CompanyName      string
	CompanyAddr      string   // single-line (Street, ZIP City), for the footer's address column
	CompanyAddrLines []string // Street / ZIP City / Country, for the "from" block
	CompanyContact   string   // "email  ·  phone", for custom templates (not used by the default one — see CompanyEmail/CompanyPhone)
	CompanyWebsite   string
	CompanyEmail     string
	CompanyPhone     string
	TaxID            string
	TaxIDLabel       string // LB.TaxID for a VAT ID, LB.TaxNumber for a tax number

	// Invoice
	InvNumber   string
	InvDate     string
	DueDate     string
	Status      string
	StatusClass string

	// Customer
	CustName  string
	CustLines []string

	// Items
	Rows []TplRow

	// Summary
	HasVAT     bool
	Subtotal   string
	TaxLabel   string
	TaxAmt     string
	TaxRate    string
	GrossTotal string

	// Notes
	Notes  string
	Notice string
	// ServiceNote states the time of supply when an invoice has items
	// without a date of their own ("Leistungsdatum entspricht
	// Rechnungsdatum.").
	ServiceNote string

	// Payment
	HasPay    bool
	PayTerms  string
	PayMethod string
	HasBank   bool
	BankName  string
	BankIBAN  string
	BankBIC   string

	// EPCQR is the EPC QR code (GiroCode) as an inline SVG, and EPCQRLabel
	// its caption. Both are empty when the document has no code: an offer,
	// epc_qr: false, an invoice that is not in EUR, has no IBAN or owes
	// nothing. A custom template prints it where it wants it:
	//   {{ if .EPCQR }}{{ .EPCQR }}{{ .EPCQRLabel }}{{ end }}
	EPCQR      template.HTML
	EPCQRLabel string
}

// TplRow is a single line item for the HTML template.
type TplRow struct {
	Desc  string
	Det   string
	Qty   string
	Price string
	Amt   string
	// Service is the item's date of service ("Leistungsdatum:
	// 03.12.2026" or "Leistungszeitraum: 01.12.2026 – 31.12.2026"),
	// empty for an undated item.
	Service string
}

// PrepareTplData converts Config into pre-formatted template data for the
// given document type (invoice or quote).
func PrepareTplData(cfg *config.Config, loc *locale.Locale, docType config.DocType) *TplData {
	curr := cfg.Currency
	if curr == "" {
		curr = "EUR"
	}

	net := config.CalcNet(cfg.Items)
	tax := config.CalcTax(net, cfg.VAT)
	gross := config.RoundCents(net + tax)
	lb := loc.Labels

	// Quote (Angebot): swap title, number label and second date row for
	// their quote equivalents. Templates read lb.InvoiceNr/lb.DueDate, so
	// substituting the labels here keeps them document-type agnostic.
	title := lb.InvoiceTitle
	dueDateValue := cfg.Invoice.DueDate
	payTerms, payMethod := cfg.PayTerms, cfg.PayMethod
	if docType == config.DocQuote {
		// An offer carries its own terms instead of the payment terms
		// and method of an invoice.
		payTerms, payMethod = cfg.OfferTerms, ""
		title = lb.QuoteTitle
		lb.InvoiceTitle = lb.QuoteTitle
		lb.InvoiceNr = lb.QuoteNr
		lb.InvoiceDate = lb.QuoteDate
		lb.InvoiceTo = lb.QuoteTo
		lb.DueDate = lb.ValidUntil
		dueDateValue = cfg.Invoice.ValidUntil
		if dueDateValue == "" {
			dueDateValue = cfg.Invoice.DueDate
		}
	}

	// Company address: multi-line (Street / ZIP City / Country) for the
	// "from" block, and a single comma-joined line for the compact footer.
	companyAddrLines := config.AddressLines(cfg.Company.Address, cfg.Company.ZIP, cfg.Company.City, cfg.Company.Country, "", cfg.Language)
	compAddr := cfg.Company.Address
	if cfg.Company.ZIP != "" || cfg.Company.City != "" {
		compAddr += ", " + strings.TrimSpace(cfg.Company.ZIP+" "+cfg.Company.City)
	}

	// Company contact line
	contact := cfg.Company.Email
	if cfg.Company.Phone != "" {
		if contact != "" {
			contact += "  ·  "
		}
		contact += cfg.Company.Phone
	}

	// Tax ID
	taxID, taxIDLabel := cfg.Company.VatID, lb.TaxID
	if taxID == "" {
		taxID, taxIDLabel = cfg.Company.TaxNumber, lb.TaxNumber
	}

	// Customer lines: contact person, then the postal address as
	// Street / ZIP City / Country, then the VAT ID. No email/phone here —
	// this is the postal address block, not a contact card.
	var custLines []string
	if cfg.Customer.Contact != "" {
		custLines = append(custLines, cfg.Customer.Contact)
	}
	custLines = append(custLines, config.AddressLines(
		cfg.Customer.Address, cfg.Customer.ZIP, cfg.Customer.City,
		cfg.Customer.Country, cfg.Customer.CountryName, cfg.Language,
	)...)
	if cfg.Customer.VatID != "" {
		custLines = append(custLines, lb.TaxID+": "+cfg.Customer.VatID)
	}

	// Item rows
	var rows []TplRow
	for _, it := range cfg.Items {
		amt := config.LineTotal(it)
		rows = append(rows, TplRow{
			Desc:    it.Description,
			Det:     it.Details,
			Qty:     loc.FormatQuantity(it.Quantity),
			Price:   loc.FormatPrice(it.Price, curr),
			Amt:     loc.FormatCurrency(amt, curr),
			Service: config.ServiceLine(it, loc),
		})
	}

	// Status CSS class
	statusClass := ""
	switch strings.ToUpper(cfg.Invoice.Status) {
	case "PAID":
		statusClass = "paid"
	case "OVERDUE":
		statusClass = "overdue"
	case "DRAFT":
		statusClass = "draft"
	}

	// Logo path (file:// URI for Chrome)
	var logoPath template.URL
	if cfg.Logo != "" {
		if abs, err := filepath.Abs(cfg.Logo); err == nil {
			if _, err := os.Stat(abs); err == nil {
				// template.URL only lifts html/template's scheme filter; the
				// attribute is still escaped. Safe: fileURL always builds a
				// file: URL from a local path.
				logoPath = template.URL(fileURL(abs)) //nolint:gosec // G203: fixed file: scheme
			}
		}
	}

	// Color: normalized to #rrggbb exactly like the fpdf renderer, so a
	// value without "#" or a typo can't produce invalid CSS (which made the
	// grand-total bar transparent and its white text invisible).
	r, g, b := locale.ParseColor(cfg.Color)
	color := fmt.Sprintf("#%02x%02x%02x", r, g, b)

	d := &TplData{
		Lang:      locale.Normalize(cfg.Language),
		Color:     color,
		ColorDark: locale.DarkenColor(color),
		Title:     title,
		LB:        lb,
		LogoPath:  logoPath,

		CompanyName:      cfg.Company.Name,
		CompanyAddr:      compAddr,
		CompanyAddrLines: companyAddrLines,
		CompanyContact:   contact,
		CompanyWebsite:   cfg.Company.Website,
		CompanyEmail:     cfg.Company.Email,
		CompanyPhone:     cfg.Company.Phone,
		TaxID:            taxID,
		TaxIDLabel:       taxIDLabel,

		InvNumber:   string(cfg.Invoice.Number),
		InvDate:     loc.FormatDate(cfg.Invoice.Date),
		DueDate:     loc.FormatDate(dueDateValue),
		Status:      cfg.Invoice.Status,
		StatusClass: statusClass,

		CustName:  cfg.Customer.Name,
		CustLines: custLines,
		Rows:      rows,

		HasVAT:     config.VATApplies(cfg.VAT),
		Subtotal:   loc.FormatCurrency(net, curr),
		TaxLabel:   fmt.Sprintf("%s (%s%%)", lb.Tax, loc.FormatQuantity(cfg.VAT.Rate)),
		TaxAmt:     loc.FormatCurrency(tax, curr),
		TaxRate:    loc.FormatQuantity(cfg.VAT.Rate),
		GrossTotal: loc.FormatCurrency(gross, curr),

		Notes:       cfg.Notes,
		Notice:      cfg.Notice,
		ServiceNote: config.ServiceNote(cfg, loc, docType),

		HasPay:    payTerms != "" || payMethod != "" || cfg.Company.Bank.IBAN != "",
		PayTerms:  payTerms,
		PayMethod: payMethod,
		HasBank:   cfg.Company.Bank.IBAN != "",
		BankName:  cfg.Company.Bank.Name,
		BankIBAN:  cfg.Company.Bank.IBAN,
		BankBIC:   cfg.Company.Bank.BIC,
	}
	if code, _ := epcqr.ForInvoice(cfg, docType, loc); code != nil {
		// The markup is made of integers only: the module matrix of the code.
		d.EPCQR = template.HTML(code.SVG("30mm")) //nolint:gosec // G203: generated from the module matrix and a constant size, no input text
		d.EPCQRLabel = lb.EPCQR
	}
	return d
}

// fileURL builds a percent-encoded file:// URL for an absolute path, so
// characters such as '#', '%' or spaces in folder names can't break it.
// Windows paths ("C:\x") get the leading slash a file URL needs.
func fileURL(abs string) string {
	p := filepath.ToSlash(abs)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}

// writeTempHTML writes html to a new temp file. It returns the name to
// remove the file by and the absolute path Chrome has to load. A relative
// TMPDIR makes os.CreateTemp return a relative name, which fileURL would
// root at "/"; filepath.Abs alone also cleans ".." lexically and misses
// the file when TMPDIR has a symlink before "..", so resolve symlinks
// first. On any error the file is already removed.
func writeTempHTML(html string) (name, path string, err error) {
	tmpFile, err := os.CreateTemp("", "invoice-*.html")
	if err != nil {
		return "", "", fmt.Errorf("could not create temp file: %w", err)
	}
	name = tmpFile.Name()
	_, err = tmpFile.WriteString(html)
	if closeErr := tmpFile.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		path, err = filepath.EvalSymlinks(name)
	}
	if err == nil {
		path, err = filepath.Abs(path)
	}
	if err != nil {
		_ = os.Remove(name)
		return "", "", fmt.Errorf("could not write temp file: %w", err)
	}
	return name, path, nil
}

// HTML renders the invoice (or quote) as an HTML string.
func HTML(cfg *config.Config, loc *locale.Locale, docType config.DocType, tmplPath string, configDir string) (string, error) {
	src, err := loadTemplateSrc(tmplPath, configDir)
	if err != nil {
		return "", err
	}

	tmpl, err := template.New("invoice").Parse(src)
	if err != nil {
		return "", fmt.Errorf("template parse error: %w", err)
	}

	data := PrepareTplData(cfg, loc, docType)
	var buf strings.Builder
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("template execute error: %w", err)
	}
	return buf.String(), nil
}

// loadTemplateSrc loads the HTML template source.
// Priority: 1) explicit path, 2) template.html next to config, 3) embedded default.
func loadTemplateSrc(tmplPath, configDir string) (string, error) {
	if tmplPath != "" {
		data, err := os.ReadFile(tmplPath)
		if err != nil {
			return "", fmt.Errorf("template not found: %s", tmplPath)
		}
		return string(data), nil
	}
	local := filepath.Join(configDir, "template.html")
	if data, err := os.ReadFile(local); err == nil {
		return string(data), nil
	}
	return defaultTemplateHTML, nil
}

// FindChrome locates a Chrome/Chromium/Edge binary on the system.
// Checks the INVOICE_CHROME env var first, then PATH, then common
// per-OS installation locations (Linux, macOS, Windows).
func FindChrome() string {
	if p := os.Getenv("INVOICE_CHROME"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}

	names := []string{
		"chromium-browser", "chromium", "google-chrome-stable",
		"google-chrome", "chrome", "google-chrome.exe", "chrome.exe",
		"msedge", "msedge.exe",
	}
	for _, n := range names {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}

	var paths []string
	switch runtime.GOOS {
	case "windows":
		programFiles := os.Getenv("ProgramFiles")
		programFilesX86 := os.Getenv("ProgramFiles(x86)")
		localAppData := os.Getenv("LocalAppData")
		for _, base := range []string{programFiles, programFilesX86, localAppData} {
			if base == "" {
				continue
			}
			paths = append(paths,
				filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
				filepath.Join(base, "Chromium", "Application", "chrome.exe"),
				filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
			)
		}
	case "darwin":
		paths = []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		}
	default: // linux and others
		paths = []string{
			"/usr/bin/chromium-browser", "/usr/bin/chromium",
			"/usr/bin/google-chrome-stable", "/usr/bin/google-chrome",
			"/snap/bin/chromium",
			"/usr/bin/microsoft-edge-stable", "/usr/bin/microsoft-edge",
		}
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return ""
}

// footerTemplateSrc is Chrome's native print footer template (see
// Page.printToPDF's footerTemplate parameter). It runs in an isolated
// context with no access to the main document's stylesheet, so every
// style needed has to be inlined here. The "pageNumber"/"totalPages"
// classes are filled in by Chrome itself on every page — see
// https://chromedevtools.github.io/devtools-protocol/tot/Page#method-printToPDF
const footerTemplateSrc = `
<div style="width:100%; font-size:7.5px; font-family:Helvetica,Arial,sans-serif; color:#9aacbd; padding:8px 48px 0; margin:0 0 4px; border-top:1px solid #dde5ed; display:flex; justify-content:space-between; gap:16px; box-sizing:border-box;">
  <div style="flex:1;">
    <span style="color:#6b7f94; font-weight:700;">{{.CompanyName}}</span><br>
    {{.CompanyAddr}}
  </div>
  <div style="flex:1;">
    {{if .CompanyWebsite}}{{.CompanyWebsite}}<br>{{end}}
    {{if .CompanyEmail}}{{.CompanyEmail}}<br>{{end}}
    {{.CompanyPhone}}
  </div>
  <div style="flex:1;">
    {{if .HasBank}}{{if .BankName}}{{.BankName}} &middot; {{end}}IBAN: {{.BankIBAN}}{{if .BankBIC}} &middot; BIC: {{.BankBIC}}{{end}}<br>{{end}}
    {{if .TaxID}}{{.TaxIDLabel}}: {{.TaxID}}{{end}}
  </div>
  <div style="text-align:right; white-space:nowrap;">
    {{.LB.Page}} <span class="pageNumber"></span>/<span class="totalPages"></span>
  </div>
</div>
`

// footerTemplateHTML renders Chrome's native per-page footer template
// from the same TplData used for the invoice body. Uses html/template like
// the body: an escaped "+" ("&#43;49 30 …") still displays as "+49 30 …",
// while unescaped config text would be live HTML in Chrome — text such as
// "<Branch North>" vanished, and markup like an iframe could pull local
// files into the PDF.
func footerTemplateHTML(data *TplData) (string, error) {
	tmpl, err := template.New("footer").Parse(footerTemplateSrc)
	if err != nil {
		return "", fmt.Errorf("footer template parse error: %w", err)
	}
	var buf strings.Builder
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("footer template execute error: %w", err)
	}
	return buf.String(), nil
}

// customFooterHTML uses an optional named "footer" definition from the
// selected HTML template for Chrome's repeating print footer. Definitions
// are not emitted in the document body. Existing templates keep the default.
func customFooterHTML(data *TplData, tmplPath, configDir string) (string, error) {
	src, err := loadTemplateSrc(tmplPath, configDir)
	if err != nil {
		return "", err
	}
	tmpl, err := template.New("invoice").Parse(src)
	if err != nil {
		return "", fmt.Errorf("footer template parse error: %w", err)
	}
	if tmpl.Lookup("footer") == nil {
		return footerTemplateHTML(data)
	}
	var buf strings.Builder
	if err := tmpl.ExecuteTemplate(&buf, "footer", data); err != nil {
		return "", fmt.Errorf("footer template execute error: %w", err)
	}
	// An empty footerTemplate is omitted on the wire, and Chrome then prints
	// its default footer, which shows the temp file's local path.
	if strings.TrimSpace(buf.String()) == "" {
		return "<span></span>", nil
	}
	return buf.String(), nil
}

// FromTemplate renders the invoice/quote via HTML template + Chrome headless PDF.
//
// The repeating per-page footer is produced by Chrome's own print
// header/footer mechanism (Page.printToPDF's footerTemplate) rather than
// CSS position:fixed. That was tried first and rejected: Chrome's print
// pagination does not reserve layout space for position:fixed content,
// so on some invoices the last table row (or even the grand-total bar)
// rendered underneath the fixed footer, clipping real invoice amounts.
// printToPDF's native template mechanism reserves its own margin box
// as part of the same pagination pass, so it cannot collide with body
// content the way the CSS approach did.
func FromTemplate(ctx context.Context, cfg *config.Config, loc *locale.Locale, docType config.DocType, outputPath, tmplPath, configDir string) error {
	chrome := FindChrome()
	if chrome == "" {
		return ErrChromeNotFound
	}

	html, err := HTML(cfg, loc, docType, tmplPath, configDir)
	if err != nil {
		return err
	}
	footerHTML, err := customFooterHTML(PrepareTplData(cfg, loc, docType), tmplPath, configDir)
	if err != nil {
		return err
	}

	tmpName, tmpPath, err := writeTempHTML(html)
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmpName) }()

	// Chrome headless → PDF (bounded by chromeTimeout to avoid hangs).
	// chromedp's exec allocator creates and cleans up its own isolated
	// temporary user-data-dir, so concurrent/parallel runs never share
	// browser profile state.
	allocOpts := append([]chromedp.ExecAllocatorOption{},
		chromedp.DefaultExecAllocatorOptions[:]...)
	allocOpts = append(allocOpts,
		chromedp.ExecPath(chrome),
		chromedp.DisableGPU,
	)
	// Chrome refuses to start its sandbox as root (common in containers).
	// Only relax the sandbox in that specific, already-unprivileged-boundary
	// case — or when the operator explicitly opts in: hosts that disable
	// unprivileged user namespaces (e.g. Talos Linux sets
	// user.max_user_namespaces=0) cannot run the userns sandbox at all,
	// and in a container the pod boundary replaces Chrome's inner sandbox.
	if chromeNoSandbox(os.Geteuid(), os.Getenv("INVOICE_CHROME_NO_SANDBOX")) {
		allocOpts = append(allocOpts, chromedp.NoSandbox)
	}
	if !chromeAllowNetwork(os.Getenv("INVOICE_CHROME_ALLOW_NETWORK")) {
		allocOpts = append(allocOpts, offlineOptions...)
	}

	allocCtx, cancelAlloc := chromedp.NewExecAllocator(ctx, allocOpts...)
	defer cancelAlloc()
	browserCtx, cancelBrowser := chromedp.NewContext(allocCtx)
	defer cancelBrowser()
	runCtx, cancel := context.WithTimeout(browserCtx, chromeTimeout)
	defer cancel()

	const (
		mmPerInch = 25.4
		// Print-safe margins — top is real breathing room above the
		// logo/title; bottom fits the native footer template's own
		// content plus buffer; left/right are a real (if modest) margin
		// so full-width borders/backgrounds (e.g. the header underline,
		// table header band, grand-total bar) never bleed into a
		// physical printer's non-printable edge — the page's own
		// sections already carry their own generous 48px horizontal
		// padding on top of this. MUST match the @page margin in
		// template_default.html: that CSS rule is what actually
		// decides where Chrome breaks pages and lays out content
		// (verified empirically — these API parameters alone do not
		// affect that decision at all, only the outer framing/
		// header-footer placement). If the two disagree, content gets
		// laid out assuming more room than the final crop leaves, and
		// the last row on a page can end up rendered underneath the
		// footer, or a full-bleed element can end up cropped.
		marginTopMM   = 15.0
		marginBotMM   = 28.0
		marginLeftMM  = 8.0
		marginRightMM = 8.0
		paperWidthIn  = 210.0 / mmPerInch // A4
		paperHeightIn = 297.0 / mmPerInch
	)

	var pdfBytes []byte
	err = chromedp.Do(runCtx, chromedp.Navigate(fileURL(tmpPath)))
	if err == nil {
		pdfBytes, err = chromedp.Run(runCtx, chromedp.PrintToPDF(
			chromedp.PDFHeaderTemplate("<span></span>"),
			chromedp.PDFFooterTemplate(footerHTML),
			chromedp.PDFPrintBackground(),
			// cdproto omits unset fields and Chrome then picks its own
			// default (154+ tags PDFs). The old cdproto always sent false,
			// so pin both to keep untagged output without an outline.
			func(p *page.PrintToPDFParams) {
				p.GenerateTaggedPDF = new(false)
				p.GenerateDocumentOutline = new(false)
			},
			chromedp.PDFPaper(chromedp.PaperSize{Width: paperWidthIn, Height: paperHeightIn}),
			// A4 unless the template's @page rule names another size.
			chromedp.PDFPreferCSSPageSize(),
			chromedp.PDFMargins(
				marginTopMM/mmPerInch,
				marginRightMM/mmPerInch,
				marginBotMM/mmPerInch,
				marginLeftMM/mmPerInch,
			),
		))
	}
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("rendering PDF via Chrome cancelled: %w", ctx.Err())
		}
		if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("rendering PDF via Chrome timed out after %s", chromeTimeout)
		}
		return fmt.Errorf("rendering PDF via Chrome failed: %w", err)
	}

	// 0600: the PDF contains customer/company PII and financial data.
	if err := os.WriteFile(outputPath, pdfBytes, 0600); err != nil {
		return fmt.Errorf("could not write PDF: %w", err)
	}
	return nil
}
