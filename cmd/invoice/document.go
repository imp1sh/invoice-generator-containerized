// A document is one definition resolved into one concrete invoice or
// offer: company and definition layered, references resolved, number
// and date filled in, and everything validated — before a number is
// claimed.

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/ledger"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
	"github.com/imp1sh/invoice-generator-containerized/internal/mail"
)

// document is a definition resolved for one issue.
type document struct {
	id      string
	kind    ledger.Kind
	docType config.DocType
	cfg     *config.Config
	loc     *locale.Locale
	// deliver is the effective delivery request (mail:).
	deliver bool
	// companyDir holds the mail templates.
	companyDir string
	// definitionDir is where custom templates are looked up.
	definitionDir string
}

// issueParams is what the ledger decides about a document.
type issueParams struct {
	// number is the claimed number; a placeholder before the claim.
	number string
	// date is the issue date.
	date time.Time
	// period is the billing period of a recurring invoice.
	period *config.Period
	// offer is the offer an invoice is converted from.
	offer *ledger.Entry
}

// pendingNumber stands in for the number while a document is validated
// before its claim.
const pendingNumber = "PENDING"

// buildDocument layers, resolves and validates a definition for one
// issue. Every problem is reported at once; nothing is claimed or
// written.
func buildDocument(src *definitionSource, dirs DataDirs, p issueParams) (*document, error) {
	cfg, companyPath, err := layer(src, dirs)
	if err != nil {
		return nil, err
	}
	def, err := definitionOnly(src)
	if err != nil {
		return nil, err
	}
	if err := checkDefinitionKeys(cfg, def); err != nil {
		return nil, fmt.Errorf("%s: %w", src.Name, err)
	}
	id, err := definitionID(cfg, src.Name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src.Name, err)
	}
	kind, err := definitionKind(cfg)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", src.Name, err)
	}
	docType := config.DocInvoice
	if kind == ledger.KindOffer {
		docType = config.DocQuote
		// An offer never carries an e-invoice: the company default does
		// not apply, and a definition asking for one is a mistake.
		if def.Zugferd {
			return nil, fmt.Errorf("%s: zugferd: true — an offer never carries an e-invoice (EN 16931 covers invoices only)", src.Name)
		}
		cfg.Zugferd = false
	}

	config.ApplyLanguageOverrides(cfg)
	if err := prepareDefinition(cfg, docType); err != nil {
		return nil, fmt.Errorf("%s: %w", src.Name, err)
	}
	normalizeDates(cfg)
	if cfg.Language != "" && !locale.Supported(cfg.Language) {
		fmt.Fprintf(os.Stderr, "Note: %s: unknown language %q, using German (supported: %s)\n", src.Name, cfg.Language, strings.Join(locale.SupportedLanguages(), ", "))
	}
	if err := config.Resolve(cfg, config.Dirs{Customers: dirs.Customers, Products: dirs.Products}); err != nil {
		return nil, fmt.Errorf("%s: %w", src.Name, err)
	}

	cfg.Invoice.Number = config.DocNumber(p.number)
	cfg.Invoice.Date = p.date.Format("2006-01-02")
	if err := applyDueDays(cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", src.Name, err)
	}
	if p.period != nil {
		cfg.Recurring = &config.Recurring{Definition: id, Period: p.period.Key}
	}
	if err := validateDocument(cfg, docType); err != nil {
		return nil, fmt.Errorf("%s: %w", src.Name, err)
	}
	cfg.Document = docType

	applySMTPEnv(cfg)
	deliver := cfg.Mail.Enabled
	if deliver {
		if err := validateMailDelivery(cfg); err != nil {
			return nil, fmt.Errorf("%s: %w", src.Name, err)
		}
		if err := mail.CheckRecipients([]string{cfg.Customer.Email}, cfg.Mail.CC, cfg.Smtp.BCC); err != nil {
			return nil, fmt.Errorf("%s: %w", src.Name, err)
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
	companyDir := src.Dir
	if companyPath != "" {
		companyDir = filepath.Dir(companyPath)
	}
	return &document{
		id:            id,
		kind:          kind,
		docType:       docType,
		cfg:           cfg,
		loc:           loc,
		deliver:       deliver,
		companyDir:    companyDir,
		definitionDir: src.Dir,
	}, nil
}

// validateDocument checks the resolved document before it is rendered.
// It reports every problem at once instead of stopping at the first.
func validateDocument(cfg *config.Config, docType config.DocType) error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	if cfg.Currency == "" {
		cfg.Currency = "EUR"
	}
	if cfg.Company.Name == "" {
		add("company.name is required (set it in company.yaml or in the definition)")
	}
	if cfg.Customer.Name == "" {
		add("customer.name is required (reference a customer file via 'customer: <name>' or inline the address data)")
	}
	if len(cfg.Items) == 0 {
		add("at least one position is required")
	}
	for i, it := range cfg.Items {
		if !isFinite(it.Quantity) || !isFinite(it.Price) {
			add("items[%d]: quantity and price must be numbers", i+1)
		}
	}
	if strings.TrimSpace(string(cfg.Invoice.Number)) == "" {
		add("the document has no number")
	}
	date, err := time.Parse("2006-01-02", cfg.Invoice.Date)
	if err != nil {
		add("the document has no valid date")
	}
	if cfg.Invoice.DueDays < 0 {
		add("invoice.due_days must not be negative")
	}
	if cfg.Invoice.ValidDays < 0 {
		add("invoice.valid_days must not be negative")
	}
	if docType == config.DocQuote && cfg.Invoice.ValidUntil != "" && err == nil {
		if until, perr := time.Parse("2006-01-02", cfg.Invoice.ValidUntil); perr == nil && until.Before(date) {
			add("invoice.valid_until %s is before the issue date %s", cfg.Invoice.ValidUntil, cfg.Invoice.Date)
		}
	}
	if docType == config.DocInvoice && cfg.Invoice.DueDate != "" && err == nil {
		if due, perr := time.Parse("2006-01-02", cfg.Invoice.DueDate); perr == nil && due.Before(date) {
			add("invoice.due_date %s is before the issue date %s", cfg.Invoice.DueDate, cfg.Invoice.Date)
		}
	}
	if cfg.VAT.ReverseCharge && strings.TrimSpace(cfg.Customer.VatID) == "" {
		// § 14a UStG: a reverse charge invoice names the customer's VAT ID.
		add("customer.vat_id is required when vat.reverse_charge is true")
	}
	if cfg.VAT.Liable && !cfg.VAT.ReverseCharge && cfg.VAT.Rate <= 0 {
		// Otherwise the PDF silently shows no VAT while the e-invoice
		// declares standard-rated VAT at 0% (EN 16931 BR-S-05).
		add("vat.rate must be greater than 0 when vat.liable is true (set vat.liable: false for VAT-exempt invoices)")
	}
	return errors.Join(errs...)
}
