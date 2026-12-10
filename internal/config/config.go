// Package config defines the invoice-generator configuration schema and
// handles loading/merging YAML and TOML config files.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"go.yaml.in/yaml/v3"

	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
)

// ============================================================
// Types – English field names and English YAML/TOML tags
// ============================================================

type Config struct {
	Logo      string    `yaml:"logo" toml:"logo"`
	Language  string    `yaml:"language" toml:"language"`
	Color     string    `yaml:"color" toml:"color"`
	Currency  string    `yaml:"currency" toml:"currency"`
	Company   Company   `yaml:"company" toml:"company"`
	Customer  Customer  `yaml:"customer" toml:"customer"`
	Invoice   InvInfo   `yaml:"invoice" toml:"invoice"`
	Items     []Item    `yaml:"items" toml:"items"`
	VAT       VATConfig `yaml:"vat" toml:"vat"`
	Notice    string    `yaml:"notice" toml:"notice"`
	Notes     string    `yaml:"notes" toml:"notes"`
	PayTerms  string    `yaml:"payment_terms" toml:"payment_terms"`
	PayMethod string    `yaml:"payment_method" toml:"payment_method"`
	// OfferTerms is printed on offers where invoices print the payment
	// terms and method, e.g. how to accept the offer.
	OfferTerms string  `yaml:"offer_terms,omitempty" toml:"offer_terms"`
	Font       FontCfg `yaml:"font" toml:"font"`
	Formatting FmtCfg  `yaml:"format" toml:"format"`
	// Schedule marks an invoice definition as recurring: `invoice run-due`
	// generates an invoice for every interval period that is due. Nil on
	// one-shot definitions and resolved snapshots.
	Schedule *Schedule `yaml:"schedule,omitempty" toml:"schedule"`
	// Recurring records which recurring definition and billing period a
	// generated invoice belongs to. run-due writes it so a rerun never
	// invoices the same period twice.
	Recurring *Recurring `yaml:"recurring,omitempty" toml:"recurring"`
	// Zugferd embeds the ZUGFeRD/Factur-X e-invoice XML into the PDF —
	// the config-file equivalent of the -zugferd flag. It is a layered
	// setting: company.yaml provides the default for every invoice, a
	// definition opts out with `zugferd: false` (or in with true), and
	// the resolved snapshot records the effective value explicitly — so
	// re-rendering an issued invoice never picks up a later company
	// default.
	Zugferd bool `yaml:"zugferd" toml:"zugferd"`
	// EPCQR puts an EPC QR code (GiroCode) on the invoice: a banking app
	// scans it and fills in the transfer. Unset means yes; epc_qr: false
	// opts out, in company.yaml for every invoice or in a definition for
	// one. Whether a code can be made at all is decided by the document
	// (epcqr.ForInvoice).
	EPCQR *bool `yaml:"epc_qr,omitempty" toml:"epc_qr"`
	// LanguageOverrides holds per-language variants of the free-text
	// sender fields (payment_terms, payment_method, notice). They are
	// applied after the company/definition layering, so the sender's
	// canonical text for the invoice's language wins — a German default
	// with an English invoice then carries English payment terms and an
	// English tax notice instead of the German ones.
	LanguageOverrides map[string]LanguageText `yaml:"language_overrides,omitempty" toml:"language_overrides,omitempty"`
	// Numbering configures the automatic invoice number sequence.
	Numbering NumberingConfig `yaml:"numbering,omitempty" toml:"numbering,omitempty"`
	// Mail is the delivery request, layered like zugferd: company.yaml
	// sets the default (mail: true emails every invoice), a definition
	// overrides it (mail: false opts out, mail: {cc: [...]} adds carbon
	// copies). The resolved snapshot records the effective value
	// explicitly — including mail: false — so re-rendering an issued
	// non-emailed invoice can never start mailing because of a company
	// default configured later. The relay itself is configured in
	// company.yaml under smtp: — never in the definition, whose files and
	// snapshots are business data, not credentials.
	Mail MailRequest `yaml:"mail" toml:"mail"`
	// Smtp is the outgoing mail relay from company.yaml (host, port,
	// credentials). Never written to a resolved snapshot: it carries the
	// password.
	Smtp *SMTPConfig `yaml:"smtp,omitempty" toml:"smtp"`
	// Document records whether a file is an invoice or a quote. Set on
	// resolved snapshots so resending uses the right labels; a
	// definition never sets it (it says kind: instead).
	Document DocType `yaml:"document,omitempty" toml:"document"`
	// Kind is what a definition issues: "invoice" (the default) or
	// "offer". Removing kind: offer from an issued offer's definition
	// turns it into the invoice for that offer.
	Kind string `yaml:"kind,omitempty" toml:"kind"`
	// ID is the definition's stable identity in the ledger. It defaults
	// to the file name without extension; set it before renaming a
	// definition that was already issued.
	ID string `yaml:"id,omitempty" toml:"id"`
}

// WantsEPCQR reports whether the document asks for an EPC QR code: it does
// unless epc_qr: false says otherwise.
func (c *Config) WantsEPCQR() bool { return c.EPCQR == nil || *c.EPCQR }

// Definition kinds (the kind: key).
const (
	KindInvoice = "invoice"
	KindOffer   = "offer"
)

// NumberingConfig configures the number sequences: one per document
// kind, numbered <prefix>-<year>-<seq>.
type NumberingConfig struct {
	// First is the transition alias of invoice.first.
	First map[int]int `yaml:"first,omitempty" toml:"first"`
	// Invoice configures the invoice sequence (prefix default "inv").
	Invoice NumberSequence `yaml:"invoice,omitempty" toml:"invoice"`
	// Offer configures the offer sequence (prefix default "off").
	Offer NumberSequence `yaml:"offer,omitempty" toml:"offer"`
}

// NumberSequence is one document kind's number sequence.
type NumberSequence struct {
	// Prefix starts every number of the kind: inv-2026-031.
	Prefix string `yaml:"prefix,omitempty" toml:"prefix"`
	// First is the floor per year: first: {2026: 30} makes the first
	// 2026 number inv-2026-030, to continue a sequence from an earlier
	// system. Numbers already above it in the ledger win.
	First map[int]int `yaml:"first,omitempty" toml:"first"`
}

// Sequence returns the prefix and the per-year floor of a kind's number
// sequence, with the defaults applied: prefix inv/off, and for invoices
// the transition alias numbering.first.
func (n NumberingConfig) Sequence(kind string) (prefix string, first map[int]int) {
	switch kind {
	case KindOffer:
		prefix, first = n.Offer.Prefix, n.Offer.First
		if prefix == "" {
			prefix = "off"
		}
	default:
		prefix, first = n.Invoice.Prefix, n.Invoice.First
		if prefix == "" {
			prefix = "inv"
		}
		if first == nil {
			first = n.First
		}
	}
	return prefix, first
}

// LanguageText is one language's variant of the free-text sender fields
// that appear on invoices, mail bodies and in the e-invoice. Empty
// fields leave the company.yaml default in place.
type LanguageText struct {
	PaymentTerms  string `yaml:"payment_terms,omitempty" toml:"payment_terms"`
	PaymentMethod string `yaml:"payment_method,omitempty" toml:"payment_method"`
	Notice        string `yaml:"notice,omitempty" toml:"notice"`
	OfferTerms    string `yaml:"offer_terms,omitempty" toml:"offer_terms"`
}

// languageText is the language_overrides entry for the document's
// language. The code as written wins (a regional en_US entry), then the
// normalized code, then any entry whose key normalizes to it ("EN"), in
// key order so that two such keys never decide at random.
func (c *Config) languageText() (LanguageText, bool) {
	for _, code := range locale.Candidates(c.Language) {
		if lt, ok := c.LanguageOverrides[code]; ok {
			return lt, true
		}
	}
	want := locale.Normalize(c.Language)
	for _, key := range slices.Sorted(maps.Keys(c.LanguageOverrides)) {
		if locale.Normalize(key) == want {
			return c.LanguageOverrides[key], true
		}
	}
	return LanguageText{}, false
}

// ApplyLanguageOverrides layers the language_overrides entry for the
// invoice's effective language over the resolved config: the sender
// maintains one canonical text per language instead of repeating it in
// every definition. Call it after the company and definition layering,
// before validation and rendering — the language block is therefore
// authoritative for these three fields in that language.
func ApplyLanguageOverrides(cfg *Config) {
	lt, ok := cfg.languageText()
	if !ok {
		return
	}
	if lt.PaymentTerms != "" {
		cfg.PayTerms = lt.PaymentTerms
	}
	if lt.PaymentMethod != "" {
		cfg.PayMethod = lt.PaymentMethod
	}
	if lt.Notice != "" {
		cfg.Notice = lt.Notice
	}
	if lt.OfferTerms != "" {
		cfg.OfferTerms = lt.OfferTerms
	}
}

// SMTPConfig is the outgoing mail relay in company.yaml: where and how
// invoices marked for delivery are sent from. It carries a secret (the
// password) — when company.yaml lives in version control, keep the
// real credentials in a gitignored company.local.yaml sibling that
// overrides these keys.
type SMTPConfig struct {
	// Host is the relay host name or IP address.
	Host string `yaml:"host" toml:"host"`
	// Port defaults to 587.
	Port int `yaml:"port" toml:"port"`
	// Encryption: "starttls" (default, port 587), "tls" (implicit TLS,
	// e.g. port 465) or "none" (only for a trusted internal relay or
	// tests; credentials are only ever sent over TLS or to localhost).
	Encryption string `yaml:"encryption" toml:"encryption"`
	Username   string `yaml:"username" toml:"username"`
	Password   string `yaml:"password" toml:"password"`
	// From is the sender address; "Name <address>" is accepted. Empty
	// defaults to company.email.
	From string `yaml:"from" toml:"from"`
	// BCC receives an audit copy of every sent invoice.
	BCC []string `yaml:"bcc" toml:"bcc"`
}

// MailRequest is the per-invoice delivery request. In the invoice
// definition it is written either as a scalar (mail: true) or as a
// mapping (mail: {cc: [billing@client.de]}) — both mark the invoice
// for delivery, the mapping additionally carbon-copies further
// addresses. A later layer can cancel it again with mail: false.
type MailRequest struct {
	// Enabled is set by the YAML and TOML unmarshalers whenever a mail
	// key asks for delivery (true or the mapping/table form); mail:
	// false cancels.
	Enabled bool `yaml:"-" toml:"-"`
	// CC lists further recipients beyond the customer's address.
	CC []string `yaml:"cc,omitempty" toml:"cc"`
}

// UnmarshalYAML accepts the scalar form (mail: true / mail: false) and
// the mapping form (mail: {cc: [...]}). A custom unmarshaler is
// required for the scalar form; the mapping form validates its keys
// strictly, so a typo such as "mail: {c: ...}" fails the run instead of
// silently dropping a recipient.
func (m *MailRequest) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		var enabled bool
		if node.Tag != "!!null" {
			if err := node.Decode(&enabled); err != nil {
				return fmt.Errorf("mail must be true/false or a mapping with cc: (line %d)", node.Line)
			}
		}
		*m = MailRequest{Enabled: enabled}
		return nil
	case yaml.MappingNode:
		if err := checkKnownKeys(node, map[string]bool{"cc": true}); err != nil {
			return err
		}
		type alias MailRequest // no methods: decodes the fields without recursing
		var req alias
		if err := node.Decode(&req); err != nil {
			return err
		}
		req.Enabled = true // a mapping presence enables delivery
		*m = MailRequest(req)
		return nil
	default:
		return fmt.Errorf("mail must be true/false or a mapping with cc: (line %d)", node.Line)
	}
}

// UnmarshalTOML accepts the same two forms as YAML: mail = true/false and
// a [mail] table with cc = [...], which enables delivery. The TOML
// decoder hands a custom unmarshaler the raw value and counts every key
// under it as decoded, so the keys are checked here: a typo such as
// "c = [...]" must fail the run instead of silently dropping a
// recipient.
func (m *MailRequest) UnmarshalTOML(v any) error {
	switch t := v.(type) {
	case bool:
		*m = MailRequest{Enabled: t}
		return nil
	case map[string]any:
		for key := range t {
			if key != "cc" {
				return fmt.Errorf("unknown key %q in mail (the only key is cc)", key)
			}
		}
		req := MailRequest{Enabled: true} // a table enables delivery
		switch cc := t["cc"].(type) {
		case nil:
		case []string:
			req.CC = cc
		case []any:
			for _, item := range cc {
				addr, ok := item.(string)
				if !ok {
					return fmt.Errorf("mail.cc must be a list of addresses, found a %T in it", item)
				}
				req.CC = append(req.CC, addr)
			}
		default:
			return fmt.Errorf("mail.cc must be a list of addresses, got a %T", cc)
		}
		*m = req
		return nil
	default:
		return fmt.Errorf("mail must be true/false or a table with cc, got a %T", v)
	}
}

// MarshalYAML writes the compact form back: mail: true when there are
// no carbon copies, and the mapping with cc: when there are.
func (m MailRequest) MarshalYAML() (any, error) {
	if len(m.CC) == 0 {
		return m.Enabled, nil
	}
	return map[string]any{"cc": m.CC}, nil
}

type Company struct {
	Name      string   `yaml:"name" toml:"name"`
	Address   string   `yaml:"address" toml:"address"`
	ZIP       string   `yaml:"zip" toml:"zip"`
	City      string   `yaml:"city" toml:"city"`
	Country   string   `yaml:"country" toml:"country"`
	Phone     string   `yaml:"phone" toml:"phone"`
	Email     string   `yaml:"email" toml:"email"`
	Website   string   `yaml:"website" toml:"website"`
	TaxNumber string   `yaml:"tax_number" toml:"tax_number"`
	VatID     string   `yaml:"vat_id" toml:"vat_id"`
	CEO       string   `yaml:"ceo" toml:"ceo"`
	Court     string   `yaml:"court" toml:"court"`
	Bank      BankInfo `yaml:"bank" toml:"bank"`
}

type BankInfo struct {
	Name   string `yaml:"name" toml:"name"`
	BLZ    string `yaml:"bank_code" toml:"bank_code"`
	AcctNr string `yaml:"account_number" toml:"account_number"`
	Holder string `yaml:"account_holder" toml:"account_holder"`
	BIC    string `yaml:"bic" toml:"bic"`
	IBAN   string `yaml:"iban" toml:"iban"`
}

type Customer struct {
	// Ref names the customer file this invoice is for:
	// "customer: acme" loads customers/acme.yaml. Set by the YAML
	// unmarshaler for scalar values; resolve() replaces it with the
	// file's data. Never marshalled — resolved snapshots inline the data.
	Ref string `yaml:"-" toml:"-"`

	Name        string `yaml:"name" toml:"name"`
	Contact     string `yaml:"contact" toml:"contact"`
	Email       string `yaml:"email" toml:"email"`
	Address     string `yaml:"address" toml:"address"`
	ZIP         string `yaml:"zip" toml:"zip"`
	City        string `yaml:"city" toml:"city"`
	Country     string `yaml:"country" toml:"country"`
	CountryName string `yaml:"country_name" toml:"country_name"`
	VatID       string `yaml:"vat_id" toml:"vat_id"`
}

// UnmarshalYAML accepts either a customer file reference (a scalar, e.g.
// "customer: acme") or the inline address mapping. A custom unmarshaler
// is required for the scalar form; the mapping form must behave exactly
// like a plain struct decode, including strict unknown-key rejection:
// yaml.v3's KnownFields does not reach into custom unmarshalers, so the
// unknown keys of the mapping are checked here against the struct's own
// yaml tags — a typo like "nane:" must stay an error, not silently drop
// the customer's name from the invoice.
func (c *Customer) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		if node.Tag == "!!null" {
			return nil // "customer:" with no value — validation reports it
		}
		c.Ref = node.Value
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("customer must be a file reference (a name) or a mapping with the address data (line %d)", node.Line)
	}
	if err := checkKnownKeys(node, customerYAMLKeys()); err != nil {
		return err
	}
	type alias Customer // no methods: decodes the fields without recursing
	return node.Decode((*alias)(c))
}

// checkKnownKeys verifies that every key of the mapping node is listed
// in valid, so unknown keys fail with a line number even though they are
// decoded through a custom unmarshaler.
func checkKnownKeys(node *yaml.Node, valid map[string]bool) error {
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind == yaml.ScalarNode && !valid[key.Value] {
			return fmt.Errorf("unknown key %q in mapping (line %d)", key.Value, key.Line)
		}
	}
	return nil
}

// customerYAMLKeys lists the yaml keys the Customer mapping accepts.
func customerYAMLKeys() map[string]bool { return yamlKeys(reflect.TypeOf(Customer{})) }

// yamlKeys lists the yaml keys a struct type accepts.
func yamlKeys(t reflect.Type) map[string]bool {
	keys := map[string]bool{}
	for i := 0; i < t.NumField(); i++ {
		tag := t.Field(i).Tag.Get("yaml")
		if name, _, _ := strings.Cut(tag, ","); name != "" && name != "-" {
			keys[name] = true
		}
	}
	return keys
}

type InvInfo struct {
	Number  DocNumber `yaml:"number" toml:"number"`
	Date    string    `yaml:"date" toml:"date"`
	DueDate string    `yaml:"due_date" toml:"due_date"`
	Status  string    `yaml:"status" toml:"status"`
	// ValidUntil is used for quotes ("Angebot") instead of DueDate — the
	// offer's expiry date rather than a payment due date.
	ValidUntil string `yaml:"valid_until" toml:"valid_until"`
	// DueDays derives due_date = date + N days when due_date is not set
	// explicitly. Kept in the resolved snapshot as provenance.
	DueDays int `yaml:"due_days,omitempty" toml:"due_days"`
	// ValidDays derives an offer's valid_until = date + N days when
	// valid_until is not set explicitly.
	ValidDays int `yaml:"valid_days,omitempty" toml:"valid_days"`
	// Offer and OfferDate name the offer an invoice was converted from.
	// Set when the document is issued; a definition never sets them.
	Offer     string `yaml:"offer,omitempty" toml:"offer"`
	OfferDate string `yaml:"offer_date,omitempty" toml:"offer_date"`
}

// DocNumber is an invoice/quote number kept exactly as written. A plain
// `any` let YAML's implicit typing rewrite unquoted numbers ("0042" was
// decoded as octal 34, "2026.10" as 2026.1), silently changing the legal
// document number.
type DocNumber string

// UnmarshalYAML keeps the scalar's literal text instead of its resolved type.
func (n *DocNumber) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.ScalarNode {
		return fmt.Errorf("invoice number must be a single value (line %d)", node.Line)
	}
	*n = DocNumber(node.Value)
	return nil
}

// UnmarshalTOML accepts both quoted strings and bare TOML integers.
func (n *DocNumber) UnmarshalTOML(v any) error {
	switch t := v.(type) {
	case string:
		*n = DocNumber(t)
	case int64:
		*n = DocNumber(strconv.FormatInt(t, 10))
	default:
		return fmt.Errorf("invoice number must be a string or integer, got %T", v)
	}
	return nil
}

// DocType distinguishes an invoice ("Rechnung") from a quote ("Angebot").
// A quote reuses the entire invoice pipeline but swaps a handful of
// labels/dates and is never eligible for ZUGFeRD/Factur-X e-invoice XML,
// which only applies to actual invoices (EN 16931).
type DocType string

const (
	DocInvoice DocType = "invoice"
	DocQuote   DocType = "quote"
)

type Item struct {
	Description string  `yaml:"description" toml:"description"`
	Details     string  `yaml:"details" toml:"details"`
	Quantity    float64 `yaml:"quantity" toml:"quantity"`
	Unit        string  `yaml:"unit" toml:"unit"`
	Price       float64 `yaml:"price" toml:"price"`
	// Product references products/<product>.yaml instead of inlining
	// description, unit and price. Filled in by Resolve.
	Product string `yaml:"product,omitempty" toml:"product"`
	// Comment is the per-invoice sub-line for a product item. It replaces
	// the product's default details, e.g. "January 2026" under
	// "Managed Hosting".
	Comment string `yaml:"comment,omitempty" toml:"comment"`
	// ProductRef records which product a resolved item came from, so an
	// invoice converted from an offer can bill the offered price.
	// Written by Resolve; a definition never sets it.
	ProductRef string `yaml:"product_ref,omitempty" toml:"product_ref"`
	// Date is the item's date of service (time of supply): a day, or in
	// a definition also a calendar month (YYYY-MM). From and To give a
	// range instead. Items of a recurring invoice without their own date
	// get the billing period.
	Date string `yaml:"date,omitempty" toml:"date"`
	From string `yaml:"from,omitempty" toml:"from"`
	To   string `yaml:"to,omitempty" toml:"to"`

	// priceSet and quantitySet record that the YAML item set price or
	// quantity explicitly: price: 0 is a free item, not a missing price.
	priceSet    bool
	quantitySet bool
}

// HasPrice reports whether the item set its price explicitly.
func (it Item) HasPrice() bool { return it.priceSet || it.Price != 0 }

// ServicePeriod returns the item's date of service as its first and
// last day (the same day for date:), as written; ok is false for an
// undated item.
func (it Item) ServicePeriod() (first, last string, ok bool) {
	switch {
	case it.Date != "":
		return it.Date, it.Date, true
	case it.From != "" && it.To != "":
		return it.From, it.To, true
	}
	return "", "", false
}

// AllItemsDated reports whether every item carries its own date of
// service.
func AllItemsDated(items []Item) bool {
	for _, it := range items {
		if _, _, ok := it.ServicePeriod(); !ok {
			return false
		}
	}
	return len(items) > 0
}

// ServiceLine formats an item's date of service with its label
// ("Leistungsdatum: 03.12.2026", "Leistungszeitraum: 01.12.2026 –
// 31.12.2026"), or returns "" for an undated item. Both renderers print
// it under the item.
func ServiceLine(it Item, loc *locale.Locale) string {
	first, last, ok := it.ServicePeriod()
	if !ok {
		return ""
	}
	if first == last {
		return loc.Labels.ServiceDate + ": " + loc.FormatDate(first)
	}
	return loc.Labels.ServicePeriod + ": " + loc.FormatDate(first) + " – " + loc.FormatDate(last)
}

// ServiceNote states the time of supply for invoice items without a
// date of their own (§ 14 Abs. 4 Satz 1 Nr. 6 UStG: the date is required
// even when it is the invoice date). It is "" when every item is dated,
// and on offers.
func ServiceNote(cfg *Config, loc *locale.Locale, docType DocType) string {
	if docType != DocInvoice || AllItemsDated(cfg.Items) {
		return ""
	}
	return loc.Labels.ServiceDateIsInvoiceDate
}

// UnmarshalYAML decodes an item and records which of price and
// quantity it sets. The keys are checked strictly here, because
// yaml.v3's KnownFields does not reach into custom unmarshalers.
func (it *Item) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("an item must be a mapping (line %d)", node.Line)
	}
	if err := checkKnownKeys(node, yamlKeys(reflect.TypeOf(Item{}))); err != nil {
		return err
	}
	type alias Item // no methods: decodes the fields without recursing
	var a alias
	if err := node.Decode(&a); err != nil {
		return err
	}
	*it = Item(a)
	for i := 0; i+1 < len(node.Content); i += 2 {
		switch node.Content[i].Value {
		case "price":
			it.priceSet = true
		case "quantity":
			it.quantitySet = true
		}
	}
	return nil
}

// UnmarshalTOML decodes an item like UnmarshalYAML does: the keys are
// checked and the explicit price and quantity are recorded, so that
// price = 0 is a free item and not a missing price taken from the
// product file (B8 — it was only fixed for YAML).
func (it *Item) UnmarshalTOML(v any) error {
	table, ok := v.(map[string]any)
	if !ok {
		return fmt.Errorf("an item must be a table, got a %T", v)
	}
	type alias Item // no methods: decodes the fields without recursing
	var a alias
	if err := decodeTOMLTable(table, &a); err != nil {
		return err
	}
	*it = Item(a)
	_, it.priceSet = table["price"]
	_, it.quantitySet = table["quantity"]
	return nil
}

// decodeTOMLTable decodes the table a custom UnmarshalTOML received into
// dst, as strictly as a plain struct decode: unknown keys are errors. The
// TOML decoder counts every key under a custom unmarshaler as decoded, so
// without this a misspelled key would be dropped without a word.
func decodeTOMLTable(table map[string]any, dst any) error {
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(table); err != nil {
		return err
	}
	md, err := toml.Decode(buf.String(), dst)
	if err != nil {
		return err
	}
	return UndecodedError(md)
}

type FontCfg struct {
	Regular string `yaml:"regular" toml:"regular"`
	Bold    string `yaml:"bold" toml:"bold"`
}

type VATConfig struct {
	Liable bool    `yaml:"liable" toml:"liable"`
	Rate   float64 `yaml:"rate" toml:"rate"`
	// ReverseCharge marks a B2B supply to another EU country (or another
	// case of § 13b UStG) where the recipient owes the VAT: no VAT is
	// charged, the customer's VAT ID is required.
	ReverseCharge bool `yaml:"reverse_charge" toml:"reverse_charge"`
}

type FmtCfg struct {
	DateFmt        string `yaml:"date" toml:"date"`
	DecimalSep     string `yaml:"decimal_separator" toml:"decimal_separator"`
	ThousandSep    string `yaml:"thousand_separator" toml:"thousand_separator"`
	CurrencySymbol string `yaml:"currency_symbol" toml:"currency_symbol"`
	CurrencyBefore *bool  `yaml:"currency_before" toml:"currency_before"`
	CurrencySpace  *bool  `yaml:"currency_space" toml:"currency_space"`
}

// Locale is the locale the document is formatted in: its language with
// the format: overrides on top. The renderers, the e-invoice and the
// mail body all take it from here, so one document reads the same
// everywhere — in a resend too, which renders nothing. The result
// belongs to this document alone: nothing in it is shared between
// documents.
func (c *Config) Locale() *locale.Locale {
	return locale.Resolve(c.Language, locale.Formatting{
		DateFmt:        c.Formatting.DateFmt,
		DecimalSep:     c.Formatting.DecimalSep,
		ThousandSep:    c.Formatting.ThousandSep,
		CurrencySymbol: c.Formatting.CurrencySymbol,
		CurrencyBefore: c.Formatting.CurrencyBefore,
		CurrencySpace:  c.Formatting.CurrencySpace,
	})
}

// ============================================================
// Tax calculation
// ============================================================

// RoundCents rounds a monetary amount half away from zero to two decimals.
// The value is first printed with six decimals so that binary float error
// (1.005*100 == 100.49999999999999) cannot push a .5 boundary down.
func RoundCents(x float64) float64 {
	cents, _ := strconv.ParseFloat(strconv.FormatFloat(x*100, 'f', 6, 64), 64)
	r := math.Round(cents) / 100
	if r == 0 {
		return 0 // never -0, which would print as "-0.00"
	}
	return r
}

// LineTotal is the net amount of one line item, rounded to cents.
func LineTotal(it Item) float64 {
	return RoundCents(it.Quantity * it.Price)
}

// CalcNet sums line-item totals (quantity * price), rounding each line to
// cents individually before summing — matching standard invoice tax rules.
// The sum is rounded again so float drift never reaches the tax base.
func CalcNet(items []Item) float64 {
	total := 0.0
	for _, it := range items {
		total += LineTotal(it)
	}
	return RoundCents(total)
}

// VATApplies reports whether VAT is charged under the given VAT config.
func VATApplies(vat VATConfig) bool {
	return vat.Liable && vat.Rate > 0 && !vat.ReverseCharge
}

// CalcTax computes the VAT amount for a net total under the given VAT config.
func CalcTax(net float64, vat VATConfig) float64 {
	if !VATApplies(vat) {
		return 0
	}
	return RoundCents(net * vat.Rate / 100)
}

// ============================================================
// Config loading
// ============================================================

// MaxFileSize bounds how large a config file may be before parsing.
// Defends against resource-exhaustion (e.g. YAML "billion laughs" style
// anchor expansion) from an unexpectedly huge or malicious input file.
const MaxFileSize = 5 << 20 // 5 MiB

// Load reads and parses a YAML or TOML config file, selecting the parser
// by file extension (falling back to trying both if the extension is
// unrecognized).
func Load(path string) (*Config, error) {
	cfg := &Config{}
	if err := decodeInto(cfg, path); err != nil {
		return nil, err
	}
	return cfg, nil
}

// decodeInto decodes the file at path on top of cfg. Both decoders only
// assign keys that are present in the file, so decoding several files in
// turn gives per-key precedence to the later file — including explicit
// false/0/"" values, which a "fill empty fields" merge cannot express.
// Unknown keys are an error: a misspelled or pre-English key such as
// "mwst:" would otherwise silently drop the VAT from the invoice.
// Relative logo and font paths are resolved against the directory of the
// file that set them.
func decodeInto(cfg *Config, path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() > MaxFileSize {
		return fmt.Errorf("config file too large (%d bytes, max %d)", info.Size(), MaxFileSize)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return DecodeLayer(cfg, data, path, filepath.Dir(path))
}

// DecodeLayer decodes one config layer from data on top of cfg, exactly
// like loading it from a file named name: the extension selects the
// parser, and relative logo and font paths are resolved against dir. It
// lets an approved copy of a definition, kept in the ledger, decode
// like the original file.
func DecodeLayer(cfg *Config, data []byte, name, dir string) error {
	if len(data) > MaxFileSize {
		return fmt.Errorf("config file too large (%d bytes, max %d)", len(data), MaxFileSize)
	}
	var err error
	prev := [...]string{cfg.Logo, cfg.Font.Regular, cfg.Font.Bold}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".yaml", ".yml":
		err = DecodeYAML(data, cfg)
	case ".toml":
		err = decodeTOML(data, cfg)
	default:
		// Decode into a copy so a failed YAML attempt can't leave partial
		// values behind before trying TOML.
		attempt := *cfg
		if yamlErr := DecodeYAML(data, &attempt); yamlErr != nil {
			attempt = *cfg
			if tomlErr := decodeTOML(data, &attempt); tomlErr != nil {
				return fmt.Errorf("could not parse file as YAML (%v) or TOML (%v)", yamlErr, tomlErr)
			}
		}
		*cfg = attempt
	}
	if err != nil {
		return err
	}
	for i, p := range []*string{&cfg.Logo, &cfg.Font.Regular, &cfg.Font.Bold} {
		if *p != prev[i] && *p != "" && !filepath.IsAbs(*p) {
			*p = filepath.Join(dir, *p)
		}
	}
	return nil
}

// DecodeYAML decodes data on top of v and rejects keys v has no field for.
// An empty document is not an error.
func DecodeYAML(data []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// decodeTOML decodes data on top of cfg the way DecodeYAML does.
// BurntSushi/toml fills an existing slice in place, so a later file's
// items[i] kept every field it left out (e.g. details) from the earlier
// file's items[i]; YAML always decodes fresh items.
func decodeTOML(data []byte, cfg *Config) error {
	var keys map[string]any
	if err := toml.Unmarshal(data, &keys); err != nil {
		return err
	}
	if _, ok := keys["items"]; ok {
		cfg.Items = nil
	}
	md, err := toml.Decode(string(data), cfg)
	if err != nil {
		return err
	}
	return UndecodedError(md)
}

// UndecodedError reports TOML keys that have no matching config field.
func UndecodedError(md toml.MetaData) error {
	keys := md.Undecoded()
	if len(keys) == 0 {
		return nil
	}
	names := make([]string, len(keys))
	for i, k := range keys {
		names[i] = k.String()
	}
	return fmt.Errorf("unknown key(s): %s", strings.Join(names, ", "))
}

// LocalOverridePath returns the conventional "local override" path for a
// config file: inserting ".local" before the extension, e.g.
// "company.yaml" -> "company.local.yaml". This lets a team commit a safe
// template config while each user keeps real, sensitive data (bank
// details, tax IDs, ...) in an untracked sibling file. Callers are
// expected to add "*.local.*" to .gitignore.
func LocalOverridePath(path string) string {
	ext := filepath.Ext(path)
	base := strings.TrimSuffix(path, ext)
	return base + ".local" + ext
}

// LoadWithLocalOverride loads the config at path, then — if a sibling
// "<name>.local.<ext>" file exists (see LocalOverridePath) — loads it too
// and lets its values take precedence over the base file wherever it sets
// them. This is the mechanism for keeping real company/bank data out of
// version control while still shipping a safe example config.
//
// It returns the merged config and, if an override was applied, the path
// to the override file that was used (otherwise an empty string).
func LoadWithLocalOverride(path string) (*Config, string, error) {
	cfg := &Config{}
	overridePath, err := LoadInto(cfg, path)
	if err != nil {
		return nil, "", err
	}
	return cfg, overridePath, nil
}

// LoadInto decodes the config at path, then its local override (if one
// exists), on top of cfg. Every key a later file sets wins; everything it
// leaves out keeps its earlier value. Used to layer company.yaml,
// company.local.yaml, invoice.yaml and invoice.local.yaml in that order.
// It returns the override path that was applied, or "".
func LoadInto(cfg *Config, path string) (string, error) {
	if err := decodeInto(cfg, path); err != nil {
		return "", err
	}
	overridePath := LocalOverridePath(path)
	if _, statErr := os.Stat(overridePath); statErr != nil {
		if errors.Is(statErr, fs.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("error checking local override %s: %w", overridePath, statErr)
	}
	if err := decodeInto(cfg, overridePath); err != nil {
		return "", fmt.Errorf("error loading local override %s: %w", overridePath, err)
	}
	return overridePath, nil
}

// ============================================================
// Font discovery
// ============================================================

var fontCandidates = []struct{ regular, bold string }{
	// Linux
	{"/usr/share/fonts/liberation-sans-fonts/LiberationSans-Regular.ttf", "/usr/share/fonts/liberation-sans-fonts/LiberationSans-Bold.ttf"},
	{"/usr/share/fonts/dejavu-sans-fonts/DejaVuSans.ttf", "/usr/share/fonts/dejavu-sans-fonts/DejaVuSans-Bold.ttf"},
	{"/usr/share/fonts/google-noto-sans-fonts/NotoSans-Regular.ttf", "/usr/share/fonts/google-noto-sans-fonts/NotoSans-Bold.ttf"},
	{"/usr/share/fonts/truetype/liberation/LiberationSans-Regular.ttf", "/usr/share/fonts/truetype/liberation/LiberationSans-Bold.ttf"},
	{"/usr/share/fonts/truetype/dejavu/DejaVuSans.ttf", "/usr/share/fonts/truetype/dejavu/DejaVuSans-Bold.ttf"},
	{"/usr/share/fonts/truetype/noto/NotoSans-Regular.ttf", "/usr/share/fonts/truetype/noto/NotoSans-Bold.ttf"},
	{"/usr/share/fonts/TTF/DejaVuSans.ttf", "/usr/share/fonts/TTF/DejaVuSans-Bold.ttf"},
	// Alpine Linux (ttf-liberation package)
	{"/usr/share/fonts/liberation/LiberationSans-Regular.ttf", "/usr/share/fonts/liberation/LiberationSans-Bold.ttf"},
	// macOS
	{"/Library/Fonts/Arial.ttf", "/Library/Fonts/Arial Bold.ttf"},
	{"/Library/Fonts/Supplemental/Arial.ttf", "/Library/Fonts/Supplemental/Arial Bold.ttf"},
	{"/System/Library/Fonts/Supplemental/Arial.ttf", "/System/Library/Fonts/Supplemental/Arial Bold.ttf"},
	{"/System/Library/Fonts/Supplemental/Helvetica.ttf", "/System/Library/Fonts/Supplemental/Helvetica Bold.ttf"},
	// Windows
	{`C:\Windows\Fonts\arial.ttf`, `C:\Windows\Fonts\arialbd.ttf`},
	{`C:\Windows\Fonts\calibri.ttf`, `C:\Windows\Fonts\calibrib.ttf`},
	{`C:\Windows\Fonts\segoeui.ttf`, `C:\Windows\Fonts\segoeuib.ttf`},
}

// FindFonts locates a regular/bold TTF font pair, checking (in order):
// explicit config, the INVOICE_FONT_REGULAR/INVOICE_FONT_BOLD env vars,
// and a list of common OS font locations (Linux, macOS, Windows).
func FindFonts(cfg *Config) (string, string, error) {
	if cfg.Font.Regular != "" && cfg.Font.Bold != "" {
		if _, err := os.Stat(cfg.Font.Regular); err != nil {
			return "", "", fmt.Errorf("font regular not found: %s", cfg.Font.Regular)
		}
		if _, err := os.Stat(cfg.Font.Bold); err != nil {
			return "", "", fmt.Errorf("font bold not found: %s", cfg.Font.Bold)
		}
		return cfg.Font.Regular, cfg.Font.Bold, nil
	}
	if envReg, envBold := os.Getenv("INVOICE_FONT_REGULAR"), os.Getenv("INVOICE_FONT_BOLD"); envReg != "" && envBold != "" {
		if _, err := os.Stat(envReg); err == nil {
			if _, err := os.Stat(envBold); err == nil {
				return envReg, envBold, nil
			}
		}
	}
	for _, c := range fontCandidates {
		if _, err := os.Stat(c.regular); err == nil {
			if _, err := os.Stat(c.bold); err == nil {
				return c.regular, c.bold, nil
			}
		}
	}
	return "", "", fmt.Errorf("no TTF fonts found – install e.g.: sudo dnf install liberation-sans-fonts (Linux), or set font.regular/font.bold in the config, or INVOICE_FONT_REGULAR/INVOICE_FONT_BOLD env vars")
}

// ============================================================
// Sanitizing
// ============================================================

// SanitizeFilenamePart strips characters that could escape the intended
// output directory (path separators, "..", NUL) from a value that is
// about to be interpolated into a generated filename. The invoice number
// comes from user-supplied config data, so it must not be trusted as
// path-safe. Whitespace collapses to single underscores: the generated
// filenames use underscores as their only separator — no spaces (shell
// quoting hazards) and no semicolons (POSIX command separator: an
// unquoted reference would execute the company name as a command).
func SanitizeFilenamePart(s string) string {
	s = strings.ReplaceAll(s, "\x00", "")
	s = strings.ReplaceAll(s, "/", "-")
	s = strings.ReplaceAll(s, "\\", "-")
	s = strings.ReplaceAll(s, "..", "-")
	// Characters invalid in Windows filenames (harmless to also strip
	// them on Unix, where they're legal but awkward in filenames).
	for _, c := range []string{":", "*", "?", "\"", "<", ">", "|"} {
		s = strings.ReplaceAll(s, c, "")
	}
	// Any whitespace run becomes one underscore, so a company like
	// "My Company GmbH" yields "My_Company_GmbH" in the file name.
	s = strings.Join(strings.Fields(s), "_")
	if s == "" {
		s = "unnamed"
	}
	return s
}
