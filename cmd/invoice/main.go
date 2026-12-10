// Command invoice issues invoices and offers as PDFs, with optional
// ZUGFeRD/Factur-X e-invoice XML, and keeps every issued number in an
// append-only ledger.
package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"text/template"
	"time"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
	"github.com/imp1sh/invoice-generator-containerized/internal/mail"
	"github.com/imp1sh/invoice-generator-containerized/internal/pdfattach"
	"github.com/imp1sh/invoice-generator-containerized/internal/pdfgen"
	"github.com/imp1sh/invoice-generator-containerized/internal/render"
	"github.com/imp1sh/invoice-generator-containerized/internal/zugferd"
)

// version is set via -ldflags "-X main.version=..." at release build time.
var version = "dev"

// buildVersion returns the release version, or for `go install ...@v1.2.3`
// and `go build` in a tagged checkout the module version Go recorded.
func buildVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

// ============================================================
// CLI: Help
// ============================================================

func showHelp() {
	fmt.Print(`invoice – invoices and offers as PDF, with ZUGFeRD/Factur-X e-invoices

USAGE
  invoice issue <definition>...      Issue an offer or a one-off invoice, or
                                     approve a recurring definition and bill
                                     its due periods
  invoice issue --pending            Issue every definition that was never
                                     issued (what invoice run lists)
  invoice preview <definition>       Render what issue would produce, without
                                     a number (nothing is recorded or mailed)
  invoice run                        The daily run: bill approved recurring
                                     definitions, finish interrupted issues,
                                     retry failed deliveries
  invoice send <number>              Send an issued document again
  invoice send <number> --record-only --note "…"
                                     Record a delivery made another way
  invoice void <number> --reason "…" Abandon a number that never became a
                                     document
  invoice ledger [--kind K] [--year Y]
                                     List the numbers and their state
  invoice ledger verify              Check issued files against their hashes
  invoice ledger import              Take an old snapshot archive into the
                                     ledger (once)
  invoice init company|invoice|offer|customer [name]|product [name]|paperless|template [--lang <code>]
  invoice version                    Show version
  invoice help                       Show this help

DEFINITIONS
  A definition in the invoices directory describes one document. It
  never carries a number or a date — both are assigned when it is
  issued:

    customer: acme                # -> customers/acme.yaml
    kind: offer                   # offer | invoice (the default)
    invoice:
      due_days: 14                # due date = issue date + 14
    items:
      - product: hosting          # -> products/hosting.yaml
        quantity: 1
    mail: true                    # email it when it is issued

  <definition> is a name in the invoices directory (acme-relaunch) or a
  path. Its id is the file name, or id: when set; set id: before
  renaming a definition that was already issued.

ISSUING
  Nothing is issued for the first time unless it is named with
  invoice issue: it claims the next number in the ledger, renders the
  PDF, records it and mails it when mail: is set. Issuing an unchanged
  definition again does nothing. A changed offer becomes a revision
  with a new number; a changed invoice is refused. Remove kind: offer
  from an issued offer's definition to issue the invoice for it.
  invoice issue --pending does that for every definition that was never
  issued, in id order; add --dry-run to see them first. invoice preview
  shows one result first.

NUMBERS
  <prefix>-<year>-<seq>, e.g. inv-2026-031 and off-2026-001: one
  sequence per kind and year, set in company.yaml:

    numbering:
      invoice:
        prefix: inv               # default
        first: {2026: 30}         # floor: continue an earlier system
      offer:
        prefix: off               # default

THE LEDGER
  out/lists/ records every number: the claim (number and date), then
  .issued (with the file hashes), .delivered, .resent-<time> or .void.
  Files are only ever added, never changed. Back the out directory up
  and never edit the ledger. Commands that write it take a lock, so
  the daily run and a manual issue can overlap safely.

RECURRING INVOICES
  A definition with a schedule: block is billed by invoice run once it
  has been approved with invoice issue. The run bills the approved
  version; after editing the file, run invoice issue again to approve
  the change.

    schedule:
      every: month          # day | week | month | quarter | year
      on: 1                 # day of month (weekday for week)
      start: "2026-01-01"   # optional: first period
      end: "2027-12-31"     # optional: last period

FLAGS (issue, preview, run)
  -company <path>           Company config file
  -customers-dir <path>     Customer files (default: $INVOICE_CUSTOMERS_DIR,
                            $INVOICE_DATA_DIR/customers, ./customers)
  -products-dir <path>      Product files (default: $INVOICE_PRODUCTS_DIR,
                            $INVOICE_DATA_DIR/products, ./products)
  -invoices-dir <path>      Definitions (default: $INVOICE_INVOICES_DIR,
                            $INVOICE_DATA_DIR/invoices, ./invoices)
  -out-dir <path>           PDFs, snapshots and the ledger (default:
                            $INVOICE_OUT_DIR, $INVOICE_DATA_DIR/out, ./out)
  -t <path>                 Use a custom HTML template
  -fpdf                     Force the built-in renderer (no Chrome needed)
  -html                     Also save the rendered HTML file
  -paperless                Upload issued PDFs to Paperless-ngx
  -paperless-config <path>  Paperless config (default: paperless.yaml next
                            to the company config)
  -dry-run                  Only print what would happen
  --allow-same-content      (issue) issue content that was already issued
                            under another id
  --pending                 (issue) every definition that was never issued,
                            instead of the ones named on the command line

RENDERERS
  Default: HTML template → Chrome/Chromium/Edge → PDF (best quality).
  If no browser is found, the built-in renderer is used; -fpdf forces it.
  invoice init template extracts the default template for customizing.

EMAIL DELIVERY
  A document marked for delivery (mail: true, or mail: {cc: [...]}) is
  mailed once, when it is issued. company.yaml sets the default for all
  documents; a definition overrides it (mail: false opts out). A failed
  delivery is retried by every invoice run until it succeeds. The SMTP
  relay is configured once in company.yaml:

    smtp:
      host: mail.example.com
      port: 587                  # default 587
      encryption: starttls       # starttls (default) | tls | none
      username: rechnung@mycompany.de
      password: "app-password"   # better: INVOICE_SMTP_PASSWORD
      from: "My Company GmbH <rechnung@mycompany.de>"  # default: company.email
      bcc: [archive@mycompany.de]  # optional audit copy

  The body comes from mail/<language>.tmpl next to company.yaml (Go
  text/template, see the README), falling back to a built-in text.

DATA DIRECTORY / REFERENCES
    /data/company.yaml          your sender data
    /data/customers/acme.yaml   the customer referenced by "customer: acme"
    /data/products/hosting.yaml the product referenced by "product: hosting"
    /data/invoices/*.yaml        one definition per document
    /data/out/                   PDFs, snapshots and the ledger (lists/)

  In a container, point INVOICE_DATA_DIR at the mounted data volume, or
  set each directory: INVOICE_COMPANY, INVOICE_CUSTOMERS_DIR,
  INVOICE_PRODUCTS_DIR, INVOICE_INVOICES_DIR, INVOICE_OUT_DIR.

LOCAL CONFIG OVERRIDES
  company.local.yaml next to company.yaml (and <definition>.local.yaml
  next to a definition) is loaded on top and keeps real bank data out of
  version control.

LANGUAGES
  de  Deutsch          en  English         fr  Français
  es  Español          it  Italiano        nl  Nederlands
  pt  Português

NUMBER FORMATS
  The language sets decimal/thousand separators and the currency
  position. Override individual values under format:

    format:
      decimal_separator: ","
      thousand_separator: "."
      currency_before: false
      currency_space: true
      date: "02.01.2006"

E-INVOICE
  zugferd: true (in company.yaml or a definition) embeds an EN 16931
  e-invoice (Factur-X / ZUGFeRD BASIC, factur-x.xml) into every invoice.
  Offers never carry one.

ENVIRONMENT VARIABLES
  INVOICE_DATA_DIR          Base directory: company.yaml, customers/,
                            products/, invoices/, out/ below it
  INVOICE_COMPANY           Company config file (like -company)
  INVOICE_CUSTOMERS_DIR     Customer files directory
  INVOICE_PRODUCTS_DIR      Product files directory
  INVOICE_INVOICES_DIR      Definitions directory
  INVOICE_OUT_DIR           Output directory (holds the ledger)
  INVOICE_SMTP_PASSWORD     Overrides smtp.password from company.yaml —
                            inject it from a secret manager instead of
                            writing it into any file
  INVOICE_LOCK_WAIT         How long to wait for another command holding
                            the ledger (default 10m)
  INVOICE_CHROME            Path to a specific Chrome/Chromium/Edge binary
  INVOICE_CHROME_NO_SANDBOX  "1" disables Chrome's inner sandbox, for hosts
                            that block unprivileged user namespaces (e.g.
                            Talos) — the container then isolates instead
  INVOICE_CHROME_ALLOW_NETWORK  "1" lets Chrome use the network while it
                            renders; by default it is offline, so a
                            template cannot send data anywhere
  INVOICE_FONT_REGULAR      Path to a TTF font for the built-in renderer
  INVOICE_FONT_BOLD         Path to the matching bold TTF font

EXAMPLES
  invoice preview acme-relaunch
  invoice issue acme-relaunch
  invoice run --dry-run
  invoice send inv-2026-031
  invoice ledger --year 2026
`)
}

// ============================================================
// CLI: Init templates
// ============================================================

// parseInterspersed parses flags that appear before or after positional
// arguments and returns the positionals. The help documents
// "invoice issue <definition> [flags]" and "invoice init company --lang
// en", but the flag package alone stops at the first positional and
// silently ignored every flag after it. The flag set must be
// flag.ContinueOnError: a refused command line comes back as a
// *flagError (the flag package has already printed it), -h as
// flag.ErrHelp.
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var positional []string
	for {
		before := len(args)
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, &flagError{err}
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return positional, nil
		}
		// fs.Parse consumed a "--": everything after it is positional.
		if consumed := before - len(rest); consumed > 0 && args[consumed-1] == "--" {
			return append(positional, rest...), nil
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

func handleInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	lang := fs.String("lang", "de", "Template language")
	positional, err := parseInterspersed(fs, args)
	if err != nil {
		return err
	}

	if len(positional) < 1 || len(positional) > 2 {
		return plain("Usage: invoice init company|invoice|offer|customer [name]|product [name]|paperless|template [--lang de]")
	}
	kind := positional[0]
	name := ""
	if len(positional) == 2 {
		name = positional[1]
	}
	switch kind {
	case "company":
		if err := writeTemplate("company.yaml", companyTemplate(*lang)); err != nil {
			return err
		}
		ensureGitignoreHasLocalOverridePattern()
	case "invoice":
		if err := writeTemplate("invoice.yaml", invoiceTemplate(*lang)); err != nil {
			return err
		}
		scaffoldReferences("acme", "hosting")
	case "offer", "quote":
		if err := writeTemplate("offer.yaml", offerTemplate(*lang)); err != nil {
			return err
		}
		scaffoldReferences("acme", "hosting")
	case "customer", "product":
		if name == "" {
			name = kind
		}
		content := productTemplate()
		if kind == "customer" {
			content = customerTemplate()
		}
		if err := writeTemplate(name+".yaml", content); err != nil {
			return err
		}
		fmt.Printf("Move it to %ss/ so definitions can reference it (%s: %s).\n",
			kind, kind, name)
	case "paperless":
		if err := writeTemplate("paperless.yaml", paperlessTemplate()); err != nil {
			return err
		}
		ensureGitignoreHasLocalOverridePattern()
	case "template":
		if name != "" {
			return errors.New("init template does not take a name")
		}
		return writeTemplate("template.html", render.DefaultTemplate())
	default:
		return plain(fmt.Sprintf("Unknown template: %s (expected: company, invoice, offer, customer, product, paperless, or template)", kind))
	}
	return nil
}

func writeTemplate(filename, content string) error {
	if _, err := os.Stat(filename); err == nil {
		return plain(fmt.Sprintf("%s already exists. Delete or rename it, then try again.", filename))
	}
	if err := os.WriteFile(filename, []byte(content), 0600); err != nil {
		return err
	}
	fmt.Printf("Template created: %s\n", filename)
	return nil
}

// ensureGitignoreHasLocalOverridePattern adds the local-override ignore
// patterns to the .gitignore in the current directory, creating it if
// needed, so the *.local.* files the init templates suggest for real bank
// data and API keys stay out of version control. Best-effort: silently
// does nothing if the file can't be read or written.
func ensureGitignoreHasLocalOverridePattern() {
	const marker = "*.local.yaml"
	data, err := os.ReadFile(".gitignore")
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return
	}
	if strings.Contains(string(data), marker) {
		return
	}
	addition := "\n# Local config overrides — never commit real company/bank data\n" +
		"*.local.yaml\n*.local.yml\n*.local.toml\n"
	f, err := os.OpenFile(".gitignore", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteString(addition); err != nil {
		return
	}
	fmt.Println("Updated .gitignore: local config overrides (*.local.yaml etc.) are now excluded.")
}

// ============================================================
// Mail
// ============================================================

// applySMTPEnv lets INVOICE_SMTP_PASSWORD override the relay password
// from company.yaml — the deployment-friendly way to inject the
// credential from a secret manager (Kubernetes secretKeyRef, Docker -e,
// systemd Environment=) without ever writing it into company.yaml or a
// definition file. It applies after all config layers, so the
// environment wins over every file, and it never turns a missing relay
// into a working one: without an smtp: block the run still fails with
// the relay-missing error.
func applySMTPEnv(cfg *config.Config) {
	if p := os.Getenv("INVOICE_SMTP_PASSWORD"); p != "" && cfg.Smtp != nil {
		cfg.Smtp.Password = p
	}
}

// validateMailDelivery checks that everything needed to deliver the
// document by email is configured: the SMTP relay from company.yaml and
// the customer's email address.
func validateMailDelivery(cfg *config.Config) error {
	if cfg.Smtp == nil || cfg.Smtp.Host == "" {
		return fmt.Errorf("the document is marked for delivery (mail: true) but no SMTP relay is configured — set the smtp: block in company.yaml")
	}
	if err := mail.Validate(cfg.Smtp, cfg.Company.Email); err != nil {
		return err
	}
	if strings.TrimSpace(cfg.Customer.Email) == "" {
		return fmt.Errorf("customer %q has no email address — add an email: to the customer file %q", cfg.Customer.Name, "customers/<name>.yaml")
	}
	return nil
}

// mailTemplateData is the data context of the per-language mail body
// templates (mail/<language>.tmpl on the company volume). All values
// are pre-formatted in the document's language, so a template needs no
// formatting logic of its own.
type mailTemplateData struct {
	Language        string // effective document language (de, en, …)
	Title           string // localized document title ("Rechnung", "Invoice", …)
	InvoiceNumber   string
	InvoiceDate     string // formatted
	DueDate         string // formatted; "" when the document has none
	Total           string // formatted gross total
	PaymentTerms    string // invoices only
	PaymentMethod   string // invoices only
	OfferTerms      string // offers only
	Notes           string
	CompanyName     string
	CompanyAddress  string // single line: "Street, ZIP City, Country"
	CompanyEmail    string
	CompanyPhone    string
	CompanyWebsite  string
	CustomerName    string
	CustomerContact string
	CustomerEmail   string
}

// languagePattern is what a language code must look like before it
// becomes part of a template path: no path separators or dots.
var languagePattern = regexp.MustCompile(`^[A-Za-z]{2,3}([_-][A-Za-z0-9]{2,8})?$`)

// mailBodyTemplate renders mail/<language>.tmpl (mail/offer/<language>.tmpl
// for an offer) from the company volume. The language is looked up as
// written first and then normalized (locale.Candidates): a document in
// "en_US" uses mail/en_US.tmpl if there is one, else mail/en.tmpl. It
// returns "" when no file exists — the caller then falls back to the
// built-in localized body. A template that exists but cannot be parsed
// or executed fails the delivery: a broken template must never silently
// send a half-filled mail.
func mailBodyTemplate(companyDir string, docType config.DocType, language string, data mailTemplateData) (string, error) {
	if companyDir == "" {
		return "", nil
	}
	dir := filepath.Join(companyDir, "mail")
	if docType == config.DocQuote {
		dir = filepath.Join(dir, "offer")
	}
	for _, code := range locale.Candidates(language) {
		if !languagePattern.MatchString(code) {
			continue // never part of a path
		}
		path := filepath.Join(dir, code+".tmpl")
		b, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reading the mail template %s: %w", path, err)
		}
		tmpl, err := template.New(path).Parse(string(b))
		if err != nil {
			return "", fmt.Errorf("parsing the mail template %s: %w", path, err)
		}
		var buf bytes.Buffer
		if err := tmpl.Execute(&buf, data); err != nil {
			return "", fmt.Errorf("executing the mail template %s: %w", path, err)
		}
		return buf.String(), nil
	}
	return "", nil
}

// mailInvoice sends the issued PDF to the customer. The body comes from
// the per-language template mail/<language>.tmpl on the company volume
// when present, otherwise from the built-in localized body. The subject
// and the attachment name follow the document's language (the
// localized document title plus the number).
func mailInvoice(cfg *config.Config, docType config.DocType, loc *locale.Locale, pdfPath, companyDir string) (mail.Result, error) {
	pdf, err := os.ReadFile(pdfPath)
	if err != nil {
		return mail.Result{}, fmt.Errorf("could not read the PDF for delivery: %w", err)
	}
	lb := loc.Labels
	title := lb.InvoiceTitle
	dateLabel, dateValue := lb.InvoiceDate, cfg.Invoice.Date
	dueLabel, dueValue := lb.DueDate, cfg.Invoice.DueDate
	if docType == config.DocQuote {
		title = lb.QuoteTitle
		dateLabel, dateValue = lb.QuoteDate, cfg.Invoice.Date
		dueLabel, dueValue = lb.ValidUntil, cfg.Invoice.ValidUntil
	}
	curr := cfg.Currency
	if curr == "" {
		curr = "EUR"
	}
	net := config.CalcNet(cfg.Items)
	tax := config.CalcTax(net, cfg.VAT)
	gross := config.RoundCents(net + tax)

	// The per-language template on the company volume wins; the built-in
	// localized body is the fallback. The template can only change the
	// words — the document data it interpolates is the same.
	data := mailTemplateData{
		Language:        locale.Normalize(cfg.Language),
		Title:           title,
		InvoiceNumber:   string(cfg.Invoice.Number),
		InvoiceDate:     loc.FormatDate(dateValue),
		Total:           loc.FormatCurrency(gross, curr),
		Notes:           cfg.Notes,
		CompanyName:     cfg.Company.Name,
		CompanyAddress:  strings.Join(config.AddressLines(cfg.Company.Address, cfg.Company.ZIP, cfg.Company.City, cfg.Company.Country, "", cfg.Language), ", "),
		CompanyEmail:    cfg.Company.Email,
		CompanyPhone:    cfg.Company.Phone,
		CompanyWebsite:  cfg.Company.Website,
		CustomerName:    cfg.Customer.Name,
		CustomerContact: cfg.Customer.Contact,
		CustomerEmail:   cfg.Customer.Email,
	}
	if dueValue != "" {
		data.DueDate = loc.FormatDate(dueValue)
	}
	terms := cfg.PayTerms
	if docType == config.DocQuote {
		data.OfferTerms, terms = cfg.OfferTerms, cfg.OfferTerms
	} else {
		data.PaymentTerms, data.PaymentMethod = cfg.PayTerms, cfg.PayMethod
	}
	body, err := mailBodyTemplate(companyDir, docType, cfg.Language, data)
	if err != nil {
		return mail.Result{}, err
	}
	if body == "" {
		var b strings.Builder
		numberLabel := lb.InvoiceNr
		if docType == config.DocQuote {
			numberLabel = lb.QuoteNr
		}
		fmt.Fprintf(&b, "%s: %s\n", numberLabel, cfg.Invoice.Number)
		fmt.Fprintf(&b, "%s: %s\n", dateLabel, loc.FormatDate(dateValue))
		if dueValue != "" {
			fmt.Fprintf(&b, "%s: %s\n", dueLabel, loc.FormatDate(dueValue))
		}
		fmt.Fprintf(&b, "%s: %s\n", lb.Total, loc.FormatCurrency(gross, curr))
		if terms != "" {
			fmt.Fprintf(&b, "\n%s\n", terms)
		}
		fmt.Fprintf(&b, "\n%s\n", cfg.Company.Name)
		body = b.String()
	}

	subject := fmt.Sprintf("%s %s", title, cfg.Invoice.Number)
	attachment := fmt.Sprintf("%s %s.pdf", title, cfg.Invoice.Number)

	recipients := []string{cfg.Customer.Email}
	return mail.Send(cfg.Smtp, cfg.Company.Email, subject, body, attachment, pdf, recipients, cfg.Mail.CC, cfg.Smtp.BCC)
}

// ============================================================
// Definitions
// ============================================================

// prepareDefinition validates the schedule of a loaded definition
// before anything else happens: a recurring definition that cannot be
// interpreted must fail instead of silently skipping invoices.
func prepareDefinition(cfg *config.Config, docType config.DocType) error {
	if cfg.Schedule == nil {
		return nil
	}
	if docType != config.DocInvoice {
		return fmt.Errorf("schedule is only valid on invoice definitions, not offers")
	}
	return cfg.Schedule.Validate()
}

// applyDueDays derives the due date (and an offer's valid-until date)
// from the issue date plus invoice.due_days (valid_days), unless an
// explicit date is set.
func applyDueDays(cfg *config.Config) error {
	d, err := time.Parse("2006-01-02", cfg.Invoice.Date)
	if err != nil {
		return fmt.Errorf("the document needs an ISO issue date, got %q", cfg.Invoice.Date)
	}
	if cfg.Invoice.DueDays > 0 && cfg.Invoice.DueDate == "" {
		cfg.Invoice.DueDate = d.AddDate(0, 0, cfg.Invoice.DueDays).Format("2006-01-02")
	}
	if cfg.Invoice.ValidDays > 0 && cfg.Invoice.ValidUntil == "" {
		cfg.Invoice.ValidUntil = d.AddDate(0, 0, cfg.Invoice.ValidDays).Format("2006-01-02")
	}
	return nil
}

// listDefinitions returns the definition files in the invoices
// directory: *.yaml and *.yml, excluding local-override files (they
// override their siblings, they are not definitions themselves).
func listDefinitions(dir string) ([]string, error) {
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("definitions directory not found: %w", err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if ext != ".yaml" && ext != ".yml" {
			continue
		}
		if strings.Contains(e.Name(), ".local.") {
			continue
		}
		paths = append(paths, filepath.Join(dir, e.Name()))
	}
	return paths, nil
}

// ============================================================
// Rendering
// ============================================================

// renderOptions carries everything renderDocument needs besides the
// config itself.
type renderOptions struct {
	// Output is an explicit output path; "" builds the default name in
	// OutDir.
	Output string
	OutDir string
	// ConfigDir is the definition's directory: custom template.html
	// files are looked up here.
	ConfigDir string

	HTML     bool
	Template string
	FPDF     bool
	// Zugferd attaches the e-invoice XML (invoices only).
	Zugferd bool
	// Preview writes the e-invoice XML next to the PDF instead of
	// embedding it, and no snapshot.
	Preview bool
}

// rendered names the files renderDocument wrote.
type rendered struct {
	PDF      string
	XML      string
	Snapshot string
	// Chrome reports that the HTML template and Chrome rendered the PDF
	// (not the built-in renderer).
	Chrome bool
}

// renderDocument renders cfg to its PDF and writes the sidecars: the
// e-invoice XML and the resolved snapshot. Every file is complete or
// not written at all; a failure to write any of them is an error,
// because a document is only issued once all of them exist.
func renderDocument(cfg *config.Config, docType config.DocType, loc *locale.Locale, ro renderOptions) (rendered, error) {
	if ro.Zugferd && docType != config.DocInvoice {
		return rendered{}, fmt.Errorf("refusing to attach an e-invoice to a %s (EN 16931 covers invoices only)", docType)
	}
	// The mandatory reverse charge note (§ 14a Abs. 5 UStG), unless the
	// config words it itself.
	if cfg.VAT.ReverseCharge && cfg.Notice == "" {
		cfg.Notice = loc.Labels.ReverseCharge
	}

	// Output path: "YYYYMMDD_<sender company>_Rechnung_<number>.pdf" (or
	// "Angebot_<number>"), dated on the issue date so a resumed issue
	// writes the same name. Underscores are the only separators:
	// semicolons are the POSIX shell command separator and spaces force
	// quoting in every script, kubectl cp and shell that touches the
	// out volume.
	out := ro.Output
	if out == "" {
		prefix := "Rechnung"
		if docType == config.DocQuote {
			prefix = "Angebot"
		}
		day := time.Now().Format("20060102")
		if d, err := time.Parse("2006-01-02", cfg.Invoice.Date); err == nil {
			day = d.Format("20060102")
		}
		company := config.SanitizeFilenamePart(cfg.Company.Name)
		nr := config.SanitizeFilenamePart(string(cfg.Invoice.Number))
		out = filepath.Join(ro.OutDir, fmt.Sprintf("%s_%s_%s_%s.pdf", day, company, prefix, nr))
	}
	result := rendered{PDF: out}

	var zugferdXML []byte
	if ro.Zugferd {
		var err error
		zugferdXML, err = zugferd.GenerateCII(cfg)
		if err != nil {
			return rendered{}, fmt.Errorf("generating ZUGFeRD XML: %w", err)
		}
	}
	stem := outputStem(out)

	// Render and embed into a staging file that replaces out only once the
	// PDF is complete. Ctrl-C or a SIGTERM stops Chrome and the run, so the
	// deferred cleanup of temp files (rendered HTML, browser profile,
	// staging PDF) still runs.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	usedFpdf := ro.FPDF
	err := writeReplacing(out, func(pdfPath string) error {
		if !usedFpdf {
			// HTML template → Chrome → PDF. Only a missing browser falls
			// back; a real Chrome failure must not silently swap the layout.
			err := render.FromTemplate(ctx, cfg, loc, docType, pdfPath, ro.Template, ro.ConfigDir)
			if errors.Is(err, render.ErrChromeNotFound) {
				fmt.Fprintf(os.Stderr, "Note: %v\n", err)
				fmt.Fprintln(os.Stderr, "Falling back to built-in renderer.")
				usedFpdf = true
			} else if err != nil {
				return err
			}
		}
		if usedFpdf {
			if err := pdfgen.Generate(cfg, loc, docType, pdfPath); err != nil {
				return err
			}
		}
		// Add the electronic invoice to whichever renderer produced the
		// PDF, without changing any rendered pages.
		if ro.Zugferd && !ro.Preview {
			// The XMP title names the invoice; the profile must match the
			// guideline ID the CII XML declares (urn:factur-x.eu:1p0:basic).
			title := fmt.Sprintf("%s %s", loc.Labels.InvoiceTitle, cfg.Invoice.Number)
			if err := pdfattach.EmbedFacturX(ctx, pdfPath, zugferdXML, title, "BASIC"); err != nil {
				return fmt.Errorf("could not embed ZUGFeRD XML: %w", err)
			}
		}
		// Interrupted during a step that does not watch ctx: drop the PDF.
		return ctx.Err()
	})
	stop()
	if err != nil {
		return rendered{}, err
	}
	result.Chrome = !usedFpdf

	// Sidecars are written only after the PDF is in place.
	if ro.Zugferd {
		result.XML = stem + "_factur-x.xml"
		if err := writePrivate(result.XML, zugferdXML); err != nil {
			return rendered{}, fmt.Errorf("writing the e-invoice XML: %w", err)
		}
	}
	if !ro.Preview {
		// The resolved snapshot: everything this document was generated
		// from, fully inlined — the record next to the PDF.
		result.Snapshot = stem + ".yaml"
		if err := writeSnapshot(result.Snapshot, cfg); err != nil {
			return rendered{}, fmt.Errorf("writing the snapshot: %w", err)
		}
	}
	if ro.HTML {
		html, err := render.HTML(cfg, loc, docType, ro.Template, ro.ConfigDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not render HTML: %v\n", err)
		} else if err := writePrivate(stem+".html", []byte(html)); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not save HTML: %v\n", err)
		}
	}
	return result, nil
}

// writeSnapshot writes the resolved, fully inlined config next to the
// PDF (0600: it contains customer and bank data).
func writeSnapshot(path string, cfg *config.Config) error {
	data, err := config.MarshalSnapshot(cfg)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("# Snapshot of %s — issued %s\n# Everything the document was generated from, fully inlined. The PDF\n# next to it is the issued document; the ledger (lists/) records the\n# hashes of both. Never edit this file.\n", cfg.Invoice.Number, cfg.Invoice.Date)
	return writePrivate(path, []byte(header+string(data)))
}

// ============================================================
// Main
// ============================================================

// replacedCommand explains where the old issuing commands went.
func replacedCommand(name string) error {
	return plain(fmt.Sprintf(`Error: "invoice %s" was replaced — the tool now assigns every number itself:
  invoice preview <definition>   render without issuing
  invoice issue <definition>     issue it (number, ledger record, mail)
See invoice help and docs/design/issuing.md.`, name))
}

// The commands return their errors; only main exits. execute maps an
// error to what the user sees and to the process's exit code, so a
// command can be called without ending the process.

// plainError is an error whose text is the complete message: it is
// printed as it is, without the "Error: " prefix — a usage line, or the
// count of a batch whose failures were printed as they happened.
type plainError struct{ msg string }

func (e *plainError) Error() string { return e.msg }

func plain(msg string) error { return &plainError{msg} }

// flagError is a command line the flag package refused. It has already
// printed the problem and the usage, so only the exit code is left.
type flagError struct{ err error }

func (e *flagError) Error() string { return e.err.Error() }
func (e *flagError) Unwrap() error { return e.err }

// errReported means everything there is to say was said already.
var errReported = errors.New("already reported")

// Exit codes: 0 success (and -h), 1 any failure, 2 a refused command line.
const (
	exitFailure = 1
	exitUsage   = 2
)

// execute runs one command line and returns the exit code.
func execute(args []string) int {
	err := dispatch(args)
	var refused *flagError
	var message *plainError
	switch {
	case err == nil, errors.Is(err, flag.ErrHelp):
		return 0
	case errors.As(err, &refused):
		return exitUsage
	case errors.Is(err, errReported):
	case errors.As(err, &message):
		fmt.Fprintln(os.Stderr, message.msg)
	default:
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	}
	return exitFailure
}

// dispatch runs the command the first argument names.
func dispatch(args []string) error {
	if len(args) < 1 {
		showHelp()
		return errReported
	}

	switch args[0] {
	case "help", "-h", "--help":
		showHelp()
	case "version", "-v", "--version":
		fmt.Printf("invoice %s (%s/%s)\n", buildVersion(), runtime.GOOS, runtime.GOARCH)
	case "init":
		return handleInit(args[1:])
	case "issue":
		return handleIssue(args[1:])
	case "preview":
		return handlePreview(args[1:])
	case "run":
		return handleRun(args[1:])
	case "run-due":
		fmt.Fprintln(os.Stderr, "Note: run-due is now invoice run")
		return handleRun(args[1:])
	case "send", "mail":
		return handleSend(args[1:])
	case "void":
		return handleVoid(args[1:])
	case "ledger":
		return handleLedger(args[1:])
	case "generate", "gen", "quote", "angebot":
		return replacedCommand(args[0])
	default:
		if hasDefinitionExt(args[0]) {
			return replacedCommand(args[0])
		}
		return plain(fmt.Sprintf("Unknown command %q — see invoice help", args[0]))
	}
	return nil
}

func main() {
	os.Exit(execute(os.Args[1:]))
}

// writeReplacing lets write fill a new 0600 file next to path and renames
// it onto path only when write succeeded and the data is on disk. The
// file is a fresh inode, so it never inherits a looser mode or an open
// reader from an older file, and a failure leaves the old file
// untouched. An existing symlink is resolved first so the link keeps
// pointing at the updated file. Owner-only permissions are a no-op on
// Windows/NTFS.
func writeReplacing(path string, write func(tmp string) error) error {
	target := path
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		target = resolved
	}
	// filepath.Split, not filepath.Dir: Dir cleans "link/.." lexically,
	// while the OS resolves it through the symlink.
	dir, base := filepath.Split(target)
	if dir == "" {
		dir = "."
	}
	f, err := os.CreateTemp(dir, "."+base+".*")
	if err != nil {
		return fmt.Errorf("could not create %s: %w", path, err)
	}
	tmp := f.Name()
	err = f.Close()
	if err == nil {
		err = write(tmp)
	}
	if err == nil {
		err = syncFile(tmp)
	}
	if err == nil {
		err = os.Rename(tmp, target)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// syncFile flushes a written file to stable storage before it is
// renamed into place.
func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	err = f.Sync()
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}

// outputStem is out without a ".pdf" extension; sidecar names and the
// Paperless title derive from it. Only ".pdf" is stripped: for
// "Rechnung 2026.001" filepath.Ext is ".001", which made the sidecars of
// 2026.001 and 2026.002 overwrite each other.
func outputStem(out string) string {
	if ext := filepath.Ext(out); strings.EqualFold(ext, ".pdf") {
		return strings.TrimSuffix(out, ext)
	}
	return out
}

func isFinite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// normalizeDates rewrites the dates a definition may carry to ISO 8601
// using the config's own language and format.
func normalizeDates(cfg *config.Config) {
	loc := cfg.Locale()
	for _, d := range []*string{&cfg.Invoice.Date, &cfg.Invoice.DueDate, &cfg.Invoice.ValidUntil} {
		if strings.TrimSpace(*d) == "" {
			continue
		}
		if t, err := loc.ParseDate(*d); err == nil {
			*d = t.Format("2006-01-02")
		}
	}
}

// writePrivate writes a file that contains customer/company PII and
// financial data with owner-only permissions.
func writePrivate(path string, data []byte) error {
	return writeReplacing(path, func(tmp string) error {
		return os.WriteFile(tmp, data, 0600)
	})
}
