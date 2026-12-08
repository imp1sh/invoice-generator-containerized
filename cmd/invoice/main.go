// Command invoice generates invoice and quote PDFs from YAML/TOML config
// files, with optional ZUGFeRD/Factur-X e-invoice XML embedding.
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
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"text/template"
	"time"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
	"github.com/imp1sh/invoice-generator-containerized/internal/mail"
	"github.com/imp1sh/invoice-generator-containerized/internal/paperless"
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
	fmt.Print(`invoice – PDF invoice & quote generator with E-Invoice / ZUGFeRD support

USAGE
  invoice generate <invoice.yaml> [flags] Generate invoice PDF (references resolved)
  invoice <invoice.yaml> [flags]          Generate invoice PDF (shorthand for generate)
  invoice quote <quote.yaml> [flags]      Generate quote (Angebot) PDF
  invoice run-due [flags]                 Generate due recurring invoices
  invoice send <snapshot.yaml|pdf>         Resend a generated invoice by email
  invoice init company [--lang <code>]    Create company config template
  invoice init invoice [--lang <code>]    Create invoice definition template
  invoice init quote [--lang <code>]      Create quote template
  invoice init customer                   Create a customer file template
  invoice init product                    Create a product file template
  invoice init paperless                  Create paperless.yaml upload config template
  invoice init template                   Extract HTML template for customization
  invoice version                         Show version
  invoice help                            Show this help

FLAGS (generate, quote, run-due)
  -company <path>            Load separate company config file
  -customers-dir <path>      Customer files directory (default: $INVOICE_CUSTOMERS_DIR,
                             $INVOICE_DATA_DIR/customers, ./customers)
  -products-dir <path>      Product files directory (default: $INVOICE_PRODUCTS_DIR,
                             $INVOICE_DATA_DIR/products, ./products)
  -invoices-dir <path>      Definition directory for run-due (default: $INVOICE_INVOICES_DIR,
                             $INVOICE_DATA_DIR/invoices, ./invoices)
  -o <path>                 Output PDF path (default: "<date>; <company>; Rechnung <nr>.pdf")
  -out-dir <path>           Default output directory (default: $INVOICE_OUT_DIR,
                             $INVOICE_DATA_DIR/out, next to the definition)
  -zugferd                  Embed ZUGFeRD/Factur-X XML (BASIC profile) — invoices only
  -lang <code>              Override language
  -html                     Also save the rendered HTML file
  -t <path>                 Use custom HTML template
  -fpdf                     Force built-in renderer (no Chrome needed)
  -paperless                Upload the generated PDF to Paperless-ngx
  -paperless-config <path>  Paperless config file (default: paperless.yaml next to the company config)
  -dry-run                  run-due: only print what would be generated
  -mail                     Email the invoice when it is issued (extends
                            mail: true / mail: {cc: [...]} in the definition)

RENDERERS
  Default: HTML template → Chrome/Chromium/Edge → PDF (best quality)
  If no browser is found, falls back to the built-in renderer.
  Use -fpdf to force the built-in renderer.
  Use -zugferd (or zugferd: true in the definition) to embed e-invoice
  XML into the selected PDF layout.

  Customize the design:
    invoice init template        Extract template.html
    (edit template.html)         Customize colors, fonts, layout
    invoice -t template.html ... Use your custom template

DATA DIRECTORY / REFERENCES
  Keep customers and products once, reference them per invoice:

    /data/company.yaml          your sender data
    /data/customers/acme.yaml   the customer referenced by "customer: acme"
    /data/products/hosting.yaml the product referenced by "product: hosting"
    /data/invoices/*.yaml        one definition per invoice
    /data/out/                   generated PDFs + resolved snapshots

  An invoice definition references instead of duplicating:

    customer: acme
    invoice:
      number: 2026-014           # required for manual generation
      due_days: 14                # due_date = date + 14
    items:
      - product: hosting
        quantity: 1
        comment: "January 2026"   # optional sub-line on the invoice
    zugferd: true                 # embed the e-invoice XML
    mail: true                    # email on issue (default: not emailed)
    # mail:
    #   cc: [billing@client.de]  # ... with additional receivers

  Every generation also writes a resolved snapshot YAML next to the
  PDF: company, customer and items fully inlined, so the invoice is
  re-renderable byte-for-byte even after customer or product files
  change. The snapshot also numbers run-due invoices (YYYY-NNN).

  In a container, point INVOICE_DATA_DIR at the mounted data volume.
  Each directory can be overridden individually: INVOICE_COMPANY,
  INVOICE_CUSTOMERS_DIR, INVOICE_PRODUCTS_DIR, INVOICE_INVOICES_DIR,
  INVOICE_OUT_DIR.

EMAIL DELIVERY
  An invoice marked for delivery (mail: true, or -mail) is emailed to
  the customer's address when it is issued — including the invoices
  run-due generates. Delivery is layered: company.yaml sets the default
  (mail: true emails every invoice), a definition overrides it
  (mail: false opts out, mail: {cc: [...]} adds carbon copies), and
  -mail forces delivery on. Without any mail setting the invoice is NOT
  emailed: only the PDF and its snapshot are written to the out volume.
  The SMTP relay is configured once in company.yaml:

    smtp:
      host: mail.example.com
      port: 587                  # default 587
      encryption: starttls       # starttls (default) | tls | none
      username: rechnung@mycompany.de
      password: "app-password"   # TIP: keep it in company.local.yaml
      from: "My Company GmbH <rechnung@mycompany.de>"  # default: company.email
      bcc: [archive@mycompany.de]  # optional audit copy

  The mail: request is part of the invoice and its snapshot.
  Re-rendering a snapshot never delivers — reproduction is not
  issuance; resend an issued invoice explicitly with "invoice send".
  The subject and attachment follow the invoice language; the body comes
  from mail/<language>.tmpl on the company volume (Go text/template,
  see the README), falling back to the built-in localized body.
  A failed delivery keeps the generated invoice and fails the run;
  redeliver it with:

    invoice send /data/out/20260301_My_Company_GmbH_Rechnung_2026-001.yaml

RECURRING INVOICES (run-due)
  A definition with a schedule: block is recurring:

    schedule:
      every: month          # day | week | month | quarter | year
      on: 1                 # day of month (weekday for week)
      start: "2026-01-01"   # optional: first period
      end: "2027-12-31"     # optional: last period
      id: acme-hosting      # optional: stable identity across renames

  invoice run-due scans the invoices directory and generates every due
  period that has no snapshot yet, dated on the scheduled day and
  numbered from the archive. Run it daily from a Kubernetes CronJob;
  reruns are idempotent.

LOCAL CONFIG OVERRIDES
  Keep real company/bank data out of version control: next to
  company.yaml, create company.local.yaml with the same keys (for
  company.toml: company.local.toml) — it is loaded automatically and
  takes precedence over the tracked template. Add "*.local.*" to
  .gitignore (done automatically by "invoice init company").

LANGUAGES
  de  Deutsch          en  English         fr  Français
  es  Español          it  Italiano        nl  Nederlands
  pt  Português

CONFIGURATION
  Formats: YAML (.yaml) and TOML (.toml) for company configs and
  inline documents; customer/product references and schedules are
  YAML-only.

  Put your data in the data directory once, then per invoice only the
  customer reference and the product items in the definition:

    invoice generate /data/invoices/2026-03-acme.yaml

  Generate templates:
    invoice init company
    invoice init invoice
    invoice init customer
    invoice init product

CURRENCIES
  EUR, USD, GBP, CHF, JPY, SEK, NOK, DKK, PLN, CZK, HUF, TRY,
  INR, BRL, AUD, CAD, NZD, MXN, ZAR, KRW, THB, and more.

NUMBER FORMATS
  The 'language:' field auto-sets decimal/thousand separators and
  currency position. Override individual values under 'format:':

    format:
      decimal_separator: ","
      thousand_separator: "."
      currency_before: false
      currency_space: true
      date: "02.01.2006"

PAPERLESS UPLOAD
  With -paperless the generated PDF is automatically uploaded to a
  Paperless-ngx instance. Configure it once in paperless.yaml (url,
  api_key, tags):

    invoice init paperless
    (edit paperless.yaml, or keep the key in paperless.local.yaml)
    invoice -paperless generate /data/invoices/2026-03-acme.yaml

  A failed upload is a warning, not an error — the PDF is always kept
  locally either way.

E-INVOICE
  With -zugferd (or zugferd: true in the definition) an EN 16931
  compliant e-invoice is generated (invoices only, not quotes):
  - Factur-X / ZUGFeRD BASIC profile
  - CII XML embedded as factur-x.xml inside the PDF
  Mandatory in DE: reception since 2025, sending B2B from 2027-2028

ENVIRONMENT VARIABLES
  INVOICE_DATA_DIR          Base directory: company/, customers/,
                            products/, invoices/, out/ below it
  INVOICE_COMPANY           Company config file (like -company)
  INVOICE_CUSTOMERS_DIR     Customer files directory
  INVOICE_PRODUCTS_DIR      Product files directory
  INVOICE_INVOICES_DIR      Definition directory for run-due
  INVOICE_OUT_DIR           Output directory for generated PDFs
  INVOICE_SMTP_PASSWORD     Overrides smtp.password from company.yaml —
                            inject the relay credential from a secret
                            manager (Kubernetes secretKeyRef) instead of
                            writing it into any config file
  INVOICE_CHROME            Path to a specific Chrome/Chromium/Edge binary
  INVOICE_CHROME_NO_SANDBOX  "1" disables Chrome's inner sandbox. Opt-in for
                            hosts that block unprivileged user namespaces
                            (e.g. Talos: user.max_user_namespaces=0) — the
                            pod/container boundary then provides isolation
  INVOICE_FONT_REGULAR      Path to a TTF font for the built-in renderer
  INVOICE_FONT_BOLD         Path to the matching bold TTF font

EXAMPLES
  invoice generate invoice.yaml
  invoice generate -zugferd invoice.yaml
  invoice generate /data/invoices/2026-03-acme.yaml
  invoice quote quote.yaml
  invoice run-due --dry-run
  invoice -t template.html generate invoice.yaml
  invoice init template
`)
}

// ============================================================
// CLI: Init templates
// ============================================================

// parseInterspersed parses flags that appear before or after positional
// arguments and returns the positionals. The help documents
// "invoice <file> [flags]" and "invoice init company --lang en", but the
// flag package alone stops at the first positional and silently ignored
// every flag after it.
func parseInterspersed(fs *flag.FlagSet, args []string) []string {
	var positional []string
	for {
		before := len(args)
		_ = fs.Parse(args) // flag.ExitOnError already terminates the process on a parse error
		rest := fs.Args()
		if len(rest) == 0 {
			return positional
		}
		// fs.Parse consumed a "--": everything after it is positional.
		if consumed := before - len(rest); consumed > 0 && args[consumed-1] == "--" {
			return append(positional, rest...)
		}
		positional = append(positional, rest[0])
		args = rest[1:]
	}
}

func handleInit(args []string) {
	fs := flag.NewFlagSet("init", flag.ExitOnError)
	lang := fs.String("lang", "de", "Template language")
	positional := parseInterspersed(fs, args)

	if len(positional) < 1 || len(positional) > 2 {
		fmt.Fprintln(os.Stderr, "Usage: invoice init company|invoice|quote|customer [name]|product [name]|paperless|template [--lang de]")
		os.Exit(1)
	}
	kind := positional[0]
	name := ""
	if len(positional) == 2 {
		name = positional[1]
	}
	switch kind {
	case "company":
		writeTemplate("company.yaml", companyTemplate(*lang))
		ensureGitignoreHasLocalOverridePattern()
	case "invoice":
		writeTemplate("invoice.yaml", invoiceTemplate(*lang))
		scaffoldReferences("acme", "hosting")
	case "quote":
		writeTemplate("quote.yaml", quoteTemplate(*lang))
		scaffoldReferences("acme", "hosting")
	case "customer", "product":
		if name == "" {
			name = kind
		}
		if kind == "customer" {
			writeTemplate(name+".yaml", customerTemplate())
		} else {
			writeTemplate(name+".yaml", productTemplate())
		}
		fmt.Printf("Move it to %ss/ so invoice definitions can reference it (%s: %s).\n",
			kind, kind, name)
	case "paperless":
		writeTemplate("paperless.yaml", paperlessTemplate())
		ensureGitignoreHasLocalOverridePattern()
	case "template":
		if name != "" {
			fmt.Fprintln(os.Stderr, "Error: init template does not take a name")
			os.Exit(1)
		}
		writeTemplate("template.html", render.DefaultTemplate())
	default:
		fmt.Fprintf(os.Stderr, "Unknown template: %s (expected: company, invoice, quote, customer, product, paperless, or template)\n", kind)
		os.Exit(1)
	}
}

func writeTemplate(filename, content string) {
	if _, err := os.Stat(filename); err == nil {
		fmt.Fprintf(os.Stderr, "%s already exists. Delete or rename it, then try again.\n", filename)
		os.Exit(1)
	}
	if err := os.WriteFile(filename, []byte(content), 0600); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("Template created: %s\n", filename)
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
// CLI: Generate invoice or quote
// ============================================================

// generateFlags is the shared flag set of the generate, quote and
// run-due commands.
type generateFlags struct {
	companyPath     *string
	customersDir    *string
	productsDir     *string
	invoicesDir     *string
	outputPath      *string
	outDir          *string
	zugferdFlag     *bool
	lang            *string
	htmlOut         *bool
	tmplPath        *string
	useFpdf         *bool
	paperlessFlag   *bool
	paperlessConfig *string
	dryRun          *bool
	mail            *bool
}

// newGenerateFlagSet declares the flags shared by generate, quote and
// run-due. The returned struct carries the flag pointers; the caller
// reads them after parsing.
func newGenerateFlagSet(name string) (fs *flag.FlagSet, fl *generateFlags) {
	fs = flag.NewFlagSet(name, flag.ExitOnError)
	fl = &generateFlags{
		companyPath:     fs.String("company", "", "Company config file"),
		customersDir:    fs.String("customers-dir", "", "Customer files directory"),
		productsDir:     fs.String("products-dir", "", "Product files directory"),
		invoicesDir:     fs.String("invoices-dir", "", "Definition directory for run-due"),
		outputPath:      fs.String("o", "", "Output PDF path"),
		outDir:          fs.String("out-dir", "", "Default output directory"),
		zugferdFlag:     fs.Bool("zugferd", false, "Embed ZUGFeRD/Factur-X XML"),
		lang:            fs.String("lang", "", "Override language"),
		htmlOut:         fs.Bool("html", false, "Also save HTML file"),
		tmplPath:        fs.String("t", "", "Custom HTML template path"),
		useFpdf:         fs.Bool("fpdf", false, "Use built-in renderer (no Chrome)"),
		paperlessFlag:   fs.Bool("paperless", false, "Upload the generated PDF to Paperless-ngx"),
		paperlessConfig: fs.String("paperless-config", "", "Paperless config file (default: paperless.yaml next to the company config)"),
		dryRun:          fs.Bool("dry-run", false, "Only print what would be generated"),
		mail:            fs.Bool("mail", false, "Email the invoice (overrides/extends mail: in the definition)"),
	}
	return fs, fl
}

// renderOptions carries everything renderDocument needs besides the
// config itself.
type renderOptions struct {
	// Output is the explicit -o path; "" builds the default name.
	Output string
	// OutDir is the directory for the default name; "" writes next to
	// the definition file (ConfigDir).
	OutDir string
	// ConfigDir is the directory of the definition file: custom
	// template.html files are looked up here.
	ConfigDir string
	// PaperlessSearchDir is where the default paperless.yaml is looked
	// up (next to the company config when one was loaded).
	PaperlessSearchDir string

	HTML            bool
	Template        string
	FPDF            bool
	Zugferd         bool // effective: -zugferd flag or zugferd: true in the definition
	Paperless       bool
	PaperlessConfig string
}

func handleGenerate(docType config.DocType, args []string) {
	fsName := "invoice"
	if docType == config.DocQuote {
		fsName = "quote"
	}
	fs, fl := newGenerateFlagSet(fsName)
	positional := parseInterspersed(fs, args)

	if len(positional) == 0 {
		fmt.Fprintln(os.Stderr, "Error: specify a config file\nHelp: invoice help")
		os.Exit(1)
	}
	if len(positional) > 1 {
		fmt.Fprintf(os.Stderr, "Error: expected one config file, got %d arguments: %s\n", len(positional), strings.Join(positional, " "))
		os.Exit(1)
	}
	if *fl.zugferdFlag && docType == config.DocQuote {
		fmt.Fprintln(os.Stderr, "Error: -zugferd is only valid for invoices, not quotes (ZUGFeRD/EN 16931 covers invoices only)")
		os.Exit(1)
	}

	configPath, err := filepath.Abs(positional[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if _, err := os.Stat(configPath); err != nil {
		fmt.Fprintf(os.Stderr, "File not found: %s\n", configPath)
		os.Exit(1)
	}

	dirs := resolveDirs(*fl.companyPath, *fl.customersDir, *fl.productsDir, *fl.invoicesDir, *fl.outDir, configPath)

	// Layer the configs key by key: company.yaml, company.local.yaml,
	// invoice.yaml, invoice.local.yaml — every key a later file sets wins.
	cfg := &config.Config{}
	companyLoaded := loadCompanyConfig(cfg, dirs, configPath)
	overridePath, err := config.LoadInto(cfg, configPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading config: %v\n", err)
		os.Exit(1)
	}
	if overridePath != "" {
		fmt.Printf("Using local override:  %s\n", overridePath)
	}

	// The per-language sender texts apply to definitions, not to
	// resolved snapshots: a snapshot already carries the final texts,
	// and re-rendering it must reproduce the invoice exactly.
	if cfg.Document == "" {
		config.ApplyLanguageOverrides(cfg)
	}

	// Reproduction vs issuance: a resolved snapshot (cfg.Document is set)
	// re-renders an issued invoice and never delivers — delivery is the
	// explicit `invoice send` verb. Captured before cfg.Document is
	// overwritten below.
	fromSnapshot := cfg.Document != ""

	// A resolved snapshot records whether it is an invoice or a quote:
	// re-rendering and resending use the right labels. Re-check the
	// quote/zugferd combination against the effective type.
	if cfg.Document == config.DocQuote {
		docType = config.DocQuote
		if *fl.zugferdFlag {
			fmt.Fprintln(os.Stderr, "Error: -zugferd is only valid for invoices, not quotes (ZUGFeRD/EN 16931 covers invoices only)")
			os.Exit(1)
		}
	}

	if err := prepareDefinition(cfg, docType); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// Dates are written in the config file's language; read them before
	// -lang changes it, so "05/03/2026" in a French file stays 5 March.
	normalizeDates(cfg)

	// Override language
	if *fl.lang != "" {
		cfg.Language = *fl.lang
	}
	if cfg.Language != "" && !locale.Supported(cfg.Language) {
		fmt.Fprintf(os.Stderr, "Note: unknown language %q, using German (supported: %s)\n", cfg.Language, strings.Join(locale.SupportedLanguages(), ", "))
	}

	// Resolve the customer and product references against the data dirs.
	if err := config.Resolve(cfg, config.Dirs{Customers: dirs.Customers, Products: dirs.Products}); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// due_date = date + due_days, when due_date is not set explicitly.
	if err := applyDueDays(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// A manually generated invoice of a scheduled definition is marked
	// with its billing period, so run-due does not invoice it twice.
	markRecurringPeriod(cfg, docType, configPath)

	validate(cfg, docType)

	// The snapshot records the document type for re-rendering/resending.
	cfg.Document = docType

	// Delivery by email is part of issuance: everything needed must be
	// in place before the invoice is generated — a marked invoice must
	// never silently go undelivered. Re-rendering a snapshot is
	// reproduction, not issuance: it never delivers, and -mail is
	// rejected — the explicit `invoice send` verb is the only way to
	// deliver an issued invoice again.
	applySMTPEnv(cfg)
	if fromSnapshot {
		if *fl.mail {
			fmt.Fprintln(os.Stderr, "Error: -mail is not valid when re-rendering a snapshot — re-rendering never delivers; use `invoice send <snapshot>` to resend")
			os.Exit(1)
		}
		if cfg.Mail.Enabled {
			fmt.Println("Re-rendered without delivery — use `invoice send` to resend")
		}
	} else if cfg.Mail.Enabled || *fl.mail {
		if err := validateMailDelivery(cfg); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
	}

	loc := locale.Resolve(cfg.Language, locale.Formatting{
		DateFmt:        cfg.Formatting.DateFmt,
		DecimalSep:     cfg.Formatting.DecimalSep,
		ThousandSep:    cfg.Formatting.ThousandSep,
		CurrencySymbol: cfg.Formatting.CurrencySymbol,
		CurrencyBefore: cfg.Formatting.CurrencyBefore,
		CurrencySpace:  cfg.Formatting.CurrencySpace,
	})

	outPath, err := renderDocument(cfg, docType, loc, renderOptions{
		Output:             *fl.outputPath,
		OutDir:             dirs.Out,
		ConfigDir:          filepath.Dir(configPath),
		PaperlessSearchDir: companyDirOrConfigDir(companyLoaded, configPath),
		HTML:               *fl.htmlOut,
		Template:           *fl.tmplPath,
		FPDF:               *fl.useFpdf,
		Zugferd:            *fl.zugferdFlag || cfg.Zugferd,
		Paperless:          *fl.paperlessFlag,
		PaperlessConfig:    *fl.paperlessConfig,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	// Email the freshly issued invoice to the customer (mail: true in
	// the definition or via the company default, or forced with -mail).
	// A snapshot re-render never reaches this block.
	if !fromSnapshot && (cfg.Mail.Enabled || *fl.mail) {
		if err := mailInvoice(cfg, docType, loc, outPath, companyDirOrConfigDir(companyLoaded, configPath)); err != nil {
			fmt.Fprintf(os.Stderr, "Error: the invoice was generated but not delivered: %v\n", err)
			fmt.Fprintf(os.Stderr, "Deliver it manually: invoice send %s\n", snapshotPathFor(outPath))
			os.Exit(1)
		}
		fmt.Println(mailDeliveredLine(cfg))
	}
}

// snapshotPathFor is the resolved-snapshot sidecar path of a PDF path.
func snapshotPathFor(pdfPath string) string {
	return outputStem(pdfPath) + ".yaml"
}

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
// invoice by email is configured: the SMTP relay from company.yaml and
// the customer's email address.
func validateMailDelivery(cfg *config.Config) error {
	if cfg.Smtp == nil || cfg.Smtp.Host == "" {
		return fmt.Errorf("the invoice is marked for delivery (mail: true) but no SMTP relay is configured — set the smtp: block in company.yaml")
	}
	if err := mail.Validate(cfg.Smtp, cfg.Company.Email); err != nil {
		return err
	}
	if strings.TrimSpace(cfg.Customer.Email) == "" {
		return fmt.Errorf("customer %q has no email address — add an email: to the customer file %q", cfg.Customer.Name, "customers/<name>.yaml")
	}
	return nil
}

// mailInvoice sends the generated invoice PDF to the customer. The
// subject and body follow the invoice's language; the message carries
// the invoice PDF as its attachment and the carbon copies from the
// definition (mail: {cc: [...]}) and company.yaml (smtp: bcc:).
// mailTemplateData is the data context of the per-language mail body
// templates (mail/<language>.tmpl on the company volume). All values
// are pre-formatted in the invoice's language, so a template needs no
// formatting logic of its own.
type mailTemplateData struct {
	Language        string // effective invoice language (de, en, …)
	Title           string // localized document title ("Rechnung", "Invoice", …)
	InvoiceNumber   string
	InvoiceDate     string // formatted
	DueDate         string // formatted; "" when the document has none
	Total           string // formatted gross total
	PaymentTerms    string
	PaymentMethod   string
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

// mailLanguage normalizes the invoice language exactly like the locale
// resolution does: an unset language means German, the tool's default.
func mailLanguage(language string) string {
	if language == "" {
		return "de"
	}
	return language
}

// mailBodyTemplate renders mail/<language>.tmpl from the company
// volume. It returns "" when the file does not exist — the caller then
// falls back to the built-in localized body. A template that exists but
// cannot be parsed or executed fails the delivery: a broken template
// must never silently send a half-filled mail.
func mailBodyTemplate(companyDir, language string, data mailTemplateData) (string, error) {
	if companyDir == "" {
		return "", nil
	}
	path := filepath.Join(companyDir, "mail", language+".tmpl")
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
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

// mailInvoice sends the generated invoice PDF to the customer. The body
// comes from the per-language template mail/<language>.tmpl on the
// company volume when present, otherwise from the built-in localized
// body. The subject and the attachment name follow the invoice's
// language (the localized document title plus the number).
func mailInvoice(cfg *config.Config, docType config.DocType, loc *locale.Locale, pdfPath, companyDir string) error {
	pdf, err := os.ReadFile(pdfPath)
	if err != nil {
		return fmt.Errorf("could not read the generated PDF for delivery: %w", err)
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
	// words — the invoice data it interpolates is the same.
	data := mailTemplateData{
		Language:        mailLanguage(cfg.Language),
		Title:           title,
		InvoiceNumber:   string(cfg.Invoice.Number),
		InvoiceDate:     loc.FormatDate(dateValue),
		Total:           loc.FormatCurrency(gross, curr),
		PaymentTerms:    cfg.PayTerms,
		PaymentMethod:   cfg.PayMethod,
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
	body, err := mailBodyTemplate(companyDir, data.Language, data)
	if err != nil {
		return err
	}
	if body == "" {
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %s\n", lb.InvoiceNr, cfg.Invoice.Number)
		fmt.Fprintf(&b, "%s: %s\n", dateLabel, loc.FormatDate(dateValue))
		if dueValue != "" {
			fmt.Fprintf(&b, "%s: %s\n", dueLabel, loc.FormatDate(dueValue))
		}
		fmt.Fprintf(&b, "%s: %s\n", lb.Total, loc.FormatCurrency(gross, curr))
		if cfg.PayTerms != "" {
			fmt.Fprintf(&b, "\n%s\n", cfg.PayTerms)
		}
		fmt.Fprintf(&b, "\n%s\n", cfg.Company.Name)
		body = b.String()
	}

	subject := fmt.Sprintf("%s %s", title, cfg.Invoice.Number)
	attachment := fmt.Sprintf("%s %s.pdf", title, cfg.Invoice.Number)

	recipients := []string{cfg.Customer.Email}
	return mail.Send(cfg.Smtp, cfg.Company.Email, subject, body, attachment, pdf, recipients, cfg.Mail.CC, cfg.Smtp.BCC)
}

// prepareDefinition validates the schedule of a loaded definition
// before anything else happens: a recurring definition that cannot be
// interpreted must fail the run instead of silently skipping invoices.
func prepareDefinition(cfg *config.Config, docType config.DocType) error {
	if cfg.Schedule == nil {
		return nil
	}
	if docType != config.DocInvoice {
		return fmt.Errorf("schedule is only valid on invoice definitions, not quotes")
	}
	return cfg.Schedule.Validate()
}

// loadCompanyConfig layers the company config (from -company,
// INVOICE_COMPANY or $INVOICE_DATA_DIR/company.yaml) under the
// definition. It returns the company config path when one was loaded,
// "" otherwise. An explicitly requested company file (flag or env)
// must exist — an invoice must never silently lose its sender.
func loadCompanyConfig(cfg *config.Config, dirs DataDirs, configPath string) string {
	if dirs.Company == "" {
		return ""
	}
	if _, err := os.Stat(dirs.Company); err != nil {
		if dirs.CompanyRequired {
			fmt.Fprintf(os.Stderr, "Company config not found: %s\n", dirs.Company)
			os.Exit(1)
		}
		return ""
	}
	overridePath, err := config.LoadInto(cfg, dirs.Company)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error loading company config: %v\n", err)
		os.Exit(1)
	}
	if overridePath != "" {
		fmt.Printf("Using local override:  %s\n", overridePath)
	}
	return dirs.Company
}

func companyDirOrConfigDir(companyPath, configPath string) string {
	if companyPath != "" {
		return filepath.Dir(companyPath)
	}
	return filepath.Dir(configPath)
}

// validate checks the merged, resolved config before rendering.
func validate(cfg *config.Config, docType config.DocType) {
	// Defaults
	if cfg.Currency == "" {
		cfg.Currency = "EUR"
	}
	if cfg.Company.Name == "" {
		fmt.Fprintln(os.Stderr, "Error: company.name is required (set it in company.yaml or in the definition)")
		os.Exit(1)
	}
	if cfg.Customer.Name == "" {
		fmt.Fprintln(os.Stderr, "Error: customer.name is required (reference a customer file via 'customer: <name>' or inline the address data)")
		os.Exit(1)
	}
	if len(cfg.Items) == 0 {
		fmt.Fprintln(os.Stderr, "Error: at least one position is required")
		os.Exit(1)
	}
	for i, it := range cfg.Items {
		if !isFinite(it.Quantity) || !isFinite(it.Price) {
			fmt.Fprintf(os.Stderr, "Error: items[%d]: quantity and price must be numbers\n", i+1)
			os.Exit(1)
		}
	}
	if strings.TrimSpace(string(cfg.Invoice.Number)) == "" {
		fmt.Fprintln(os.Stderr, "Error: invoice.number is required (run-due assigns numbers for scheduled definitions)")
		os.Exit(1)
	}
	// numbering.first protects a per-year sequence continued from an
	// earlier system: a manually chosen YYYY-NNN number below the floor
	// is rejected. Snapshot re-renders are exempt — an issued invoice
	// stays reproducible even if the floor is configured later.
	if cfg.Document == "" && docType == config.DocInvoice {
		if y, n, ok := config.NumberParts(string(cfg.Invoice.Number)); ok {
			if floor := cfg.Numbering.First[y]; floor > 0 && n < floor {
				fmt.Fprintf(os.Stderr, "Error: invoice.number %s is below the configured floor %04d-%03d (numbering.first for %d)\n", cfg.Invoice.Number, y, floor, y)
				os.Exit(1)
			}
		}
	}
	if cfg.Invoice.DueDays < 0 {
		fmt.Fprintln(os.Stderr, "Error: invoice.due_days must not be negative")
		os.Exit(1)
	}
	if cfg.VAT.ReverseCharge && strings.TrimSpace(cfg.Customer.VatID) == "" {
		// § 14a UStG: a reverse charge invoice names the customer's VAT ID.
		fmt.Fprintln(os.Stderr, "Error: customer.vat_id is required when vat.reverse_charge is true")
		os.Exit(1)
	}
	if cfg.VAT.Liable && !cfg.VAT.ReverseCharge && cfg.VAT.Rate <= 0 {
		// Otherwise the PDF silently shows no VAT while the e-invoice
		// declares standard-rated VAT at 0% (EN 16931 BR-S-05).
		fmt.Fprintln(os.Stderr, "Error: vat.rate must be greater than 0 when vat.liable is true (set vat.liable: false for VAT-exempt invoices)")
		os.Exit(1)
	}
}

// applyDueDays derives the due date from the invoice date plus
// invoice.due_days, unless an explicit due_date is set. After
// normalizeDates, parseable dates are ISO; an unparseable date is left
// untouched and so is its due date.
func applyDueDays(cfg *config.Config) error {
	if cfg.Invoice.DueDays <= 0 || cfg.Invoice.DueDate != "" {
		return nil
	}
	d, err := time.Parse("2006-01-02", cfg.Invoice.Date)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Note: invoice.due_days ignored — date %q is not an ISO date\n", cfg.Invoice.Date)
		return nil
	}
	cfg.Invoice.DueDate = d.AddDate(0, 0, cfg.Invoice.DueDays).Format("2006-01-02")
	return nil
}

// markRecurringPeriod records the billing period of a manually
// generated invoice of a scheduled definition, so a later run-due does
// not invoice the same period twice. The period is derived from the
// invoice date; an unparseable date cannot mark the period and only
// gets a note.
func markRecurringPeriod(cfg *config.Config, docType config.DocType, configPath string) {
	if cfg.Schedule == nil || cfg.Recurring != nil {
		return
	}
	d, err := time.Parse("2006-01-02", cfg.Invoice.Date)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Note: no billing period marked — invoice.date %q is not an ISO date; run-due may re-invoice this period\n", cfg.Invoice.Date)
		return
	}
	cfg.Recurring = &config.Recurring{
		Definition: definitionID(cfg.Schedule, configPath),
		Period:     cfg.Schedule.PeriodOf(d).Key,
	}
}

// definitionID is the identity of a recurring definition: schedule.id
// or, by default, the definition file's base name. Renaming the file
// changes the identity — set an explicit id before renaming.
func definitionID(schedule *config.Schedule, configPath string) string {
	if schedule.ID != "" {
		return schedule.ID
	}
	ext := filepath.Ext(configPath)
	return strings.TrimSuffix(filepath.Base(configPath), ext)
}

// ============================================================
// CLI: run-due — generate due recurring invoices
// ============================================================

// handleRunDue scans the invoices directory for recurring definitions
// and generates every due period that has no snapshot yet. A single
// Kubernetes CronJob can run it daily: due periods are idempotent, a
// rerun or a retried pod never double-invoices.
func handleRunDue(args []string) {
	fs, fl := newGenerateFlagSet("run-due")
	positional := parseInterspersed(fs, args)
	if len(positional) != 0 {
		fmt.Fprintf(os.Stderr, "Error: run-due takes no file arguments (got %d)\n", len(positional))
		os.Exit(1)
	}

	dirs := resolveDirs(*fl.companyPath, *fl.customersDir, *fl.productsDir, *fl.invoicesDir, *fl.outDir, "")
	if dirs.Out == "" {
		dirs.Out = "out"
	}
	if err := os.MkdirAll(dirs.Out, 0750); err != nil {
		fmt.Fprintf(os.Stderr, "Error: cannot create output directory %s: %v\n", dirs.Out, err)
		os.Exit(1)
	}

	now := time.Now()
	archive, err := config.ScanArchive(dirs.Out)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error scanning the output directory %s: %v\n", dirs.Out, err)
		os.Exit(1)
	}
	initialArchive := len(archive)

	definitions, err := listDefinitions(dirs.Invoices)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error listing definitions in %s: %v\n", dirs.Invoices, err)
		os.Exit(1)
	}

	failures := 0
	for _, path := range definitions {
		if err := runDueDefinition(path, dirs, now, &archive, fl); err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			failures++
		}
	}

	if len(definitions) == 0 {
		fmt.Printf("No invoice definitions found in %s\n", dirs.Invoices)
	} else if len(archive) == initialArchive {
		fmt.Println("Nothing due.")
	}
	if failures > 0 {
		fmt.Fprintf(os.Stderr, "%d definition(s) failed\n", failures)
		os.Exit(1)
	}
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

// runDueDefinition generates the due periods of one recurring
// definition. Generated entries are appended to archive so that
// subsequent number lookups (and periods) see them.
func runDueDefinition(path string, dirs DataDirs, now time.Time, archive *[]config.ArchiveEntry, fl *generateFlags) error {
	// Load company + definition, layering the company config first.
	cfg := &config.Config{}
	companyLoaded := loadCompanyConfig(cfg, dirs, path)
	overridePath, err := config.LoadInto(cfg, path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if overridePath != "" {
		fmt.Printf("Using local override:  %s\n", overridePath)
	}
	config.ApplyLanguageOverrides(cfg)
	if cfg.Schedule == nil {
		return nil // not recurring — run-due only handles scheduled definitions
	}
	if err := cfg.Schedule.Validate(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}

	defID := definitionID(cfg.Schedule, path)

	// Due periods: everything whose scheduled day has passed without a
	// generated snapshot. The enumeration starts at start, at the
	// earliest generated period (catching up after an outage), or at
	// the current period for a fresh definition.
	generated := map[string]bool{}
	for _, e := range *archive {
		if e.Recurring != nil && e.Recurring.Definition == defID {
			generated[e.Recurring.Period] = true
		}
	}
	anchor := now
	if start, _, _ := cfg.Schedule.Bounds(); !start.IsZero() {
		anchor = start
	} else if earliest := earliestPeriodDate(*archive, defID); !earliest.IsZero() {
		anchor = earliest
	}
	due := cfg.Schedule.DuePeriods(anchor, now, generated)
	if len(due) == 0 {
		return nil
	}

	// Resolve references once; each period only differs in number,
	// date and provenance.
	normalizeDates(cfg)
	if *fl.lang != "" {
		cfg.Language = *fl.lang
	}
	if err := config.Resolve(cfg, config.Dirs{Customers: dirs.Customers, Products: dirs.Products}); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	applySMTPEnv(cfg)

	for _, period := range due {
		// Fresh copy per period: the shared Items slice is only read.
		one := *cfg
		one.Invoice.Date = period.Date.Format("2006-01-02")
		one.Invoice.Number = config.DocNumber(config.NextNumber(*archive, period.Date.Year(), one.Numbering.First[period.Date.Year()]))
		one.Recurring = &config.Recurring{Definition: defID, Period: period.Key}
		if err := applyDueDays(&one); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		validate(&one, config.DocInvoice)

		// The snapshot records the document type; delivery by email is
		// part of issuance — validate before generating that everything
		// needed is configured.
		one.Document = config.DocInvoice
		deliver := one.Mail.Enabled || *fl.mail
		if deliver {
			if err := validateMailDelivery(&one); err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
		}

		loc := locale.Resolve(one.Language, locale.Formatting{
			DateFmt:        one.Formatting.DateFmt,
			DecimalSep:     one.Formatting.DecimalSep,
			ThousandSep:    one.Formatting.ThousandSep,
			CurrencySymbol: one.Formatting.CurrencySymbol,
			CurrencyBefore: one.Formatting.CurrencyBefore,
			CurrencySpace:  one.Formatting.CurrencySpace,
		})

		if *fl.dryRun {
			mailNote := ""
			if deliver {
				mailNote = fmt.Sprintf(", mail to %s", one.Customer.Email)
			}
			fmt.Printf("Would generate %s for %s (period %s, date %s%s)\n", one.Invoice.Number, path, period.Key, one.Invoice.Date, mailNote)
			// Register as generated so a dry run lists each missing
			// period exactly once and numbers the next one.
			*archive = append(*archive, config.ArchiveEntry{Number: string(one.Invoice.Number), Recurring: one.Recurring})
			continue
		}

		outPath, err := renderDocument(&one, config.DocInvoice, loc, renderOptions{
			Output:             *fl.outputPath,
			OutDir:             dirs.Out,
			ConfigDir:          filepath.Dir(path),
			PaperlessSearchDir: companyDirOrConfigDir(companyLoaded, path),
			HTML:               *fl.htmlOut,
			Template:           *fl.tmplPath,
			FPDF:               *fl.useFpdf,
			Zugferd:            *fl.zugferdFlag || one.Zugferd,
			Paperless:          *fl.paperlessFlag,
			PaperlessConfig:    *fl.paperlessConfig,
		})
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}

		// Deliver the issued invoice by email — mail: true in the
		// definition, or every invoice of this run with -mail. A failed
		// delivery fails the run (the CronJob reports it) but keeps the
		// generated invoice: deliver it manually with invoice send.
		if deliver {
			if err := mailInvoice(&one, config.DocInvoice, loc, outPath, companyDirOrConfigDir(companyLoaded, path)); err != nil {
				return fmt.Errorf("%s: the invoice was generated but not delivered: %w (deliver manually: invoice send %s)", path, err, snapshotPathFor(outPath))
			}
			fmt.Println(mailDeliveredLine(&one))
		}

		// The generated invoice extends the archive: later periods of
		// this run number after it and are marked as invoiced.
		*archive = append(*archive, config.ArchiveEntry{Number: string(one.Invoice.Number), Recurring: one.Recurring})
	}
	return nil
}

// handleSend redelivers an already generated invoice by email: it
// re-uses the exact PDF from the out volume and reads the mail request
// (recipients, carbon copies) from its resolved snapshot. It is the
// manual recovery path when a delivery failed — the invoice itself is
// never regenerated.
func handleSend(args []string) {
	fs := flag.NewFlagSet("send", flag.ExitOnError)
	companyPath := fs.String("company", "", "Company config file (smtp: relay)")
	customersDir := fs.String("customers-dir", "", "Customer files directory")
	productsDir := fs.String("products-dir", "", "Product files directory")
	invoicesDir := fs.String("invoices-dir", "", "Definition directory")
	outDir := fs.String("out-dir", "", "Output directory")
	positional := parseInterspersed(fs, args)

	if len(positional) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: invoice send <snapshot.yaml | invoice.pdf> — resends a generated invoice")
		os.Exit(1)
	}

	// The argument is either a resolved snapshot (…​.yaml) or the PDF
	// itself; the other side of the pair is derived from the stem.
	arg, err := filepath.Abs(positional[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if _, err := os.Stat(arg); err != nil {
		fmt.Fprintf(os.Stderr, "File not found: %s\n", arg)
		os.Exit(1)
	}
	stem := outputStemFor(arg)
	var snapshotPath, pdfPath string
	switch strings.ToLower(filepath.Ext(arg)) {
	case ".yaml", ".yml":
		snapshotPath, pdfPath = arg, stem+".pdf"
	default:
		snapshotPath, pdfPath = stem+".yaml", arg
	}
	if _, err := os.Stat(snapshotPath); err != nil {
		fmt.Fprintf(os.Stderr, "No resolved snapshot found for %s (expected %s): a snapshot is required to resend an invoice\n", arg, snapshotPath)
		os.Exit(1)
	}
	if _, err := os.Stat(pdfPath); err != nil {
		fmt.Fprintf(os.Stderr, "No PDF found for %s (expected %s)\n", arg, pdfPath)
		os.Exit(1)
	}

	// Layer company.yaml (the SMTP relay, the fallback sender) under
	// the snapshot (which carries the customer with the email address
	// and the mail: request with its carbon copies).
	dirs := resolveDirs(*companyPath, *customersDir, *productsDir, *invoicesDir, *outDir, snapshotPath)
	cfg := &config.Config{}
	if dirs.Company != "" {
		if _, err := os.Stat(dirs.Company); err == nil {
			if _, err := config.LoadInto(cfg, dirs.Company); err != nil {
				fmt.Fprintf(os.Stderr, "Error loading company config: %v\n", err)
				os.Exit(1)
			}
		}
	}
	if _, err := config.LoadInto(cfg, snapshotPath); err != nil {
		fmt.Fprintf(os.Stderr, "Error loading snapshot: %v\n", err)
		os.Exit(1)
	}
	if !cfg.Mail.Enabled {
		fmt.Fprintln(os.Stderr, "Error: the snapshot does not request email delivery (mail: true missing) — nothing to send")
		os.Exit(1)
	}
	applySMTPEnv(cfg)
	if err := validateMailDelivery(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}

	loc := locale.Resolve(cfg.Language, locale.Formatting{
		DateFmt:        cfg.Formatting.DateFmt,
		DecimalSep:     cfg.Formatting.DecimalSep,
		ThousandSep:    cfg.Formatting.ThousandSep,
		CurrencySymbol: cfg.Formatting.CurrencySymbol,
		CurrencyBefore: cfg.Formatting.CurrencyBefore,
		CurrencySpace:  cfg.Formatting.CurrencySpace,
	})
	companyDir := ""
	if dirs.Company != "" {
		companyDir = filepath.Dir(dirs.Company)
	}
	if err := mailInvoice(cfg, cfg.Document, loc, pdfPath, companyDir); err != nil {
		fmt.Fprintf(os.Stderr, "Error: delivery failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(mailDeliveredLine(cfg))
}

// mailDeliveredLine is the audit line printed after a successful
// delivery: it names every recipient, so a CronJob log shows exactly
// which invoices went to whom.
func mailDeliveredLine(cfg *config.Config) string {
	line := fmt.Sprintf("Invoice mailed to %s", cfg.Customer.Email)
	if len(cfg.Mail.CC) > 0 {
		line += ", cc: " + strings.Join(cfg.Mail.CC, ", ")
	}
	if cfg.Smtp != nil && len(cfg.Smtp.BCC) > 0 {
		line += " (bcc: " + strings.Join(cfg.Smtp.BCC, ", ") + ")"
	}
	return line
}

// outputStemFor strips a .pdf/.yaml/.yml extension; mail names its
// sidecars after the same stem.
func outputStemFor(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".pdf", ".yaml", ".yml":
		return strings.TrimSuffix(path, filepath.Ext(path))
	default:
		return path
	}
}

// earliestPeriodDate returns the scheduled date of the earliest
// generated period of this definition (zero if none was generated).
// The anchor for the next run starts at that period, so a missed
// period (cluster outage, skipped CronJob) is still invoiced.
func earliestPeriodDate(entries []config.ArchiveEntry, defID string) time.Time {
	var earliest time.Time
	for _, e := range entries {
		if e.Recurring == nil || e.Recurring.Definition != defID {
			continue
		}
		d, err := parsePeriodKey(e.Recurring.Period)
		if err != nil {
			continue
		}
		if earliest.IsZero() || d.Before(earliest) {
			earliest = d
		}
	}
	return earliest
}

// parsePeriodKey turns a period key back into a date inside that
// period. The keys are generated by Schedule.PeriodOf; unknown keys are
// an error.
func parsePeriodKey(key string) (time.Time, error) {
	// YYYY-MM-DD, YYYY-MM and YYYY (month and day default to 1)
	for _, layout := range []string{"2006-01-02", "2006-01", "2006"} {
		if t, err := time.Parse(layout, key); err == nil {
			return t, nil
		}
	}
	// YYYY-Qn: the quarter's first month
	if len(key) == 7 && key[4] == '-' && key[5] == 'Q' && key[6] >= '1' && key[6] <= '4' {
		if y, err := time.Parse("2006", key[:4]); err == nil {
			q := int(key[6]-'0') - 1
			return time.Date(y.Year(), time.Month(q*3+1), 1, 0, 0, 0, 0, time.Local), nil
		}
	}
	// YYYY-Wnn: the ISO week's Monday (January 4 is always in week 1)
	if len(key) == 8 && key[4] == '-' && key[5] == 'W' {
		if y, err := time.Parse("2006", key[:4]); err == nil {
			if w := int(key[6]-'0')*10 + int(key[7]-'0'); w >= 1 && w <= 53 {
				jan4 := time.Date(y.Year(), time.January, 4, 0, 0, 0, 0, time.Local)
				monWeek1 := jan4.AddDate(0, 0, -((int(jan4.Weekday()) + 6) % 7))
				return monWeek1.AddDate(0, 0, (w-1)*7), nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("unknown period key %q", key)
}

// ============================================================
// Rendering
// ============================================================

// renderDocument renders cfg to its PDF, writes the requested sidecars
// plus the resolved snapshot, and reports the generated invoice on
// stdout. It returns the PDF path.
func renderDocument(cfg *config.Config, docType config.DocType, loc *locale.Locale, ro renderOptions) (string, error) {
	// The mandatory reverse charge note (§ 14a Abs. 5 UStG), unless the
	// config words it itself.
	if cfg.VAT.ReverseCharge && cfg.Notice == "" {
		cfg.Notice = loc.Labels.ReverseCharge
	}

	// Output path: "YYYYMMDD_<sender company>_Rechnung_<nr>.pdf" (or
	// "Angebot_<nr>" for a quote) — YYYYMMDD is the generation date, not
	// the invoice's own "datum" field, so re-running the tool later for
	// the same invoice number produces a distinctly named file rather
	// than silently overwriting an earlier draft. Underscores are the
	// only separators: semicolons are the POSIX shell command separator
	// (an unquoted name would execute the company as a command) and
	// spaces force quoting in every script, kubectl cp and shell that
	// touches the out volume.
	out := ro.Output
	if out == "" {
		prefix := "Rechnung"
		if docType == config.DocQuote {
			prefix = "Angebot"
		}
		created := time.Now().Format("20060102")
		company := config.SanitizeFilenamePart(cfg.Company.Name)
		nr := config.SanitizeFilenamePart(string(cfg.Invoice.Number))
		filename := fmt.Sprintf("%s_%s_%s_%s.pdf", created, company, prefix, nr)
		if ro.OutDir != "" {
			out = filepath.Join(ro.OutDir, filename)
		} else {
			out = filepath.Join(ro.ConfigDir, filename)
		}
	}

	// ZUGFeRD XML (invoices only — enforced by the caller)
	var zugferdXML []byte
	if ro.Zugferd {
		var err error
		zugferdXML, err = zugferd.GenerateCII(cfg)
		if err != nil {
			return "", fmt.Errorf("generating ZUGFeRD XML: %w", err)
		}
	}

	stem := outputStem(out)
	htmlPath := stem + ".html"

	// Render and embed into a staging file that replaces out only once the
	// PDF is complete: a failed run leaves the previous output and its
	// sidecars untouched instead of an incomplete PDF without the e-invoice.
	// Ctrl-C or a SIGTERM stops Chrome and the run, so the deferred cleanup
	// of temp files (rendered HTML, browser profile, staging PDF) still runs.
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
		// PDF, without changing any rendered pages. One path for all
		// renderers, so the fallback can't drop the XML and every output
		// gets the Factur-X /AF + /AFRelationship entries.
		if ro.Zugferd {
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
		return "", err
	}

	// Sidecars are written only after the PDF is in place, so a failed run
	// never leaves a copy of the customer data that does not match a PDF.
	if ro.Zugferd {
		xmlPath := stem + "_factur-x.xml"
		if err := writePrivate(xmlPath, zugferdXML); err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not save XML: %v\n", err)
		} else {
			fmt.Printf("ZUGFeRD XML:      %s\n", xmlPath)
		}
	}

	// The resolved snapshot: everything this invoice was generated from,
	// fully inlined — the reproducible record next to the PDF.
	if err := writeSnapshot(stem+".yaml", cfg); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not save snapshot: %v\n", err)
	} else {
		fmt.Printf("Snapshot:         %s\n", stem+".yaml")
	}

	// Optionally save HTML
	if ro.HTML {
		html, err := render.HTML(cfg, loc, docType, ro.Template, ro.ConfigDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not render HTML: %v\n", err)
		} else {
			if err := writePrivate(htmlPath, []byte(html)); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: could not save HTML: %v\n", err)
			} else {
				fmt.Printf("HTML saved:       %s\n", htmlPath)
			}
		}
	}

	// Optionally upload to Paperless-ngx. Non-fatal: the PDF has already
	// been generated and saved locally, so an unreachable/misconfigured
	// Paperless instance should not turn a successful generation into a
	// failed CLI run.
	if ro.Paperless {
		plPath := ro.PaperlessConfig
		if plPath == "" {
			plPath = filepath.Join(ro.PaperlessSearchDir, "paperless.yaml")
		} else if absP, absErr := filepath.Abs(plPath); absErr == nil {
			plPath = absP
		}
		plCfg, overridePath, plErr := paperless.LoadWithLocalOverride(plPath)
		if plErr != nil {
			fmt.Fprintf(os.Stderr, "Warning: could not load paperless config (%s): %v\n", plPath, plErr)
		} else {
			if overridePath != "" {
				fmt.Printf("Using local override:  %s\n", overridePath)
			}
			title := filepath.Base(stem)
			if err := paperless.Upload(plCfg, out, title); err != nil {
				fmt.Fprintf(os.Stderr, "Warning: paperless upload failed: %v\n", err)
			} else {
				fmt.Println("Uploaded to Paperless.")
			}
		}
	}

	docLabel := "Invoice"
	if docType == config.DocQuote {
		docLabel = "Quote"
	}
	fmt.Printf("%s created:  %s\n", docLabel, out)
	if ro.Zugferd {
		fmt.Println("  (with Factur-X/ZUGFeRD e-invoice, BASIC profile)")
	}
	if !usedFpdf {
		fmt.Println("  (rendered via HTML template + Chrome)")
	}
	return out, nil
}

// writeSnapshot writes the resolved, fully inlined config as the
// reproducible record of this invoice (0600: it contains customer and
// bank data).
func writeSnapshot(path string, cfg *config.Config) error {
	data, err := config.MarshalSnapshot(cfg)
	if err != nil {
		return err
	}
	header := fmt.Sprintf("# Resolved invoice snapshot — generated %s\n# The customer and product files may have changed since; this file\n# still re-renders the invoice exactly as it was generated.\n# Regenerate: invoice generate %s\n", time.Now().Format("2006-01-02 15:04"), path)
	return writePrivate(path, []byte(header+string(data)))
}

// ============================================================
// Main
// ============================================================

func main() {
	if len(os.Args) < 2 {
		showHelp()
		os.Exit(1)
	}

	switch os.Args[1] {
	case "help", "-h", "--help":
		showHelp()
	case "version", "-v", "--version":
		fmt.Printf("invoice %s (%s/%s)\n", buildVersion(), runtime.GOOS, runtime.GOARCH)
	case "init":
		handleInit(os.Args[2:])
	case "generate", "gen":
		handleGenerate(config.DocInvoice, os.Args[2:])
	case "send", "mail":
		handleSend(os.Args[2:])
	case "run-due":
		handleRunDue(os.Args[2:])
	case "quote", "angebot":
		handleGenerate(config.DocQuote, os.Args[2:])
	default:
		handleGenerate(config.DocInvoice, os.Args[1:])
	}
}

// writeReplacing lets write fill a new 0600 file next to path and renames
// it onto path only when write succeeded. The file is a fresh inode, so
// it never inherits a looser mode or an open reader from an older file,
// and a failure leaves the old file untouched. An existing symlink is
// resolved first so the link keeps pointing at the updated file. Owner-only
// permissions are a no-op on Windows/NTFS.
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
		err = os.Rename(tmp, target)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// outputStem is out without a ".pdf" extension; sidecar names and the
// Paperless title derive from it. Only ".pdf" is stripped: for -o
// "Rechnung 2026.001" filepath.Ext is ".001", which made the sidecars of
// 2026.001 and 2026.002 overwrite each other.
func outputStem(out string) string {
	if ext := filepath.Ext(out); strings.EqualFold(ext, ".pdf") {
		return strings.TrimSuffix(out, ext)
	}
	return out
}

func isFinite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// normalizeDates rewrites the invoice dates to ISO 8601 using the config's
// own language and format, so a later -lang cannot reinterpret them. A date
// that does not parse is left as written (the renderers print it as is).
func normalizeDates(cfg *config.Config) {
	loc := locale.Resolve(cfg.Language, locale.Formatting{DateFmt: cfg.Formatting.DateFmt})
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
