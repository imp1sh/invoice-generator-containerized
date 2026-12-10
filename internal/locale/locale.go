// Package locale provides language-specific labels and locale-aware
// number, currency, and date formatting for invoice rendering.
package locale

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// Labels holds all translatable UI strings for the invoice PDF.
type Labels struct {
	InvoiceTitle   string
	InvoiceFrom    string
	InvoiceTo      string
	Details        string
	Description    string
	Quantity       string
	UnitPrice      string
	Amount         string
	Summary        string
	Subtotal       string
	Tax            string
	Total          string
	InvoiceNr      string
	InvoiceDate    string
	DueDate        string
	Status         string
	Notes          string
	PaymentTerms   string
	PaymentMethods string
	BankAccount    string
	TaxID          string
	TaxOverview    string
	Taxable        string
	TaxAmount      string
	Page           string

	// Quote (Angebot) specific — used instead of the invoice-title/number/
	// due-date labels above when rendering a quote rather than an invoice.
	QuoteTitle string
	QuoteNr    string
	QuoteDate  string
	QuoteTo    string
	ValidUntil string

	// TaxNumber labels the national tax number, shown when there is no
	// VAT ID (TaxID labels the VAT ID).
	TaxNumber string

	// ReverseCharge is the invoice notice for vat.reverse_charge.
	ReverseCharge string

	// Preview stands in for the number on a preview, which has none.
	Preview string
	// ServiceDate and ServicePeriod label an item's date of service.
	ServiceDate   string
	ServicePeriod string
	// ServiceDateIsInvoiceDate states the time of supply when no item
	// carries a date of its own.
	ServiceDateIsInvoiceDate string
	// OfferReference names the offer an invoice is based on; it is
	// formatted with the offer number and the offer date.
	OfferReference string
	// EPCQR is the caption under the payment QR code.
	EPCQR string
}

// Locale defines formatting rules and labels for a language.
type Locale struct {
	Labels     Labels
	DateFormat string
	// nativeDateFormat is the language's own layout. Dates in a config are
	// written in it even when format.date changes how they are printed.
	nativeDateFormat string
	DecimalSep       string
	ThousandSep      string
	CurrencyPos      string // "before" or "after"
	CurrencySpace    bool
	// currencySymbol replaces the display symbol of the currency this
	// locale formats (format.currency_symbol). A document has one
	// currency and a Locale is resolved per document, so the override
	// cannot reach another document.
	currencySymbol string
}

// Formatting carries locale formatting overrides taken from a config file.
// It mirrors the subset of config fields that resolveLocale-style code needs,
// letting this package stay decoupled from the config package's YAML/TOML tags.
type Formatting struct {
	DateFmt     string
	DecimalSep  string
	ThousandSep string
	// CurrencySymbol replaces the symbol of the document's currency.
	CurrencySymbol string
	CurrencyBefore *bool
	CurrencySpace  *bool
}

var locales = map[string]*Locale{
	"de": {
		Labels: Labels{
			InvoiceTitle: "Rechnung", InvoiceFrom: "VON", InvoiceTo: "RECHNUNG AN", Details: "RECHNUNGSDETAILS",
			Description: "BESCHREIBUNG", Quantity: "MENGE", UnitPrice: "EINZELPREIS", Amount: "BETRAG",
			Summary: "ZUSAMMENFASSUNG", Subtotal: "Zwischensumme", Tax: "Steuer", Total: "Gesamt",
			InvoiceNr: "Rechnung Nr.", InvoiceDate: "Rechnungsdatum", DueDate: "Fällig am", Status: "Status",
			Notes: "NOTIZEN", PaymentTerms: "ZAHLUNGSBEDINGUNGEN", PaymentMethods: "ZAHLUNGSMETHODEN",
			BankAccount: "BANKVERBINDUNG", TaxID: "USt-IdNr.", TaxOverview: "Steuerübersicht",
			Taxable: "Steuerpflichtig", TaxAmount: "Steuerbetrag", Page: "Seite",
			QuoteTitle: "Angebot", QuoteNr: "Angebot Nr.", ValidUntil: "Gültig bis", QuoteDate: "Angebotsdatum", QuoteTo: "ANGEBOT AN",
			TaxNumber:     "Steuernr.",
			ReverseCharge: "Steuerschuldnerschaft des Leistungsempfängers (Reverse Charge).",
			Preview:       "VORSCHAU", ServiceDate: "Leistungsdatum", ServicePeriod: "Leistungszeitraum",
			ServiceDateIsInvoiceDate: "Leistungsdatum entspricht Rechnungsdatum.",
			OfferReference:           "Gemäß Angebot %s vom %s.",
			EPCQR:                    "Mit Banking-App scannen (GiroCode)",
		},
		DateFormat: "02.01.2006", DecimalSep: ",", ThousandSep: ".", CurrencyPos: "after", CurrencySpace: true,
	},
	"en": {
		Labels: Labels{
			InvoiceTitle: "Invoice", InvoiceFrom: "FROM", InvoiceTo: "BILL TO", Details: "LINE ITEMS",
			Description: "DESCRIPTION", Quantity: "QTY", UnitPrice: "UNIT PRICE", Amount: "AMOUNT",
			Summary: "SUMMARY", Subtotal: "Subtotal", Tax: "Tax", Total: "Total",
			InvoiceNr: "Invoice No.", InvoiceDate: "Invoice Date", DueDate: "Due Date", Status: "Status",
			Notes: "NOTES", PaymentTerms: "PAYMENT TERMS", PaymentMethods: "PAYMENT METHODS",
			BankAccount: "BANK ACCOUNT", TaxID: "Tax ID", TaxOverview: "Tax Overview",
			Taxable: "Taxable", TaxAmount: "Tax Amount", Page: "Page",
			QuoteTitle: "Quote", QuoteNr: "Quote No.", ValidUntil: "Valid Until", QuoteDate: "Quote Date", QuoteTo: "QUOTE FOR",
			TaxNumber:     "Tax No.",
			ReverseCharge: "Reverse charge: VAT to be accounted for by the recipient.",
			Preview:       "PREVIEW", ServiceDate: "Service date", ServicePeriod: "Service period",
			ServiceDateIsInvoiceDate: "The service date is the invoice date.",
			OfferReference:           "As per quote %s of %s.",
			EPCQR:                    "Scan with your banking app (EPC QR)",
		},
		DateFormat: "01/02/2006", DecimalSep: ".", ThousandSep: ",", CurrencyPos: "before", CurrencySpace: false,
	},
	"fr": {
		Labels: Labels{
			InvoiceTitle: "Facture", InvoiceFrom: "DE", InvoiceTo: "FACTURER À", Details: "DÉTAILS",
			Description: "DESCRIPTION", Quantity: "QTÉ", UnitPrice: "PRIX UNITAIRE", Amount: "MONTANT",
			Summary: "RÉSUMÉ", Subtotal: "Sous-total", Tax: "TVA", Total: "Total",
			InvoiceNr: "Facture n°", InvoiceDate: "Date de facture", DueDate: "Échéance", Status: "Statut",
			Notes: "REMARQUES", PaymentTerms: "CONDITIONS DE PAIEMENT", PaymentMethods: "MODES DE PAIEMENT",
			BankAccount: "COORDONNÉES BANCAIRES", TaxID: "N° TVA", TaxOverview: "Détail TVA",
			Taxable: "Base HT", TaxAmount: "Montant TVA", Page: "Page",
			QuoteTitle: "Devis", QuoteNr: "Devis n°", ValidUntil: "Valable jusqu'au", QuoteDate: "Date du devis", QuoteTo: "DEVIS POUR",
			TaxNumber:     "N° fiscal",
			ReverseCharge: "Autoliquidation : TVA due par le preneur.",
			Preview:       "APERÇU", ServiceDate: "Date de prestation", ServicePeriod: "Période de prestation",
			ServiceDateIsInvoiceDate: "La date de prestation est la date de facture.",
			OfferReference:           "Selon devis %s du %s.",
			EPCQR:                    "Scanner avec l'appli bancaire (EPC QR)",
		},
		DateFormat: "02/01/2006", DecimalSep: ",", ThousandSep: " ", CurrencyPos: "after", CurrencySpace: true,
	},
	"es": {
		Labels: Labels{
			InvoiceTitle: "Factura", InvoiceFrom: "DE", InvoiceTo: "FACTURAR A", Details: "DETALLE",
			Description: "DESCRIPCIÓN", Quantity: "CANTIDAD", UnitPrice: "PRECIO UNIT.", Amount: "IMPORTE",
			Summary: "RESUMEN", Subtotal: "Subtotal", Tax: "IVA", Total: "Total",
			InvoiceNr: "Factura #", InvoiceDate: "Fecha de factura", DueDate: "Vencimiento", Status: "Estado",
			Notes: "NOTAS", PaymentTerms: "CONDICIONES DE PAGO", PaymentMethods: "MÉTODOS DE PAGO",
			BankAccount: "CUENTA BANCARIA", TaxID: "NIF/CIF", TaxOverview: "Desglose de impuestos",
			Taxable: "Base imponible", TaxAmount: "Cuota", Page: "Página",
			QuoteTitle: "Presupuesto", QuoteNr: "Presupuesto #", ValidUntil: "Válido hasta", QuoteDate: "Fecha del presupuesto", QuoteTo: "PRESUPUESTO PARA",
			TaxNumber:     "N.º fiscal",
			ReverseCharge: "Inversión del sujeto pasivo.",
			Preview:       "VISTA PREVIA", ServiceDate: "Fecha del servicio", ServicePeriod: "Período del servicio",
			ServiceDateIsInvoiceDate: "La fecha del servicio es la fecha de la factura.",
			OfferReference:           "Según presupuesto %s del %s.",
			EPCQR:                    "Escanee con su app bancaria (EPC QR)",
		},
		DateFormat: "02/01/2006", DecimalSep: ",", ThousandSep: ".", CurrencyPos: "after", CurrencySpace: true,
	},
	"it": {
		Labels: Labels{
			InvoiceTitle: "Fattura", InvoiceFrom: "DA", InvoiceTo: "FATTURARE A", Details: "DETTAGLI",
			Description: "DESCRIZIONE", Quantity: "QTÀ", UnitPrice: "PREZZO UNIT.", Amount: "IMPORTO",
			Summary: "RIEPILOGO", Subtotal: "Subtotale", Tax: "IVA", Total: "Totale",
			InvoiceNr: "Fattura n.", InvoiceDate: "Data fattura", DueDate: "Scadenza", Status: "Stato",
			Notes: "NOTE", PaymentTerms: "CONDIZIONI DI PAGAMENTO", PaymentMethods: "METODI DI PAGAMENTO",
			BankAccount: "COORDINATE BANCARIE", TaxID: "P.IVA", TaxOverview: "Dettaglio IVA",
			Taxable: "Imponibile", TaxAmount: "Imposta", Page: "Pagina",
			QuoteTitle: "Preventivo", QuoteNr: "Preventivo n.", ValidUntil: "Valido fino al", QuoteDate: "Data preventivo", QuoteTo: "PREVENTIVO PER",
			TaxNumber:     "Cod. fiscale",
			ReverseCharge: "Inversione contabile.",
			Preview:       "ANTEPRIMA", ServiceDate: "Data della prestazione", ServicePeriod: "Periodo della prestazione",
			ServiceDateIsInvoiceDate: "La data della prestazione è la data della fattura.",
			OfferReference:           "Come da preventivo %s del %s.",
			EPCQR:                    "Inquadra con la tua app bancaria (EPC QR)",
		},
		DateFormat: "02/01/2006", DecimalSep: ",", ThousandSep: ".", CurrencyPos: "after", CurrencySpace: true,
	},
	"nl": {
		Labels: Labels{
			InvoiceTitle: "Factuur", InvoiceFrom: "VAN", InvoiceTo: "FACTUREREN AAN", Details: "FACTUURDETAILS",
			Description: "OMSCHRIJVING", Quantity: "AANTAL", UnitPrice: "EENHEIDSPRIJS", Amount: "BEDRAG",
			Summary: "SAMENVATTING", Subtotal: "Subtotaal", Tax: "BTW", Total: "Totaal",
			InvoiceNr: "Factuur #", InvoiceDate: "Factuurdatum", DueDate: "Vervaldatum", Status: "Status",
			Notes: "OPMERKINGEN", PaymentTerms: "BETALINGSVOORWAARDEN", PaymentMethods: "BETAALMETHODEN",
			BankAccount: "BANKREKENING", TaxID: "BTW-nr.", TaxOverview: "BTW-overzicht",
			Taxable: "Belastbaar", TaxAmount: "BTW-bedrag", Page: "Pagina",
			QuoteTitle: "Offerte", QuoteNr: "Offerte #", ValidUntil: "Geldig tot", QuoteDate: "Offertedatum", QuoteTo: "OFFERTE VOOR",
			TaxNumber:     "Fiscaal nr.",
			ReverseCharge: "Btw verlegd.",
			Preview:       "VOORBEELD", ServiceDate: "Leverdatum", ServicePeriod: "Leveringsperiode",
			ServiceDateIsInvoiceDate: "De leverdatum is de factuurdatum.",
			OfferReference:           "Volgens offerte %s van %s.",
			EPCQR:                    "Scan met uw bank-app (EPC-QR)",
		},
		DateFormat: "02-01-2006", DecimalSep: ",", ThousandSep: ".", CurrencyPos: "before", CurrencySpace: true,
	},
	"pt": {
		Labels: Labels{
			InvoiceTitle: "Fatura", InvoiceFrom: "DE", InvoiceTo: "FATURAR PARA", Details: "DETALHES",
			Description: "DESCRIÇÃO", Quantity: "QTD", UnitPrice: "PREÇO UNIT.", Amount: "VALOR",
			Summary: "RESUMO", Subtotal: "Subtotal", Tax: "IVA", Total: "Total",
			InvoiceNr: "Fatura #", InvoiceDate: "Data da fatura", DueDate: "Vencimento", Status: "Estado",
			Notes: "NOTAS", PaymentTerms: "CONDIÇÕES DE PAGAMENTO", PaymentMethods: "MÉTODOS DE PAGAMENTO",
			BankAccount: "DADOS BANCÁRIOS", TaxID: "NIF", TaxOverview: "Resumo IVA",
			Taxable: "Base tributável", TaxAmount: "Valor IVA", Page: "Página",
			QuoteTitle: "Orçamento", QuoteNr: "Orçamento #", ValidUntil: "Válido até", QuoteDate: "Data do orçamento", QuoteTo: "ORÇAMENTO PARA",
			TaxNumber:     "N.º fiscal",
			ReverseCharge: "Autoliquidação.",
			Preview:       "PRÉ-VISUALIZAÇÃO", ServiceDate: "Data do serviço", ServicePeriod: "Período do serviço",
			ServiceDateIsInvoiceDate: "A data do serviço é a data da fatura.",
			OfferReference:           "Conforme orçamento %s de %s.",
			EPCQR:                    "Digitalize com a app do banco (EPC QR)",
		},
		DateFormat: "02/01/2006", DecimalSep: ",", ThousandSep: ".", CurrencyPos: "after", CurrencySpace: true,
	},
}

var currencySymbols = map[string]string{
	"EUR": "€", "USD": "$", "GBP": "£", "CHF": "CHF", "JPY": "¥", "CNY": "¥",
	"SEK": "kr", "NOK": "kr", "DKK": "kr", "PLN": "zł", "CZK": "Kč", "HUF": "Ft",
	"RON": "lei", "TRY": "₺", "RUB": "₽", "INR": "₹", "BRL": "R$", "AUD": "A$",
	"CAD": "C$", "NZD": "NZ$", "MXN": "MX$", "ZAR": "R", "KRW": "₩", "THB": "฿",
}

// SupportedLanguages returns the list of supported ISO 639-1 language codes.
func SupportedLanguages() []string {
	return []string{"de", "en", "fr", "es", "it", "nl", "pt"}
}

// DefaultLanguage is the language of a document that names none.
const DefaultLanguage = "de"

// Get returns the locale for a language code, falling back to German
// if the code is unknown.
func Get(code string) *Locale {
	if loc, ok := locales[Normalize(code)]; ok {
		return loc
	}
	return locales[DefaultLanguage]
}

// Normalize maps a language code as written in a definition — "EN",
// "en-US", "de_DE" — to its lower-case language, the key of every
// per-language lookup: the locale, language_overrides, the mail
// template, the country names. An empty code is the default language.
// The language need not be a supported one: a mail template may exist
// for a language that has no built-in labels.
func Normalize(code string) string {
	code = strings.ToLower(strings.TrimSpace(code))
	if i := strings.IndexAny(code, "-_"); i > 0 {
		code = code[:i]
	}
	if code == "" {
		return DefaultLanguage
	}
	return code
}

// Candidates lists the codes a per-language resource (a
// language_overrides entry, a mail template) is looked up by, most
// specific first: the code as written, then its normalized form. A
// document in "en_US" finds an en_US resource before the en one, and a
// resource kept under "en" serves "EN" and "en-GB" alike.
func Candidates(code string) []string {
	written := strings.TrimSpace(code)
	if normalized := Normalize(code); written != "" && written != normalized {
		return []string{written, normalized}
	}
	return []string{Normalize(code)}
}

// Supported reports whether code names one of the supported languages.
func Supported(code string) bool {
	_, ok := locales[Normalize(code)]
	return ok
}

// Resolve picks the base locale for cfg's language and applies any
// formatting overrides on top of it. The returned Locale is an
// independent copy — mutating it never affects the shared base locale.
func Resolve(language string, overrides Formatting) *Locale {
	base := Get(language)
	loc := *base // clone
	loc.nativeDateFormat = base.DateFormat
	loc.currencySymbol = overrides.CurrencySymbol

	if overrides.DateFmt != "" {
		loc.DateFormat = overrides.DateFmt
	}
	if overrides.DecimalSep != "" {
		loc.DecimalSep = overrides.DecimalSep
	}
	if overrides.ThousandSep != "" {
		loc.ThousandSep = overrides.ThousandSep
	}
	if overrides.CurrencyBefore != nil {
		if *overrides.CurrencyBefore {
			loc.CurrencyPos = "before"
		} else {
			loc.CurrencyPos = "after"
		}
	}
	if overrides.CurrencySpace != nil {
		loc.CurrencySpace = *overrides.CurrencySpace
	}

	return &loc
}

// countryNames maps common ISO 3166-1 alpha-2 codes to their localized
// display name, per supported language. Codes not listed here fall back
// to the raw code (see CountryName) — this covers the countries that
// come up in everyday DACH/EU invoicing, not an exhaustive ISO list.
var countryNames = map[string]map[string]string{
	"de": {
		"DE": "Deutschland", "AT": "Österreich", "CH": "Schweiz", "FR": "Frankreich",
		"IT": "Italien", "ES": "Spanien", "PT": "Portugal", "NL": "Niederlande",
		"BE": "Belgien", "LU": "Luxemburg", "PL": "Polen", "CZ": "Tschechien",
		"DK": "Dänemark", "SE": "Schweden", "NO": "Norwegen", "GB": "Vereinigtes Königreich",
		"US": "USA", "IE": "Irland",
	},
	"en": {
		"DE": "Germany", "AT": "Austria", "CH": "Switzerland", "FR": "France",
		"IT": "Italy", "ES": "Spain", "PT": "Portugal", "NL": "Netherlands",
		"BE": "Belgium", "LU": "Luxembourg", "PL": "Poland", "CZ": "Czechia",
		"DK": "Denmark", "SE": "Sweden", "NO": "Norway", "GB": "United Kingdom",
		"US": "United States", "IE": "Ireland",
	},
	"fr": {
		"DE": "Allemagne", "AT": "Autriche", "CH": "Suisse", "FR": "France",
		"IT": "Italie", "ES": "Espagne", "PT": "Portugal", "NL": "Pays-Bas",
		"BE": "Belgique", "LU": "Luxembourg", "GB": "Royaume-Uni", "US": "États-Unis",
	},
	"es": {
		"DE": "Alemania", "AT": "Austria", "CH": "Suiza", "FR": "Francia",
		"IT": "Italia", "ES": "España", "PT": "Portugal", "NL": "Países Bajos",
		"BE": "Bélgica", "GB": "Reino Unido", "US": "Estados Unidos",
	},
	"it": {
		"DE": "Germania", "AT": "Austria", "CH": "Svizzera", "FR": "Francia",
		"IT": "Italia", "ES": "Spagna", "PT": "Portogallo", "NL": "Paesi Bassi",
		"BE": "Belgio", "GB": "Regno Unito", "US": "Stati Uniti",
	},
	"nl": {
		"DE": "Duitsland", "AT": "Oostenrijk", "CH": "Zwitserland", "FR": "Frankrijk",
		"IT": "Italië", "ES": "Spanje", "PT": "Portugal", "NL": "Nederland",
		"BE": "België", "GB": "Verenigd Koninkrijk", "US": "Verenigde Staten",
	},
	"pt": {
		"DE": "Alemanha", "AT": "Áustria", "CH": "Suíça", "FR": "França",
		"IT": "Itália", "ES": "Espanha", "PT": "Portugal", "NL": "Países Baixos",
		"BE": "Bélgica", "GB": "Reino Unido", "US": "Estados Unidos",
	},
}

// CountryName resolves an ISO 3166-1 alpha-2 code to a display name in
// the given invoice language. Falls back to the raw code if the
// language or code isn't in the (intentionally small) lookup table.
func CountryName(code, lang string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return ""
	}
	if names, ok := countryNames[Normalize(lang)]; ok {
		if name, ok := names[code]; ok {
			return name
		}
	}
	return code
}

// CurrencySymbol returns the display symbol for a currency code, falling
// back to the code itself (or "€" if empty) when the symbol is unknown.
func CurrencySymbol(code string) string {
	code = strings.ToUpper(strings.TrimSpace(code))
	if sym, ok := currencySymbols[code]; ok {
		return sym
	}
	if code != "" {
		return code
	}
	return "€"
}

// FormatNumber formats a float with locale-specific separators.
func (l *Locale) FormatNumber(f float64, decimals int) string {
	mult := math.Pow(10, float64(decimals))
	rounded := math.Round(math.Abs(f)*mult) / mult
	neg := f < 0 && rounded != 0 // never "-0,00"
	s := fmt.Sprintf("%.*f", decimals, rounded)

	parts := strings.SplitN(s, ".", 2)
	intPart := parts[0]

	if l.ThousandSep != "" && len(intPart) > 3 {
		var buf strings.Builder
		for i := 0; i < len(intPart); i++ {
			if i > 0 && (len(intPart)-i)%3 == 0 {
				buf.WriteString(l.ThousandSep)
			}
			buf.WriteByte(intPart[i])
		}
		intPart = buf.String()
	}

	result := intPart
	if decimals > 0 && len(parts) > 1 {
		result += l.DecimalSep + parts[1]
	}
	if neg {
		result = "-" + result
	}
	return result
}

// FormatCurrency formats a monetary amount with symbol in the correct position.
func (l *Locale) FormatCurrency(f float64, currencyCode string) string {
	return l.formatMoney(f, 2, currencyCode)
}

// FormatPrice formats a unit price like FormatCurrency, but keeps the
// decimals a sub-cent price needs (0.125 per kWh), see PriceDecimals.
func (l *Locale) FormatPrice(f float64, currencyCode string) string {
	return l.formatMoney(f, PriceDecimals(f), currencyCode)
}

// PriceDecimals is the number of decimals that shows a unit price exactly:
// 2 for whole cents, up to 6 for sub-cent prices. Line totals use the exact
// price, so a price rounded to cents would not add up to them.
func PriceDecimals(f float64) int {
	s := strings.TrimRight(strconv.FormatFloat(f, 'f', 6, 64), "0")
	return max(len(s)-strings.IndexByte(s, '.')-1, 2)
}

func (l *Locale) formatMoney(f float64, decimals int, currencyCode string) string {
	sym := l.currencySymbol
	if sym == "" {
		sym = CurrencySymbol(currencyCode)
	}
	num := l.FormatNumber(f, decimals)
	if l.CurrencyPos == "before" && strings.HasPrefix(num, "-") {
		// "-$50.00", not "$-50.00"
		sym, num = "-"+sym, num[1:]
	}

	if l.CurrencyPos == "before" {
		if l.CurrencySpace {
			return sym + " " + num
		}
		return sym + num
	}
	if l.CurrencySpace {
		return num + " " + sym
	}
	return num + sym
}

// FormatQuantity formats a quantity with auto-detected decimal places.
func (l *Locale) FormatQuantity(f float64) string {
	if f == math.Floor(f) {
		return l.FormatNumber(f, 0)
	}
	s := strings.TrimRight(fmt.Sprintf("%.4f", f), "0")
	parts := strings.SplitN(s, ".", 2)
	decimals := 1
	if len(parts) == 2 {
		decimals = len(parts[1])
	}
	return l.FormatNumber(f, decimals)
}

// ParseDate tries several common date formats.
func ParseDate(input string) (time.Time, error) {
	formats := []string{
		"02.01.2006", "2.1.2006", "2006-01-02",
		"01/02/2006", "1/2/2006", "02-01-2006",
	}
	input = strings.TrimSpace(input)
	for _, f := range formats {
		if t, err := time.Parse(f, input); err == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unknown date format: %s", input)
}

// ParseDate parses input in this locale's own date format first, then in
// the generic formats. Without the locale format first, a French/Spanish/
// Italian/Portuguese "05/03/2026" (5 March) matched the US layout and was
// read as 3 May.
func (l *Locale) ParseDate(input string) (time.Time, error) {
	input = strings.TrimSpace(input)
	for _, layout := range []string{l.DateFormat, l.nativeDateFormat} {
		if layout == "" {
			continue
		}
		if t, err := time.Parse(layout, input); err == nil {
			return t, nil
		}
	}
	return ParseDate(input)
}

// FormatDate parses and reformats a date string. Unparseable input is
// returned unchanged so that malformed dates don't crash rendering.
func (l *Locale) FormatDate(input string) string {
	t, err := l.ParseDate(input)
	if err != nil {
		return input
	}
	return t.Format(l.DateFormat)
}

// ParseColor converts a hex color string ("#RRGGBB" or "RRGGBB") to RGB
// components. Falls back to the default accent color (#5B9BD5) for any
// malformed input (wrong length or non-hex characters).
func ParseColor(hex string) (int, int, int) {
	const defR, defG, defB = 91, 155, 213 // default: #5B9BD5

	hex = strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(hex) != 6 || !isHex(hex) {
		return defR, defG, defB
	}
	r, err1 := strconv.ParseUint(hex[0:2], 16, 8)
	g, err2 := strconv.ParseUint(hex[2:4], 16, 8)
	b, err3 := strconv.ParseUint(hex[4:6], 16, 8)
	if err1 != nil || err2 != nil || err3 != nil {
		return defR, defG, defB
	}
	return int(r), int(g), int(b)
}

// isHex reports whether every byte in s is an ASCII hex digit.
func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		isUpper := c >= 'A' && c <= 'F'
		if !isDigit && !isLower && !isUpper {
			return false
		}
	}
	return true
}

// DarkenColor produces a slightly darker shade of a hex color, used for
// header gradient/accent effects.
func DarkenColor(hex string) string {
	r, g, b := ParseColor(hex)
	const f = 0.82
	return fmt.Sprintf("#%02x%02x%02x", int(float64(r)*f), int(float64(g)*f), int(float64(b)*f))
}
