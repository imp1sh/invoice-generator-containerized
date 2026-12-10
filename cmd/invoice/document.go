// A document is one definition resolved into one concrete invoice or
// offer: company and definition layered, references resolved, number
// and date filled in, and everything validated — before a number is
// claimed.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/epcqr"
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
	// offerNumber and offerItems describe the offer an invoice is
	// converted from, for the differences report.
	offerNumber string
	offerItems  []config.Item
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
	// An invoice converted from an offer bills the offered unit price of
	// every product item that does not set its own price: a catalogue
	// change after the offer must not reach the invoice.
	var offer *config.Config
	if p.offer != nil && kind == ledger.KindInvoice {
		if offer, err = loadOfferSnapshot(dirs.Out, p.offer); err != nil {
			return nil, fmt.Errorf("%s: %w", src.Name, err)
		}
	}
	lockable := map[int]bool{}
	for i, it := range cfg.Items {
		if it.Product != "" && !it.HasPrice() {
			lockable[i] = true
		}
	}
	if err := config.Resolve(cfg, config.Dirs{Customers: dirs.Customers, Products: dirs.Products}); err != nil {
		return nil, fmt.Errorf("%s: %w", src.Name, err)
	}
	if offer != nil {
		lockOfferPrices(cfg.Items, lockable, offer.Items)
	}

	cfg.Invoice.Number = config.DocNumber(p.number)
	cfg.Invoice.Date = p.date.Format("2006-01-02")
	if err := applyDueDays(cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", src.Name, err)
	}
	if err := normalizeItemDates(cfg); err != nil {
		return nil, fmt.Errorf("%s: %w", src.Name, err)
	}
	if p.period != nil {
		cfg.Recurring = &config.Recurring{Definition: id, Period: p.period.Key}
		// Items without a date of their own cover the billing period.
		first, last := cfg.Schedule.ServiceRange(*p.period)
		for i := range cfg.Items {
			if _, _, dated := cfg.Items[i].ServicePeriod(); dated {
				continue
			}
			if first.Equal(last) {
				cfg.Items[i].Date = first.Format("2006-01-02")
			} else {
				cfg.Items[i].From, cfg.Items[i].To = first.Format("2006-01-02"), last.Format("2006-01-02")
			}
		}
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

	loc := cfg.Locale()
	// An invoice without an EPC QR code because of its bank data says so:
	// the operator wanted one. The cases where a document cannot have one
	// (an offer, epc_qr: false, not in EUR, nothing to pay) stay silent.
	if _, note := epcqr.ForInvoice(cfg, docType, loc); note != "" {
		fmt.Fprintf(os.Stderr, "Note: %s: no EPC QR code: %s\n", src.Name, note)
	}
	companyDir := src.Dir
	if companyPath != "" {
		companyDir = filepath.Dir(companyPath)
	}
	doc := &document{
		id:            id,
		kind:          kind,
		docType:       docType,
		cfg:           cfg,
		loc:           loc,
		deliver:       deliver,
		companyDir:    companyDir,
		definitionDir: src.Dir,
	}
	if offer != nil {
		// The invoice names its offer: on the PDF, in the e-invoice
		// (BT-22, through the notes) and in the snapshot.
		cfg.Invoice.Offer, cfg.Invoice.OfferDate = p.offer.Claim.Number, p.offer.Claim.Date
		ref := fmt.Sprintf(loc.Labels.OfferReference, p.offer.Claim.Number, loc.FormatDate(p.offer.Claim.Date))
		if strings.TrimSpace(cfg.Notes) == "" {
			cfg.Notes = ref
		} else {
			cfg.Notes = ref + "\n" + cfg.Notes
		}
		doc.offerNumber, doc.offerItems = p.offer.Claim.Number, offer.Items
	}
	return doc, nil
}

// normalizeItemDates brings every item date into ISO form: a day stays
// a day, a calendar month (YYYY-MM, which § 31 Abs. 4 UStDV accepts as
// the time of supply) becomes its first and last day, and from/to are
// checked as a pair. Dates may be written in the definition's language.
func normalizeItemDates(cfg *config.Config) error {
	loc := cfg.Locale()
	day := func(s string) (time.Time, error) {
		if t, err := time.Parse("2006-01-02", s); err == nil {
			return t, nil
		}
		return loc.ParseDate(s)
	}
	const iso = "2006-01-02"
	var errs []error
	for i := range cfg.Items {
		it := &cfg.Items[i]
		switch {
		case it.Date != "" && (it.From != "" || it.To != ""):
			errs = append(errs, fmt.Errorf("items[%d]: set either date or from/to", i+1))
		case it.Date != "":
			if m, err := time.Parse("2006-01", it.Date); err == nil {
				it.From, it.To, it.Date = m.Format(iso), m.AddDate(0, 1, -1).Format(iso), ""
			} else if d, err := day(it.Date); err == nil {
				it.Date = d.Format(iso)
			} else {
				errs = append(errs, fmt.Errorf("items[%d].date %q: write a day (YYYY-MM-DD) or a month (YYYY-MM)", i+1, it.Date))
			}
		case it.From != "" || it.To != "":
			from, errFrom := day(it.From)
			to, errTo := day(it.To)
			switch {
			case errFrom != nil || errTo != nil:
				errs = append(errs, fmt.Errorf("items[%d]: from and to must both be dates (YYYY-MM-DD)", i+1))
			case to.Before(from):
				errs = append(errs, fmt.Errorf("items[%d]: to %s is before from %s", i+1, it.To, it.From))
			default:
				it.From, it.To = from.Format(iso), to.Format(iso)
			}
		}
	}
	return errors.Join(errs...)
}

// loadOfferSnapshot reads the snapshot of an issued offer, after
// checking it is still the one that was issued.
func loadOfferSnapshot(outDir string, e *ledger.Entry) (*config.Config, error) {
	if e.Issued == nil || e.Issued.Snapshot == "" {
		return nil, fmt.Errorf("offer %s has no recorded snapshot", e.Claim.Number)
	}
	path := filepath.Join(outDir, e.Issued.Snapshot)
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading the snapshot of offer %s: %w", e.Claim.Number, err)
	}
	if e.Issued.SnapshotSHA256 != "" {
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != e.Issued.SnapshotSHA256 {
			return nil, fmt.Errorf("the snapshot of offer %s changed since it was issued (check it with invoice ledger verify)", e.Claim.Number)
		}
	}
	cfg := &config.Config{}
	if err := config.DecodeLayer(cfg, data, path, outDir); err != nil {
		return nil, fmt.Errorf("snapshot of offer %s: %w", e.Claim.Number, err)
	}
	return cfg, nil
}

// lockOfferPrices sets the offered unit price on every lockable item:
// matched by product, or by description for offers from before the
// product was recorded.
func lockOfferPrices(items []config.Item, lockable map[int]bool, offered []config.Item) {
	byRef, byDesc := map[string]float64{}, map[string]float64{}
	for _, it := range offered {
		if _, seen := byRef[it.ProductRef]; it.ProductRef != "" && !seen {
			byRef[it.ProductRef] = it.Price
		}
		if _, seen := byDesc[it.Description]; !seen {
			byDesc[it.Description] = it.Price
		}
	}
	for i := range items {
		if !lockable[i] {
			continue
		}
		if price, ok := byRef[items[i].ProductRef]; ok && items[i].ProductRef != "" {
			items[i].Price = price
		} else if price, ok := byDesc[items[i].Description]; ok {
			items[i].Price = price
		}
	}
}

// offerDifferences lists how an invoice's items differ from its offer:
// added and removed items, quantities, unit prices and the net total.
func offerDifferences(offer, invoice []config.Item) []string {
	type line struct {
		name       string
		qty, price float64
	}
	key := func(it config.Item) string {
		if it.ProductRef != "" {
			return "product:" + it.ProductRef
		}
		return "text:" + it.Description
	}
	collect := func(items []config.Item) ([]string, map[string]*line) {
		var order []string
		lines := map[string]*line{}
		for _, it := range items {
			k := key(it)
			l, ok := lines[k]
			if !ok {
				l = &line{name: it.Description, price: it.Price}
				lines[k] = l
				order = append(order, k)
			}
			l.qty += it.Quantity
		}
		return order, lines
	}
	offerOrder, offered := collect(offer)
	invoiceOrder, invoiced := collect(invoice)
	var diffs []string
	for _, k := range offerOrder {
		o, i := offered[k], invoiced[k]
		if i == nil {
			diffs = append(diffs, fmt.Sprintf("%s: removed", o.name))
			continue
		}
		if o.qty != i.qty {
			diffs = append(diffs, fmt.Sprintf("%s: quantity %s -> %s", o.name, fmtNum(o.qty), fmtNum(i.qty)))
		}
		if o.price != i.price {
			diffs = append(diffs, fmt.Sprintf("%s: unit price %.2f -> %.2f", o.name, o.price, i.price))
		}
	}
	for _, k := range invoiceOrder {
		if offered[k] == nil {
			i := invoiced[k]
			diffs = append(diffs, fmt.Sprintf("%s: added (%s x %.2f)", i.name, fmtNum(i.qty), i.price))
		}
	}
	if before, after := config.CalcNet(offer), config.CalcNet(invoice); before != after {
		diffs = append(diffs, fmt.Sprintf("net total %.2f -> %.2f", before, after))
	}
	return diffs
}

func fmtNum(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// reportOfferDifferences prints the differences between an invoice and
// the offer it converts.
func reportOfferDifferences(doc *document) {
	if doc.offerNumber == "" {
		return
	}
	diffs := offerDifferences(doc.offerItems, doc.cfg.Items)
	if len(diffs) == 0 {
		fmt.Printf("Same items and prices as %s\n", doc.offerNumber)
		return
	}
	fmt.Printf("Differences to %s:\n  %s\n", doc.offerNumber, strings.Join(diffs, "\n  "))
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
	if cfg.Zugferd && docType == config.DocInvoice {
		// An e-invoice states both countries (EN 16931 BR-9, BR-11) and
		// never guesses one. Checked here as well as in the generator, so
		// the problem shows before a number is claimed.
		if strings.TrimSpace(cfg.Company.Country) == "" {
			add("company.country is required for an e-invoice (set it in company.yaml, e.g. country: DE — or turn the e-invoice off with zugferd: false)")
		}
		if strings.TrimSpace(cfg.Customer.Country) == "" {
			add("customer.country is required for an e-invoice (set it in the customer file, e.g. country: DE — or turn the e-invoice off with zugferd: false)")
		}
	}
	return errors.Join(errs...)
}
