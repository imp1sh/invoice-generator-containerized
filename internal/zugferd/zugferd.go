// Package zugferd generates Factur-X / ZUGFeRD e-invoice XML (CII, BASIC
// profile, EN 16931 compliant) from an invoice config.
package zugferd

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
)

// Unit code mapping: German + English unit names → UN/ECE Recommendation 20 codes
var unitCodes = map[string]string{
	"stunde": "HUR", "stunde(n)": "HUR", "stunden": "HUR", "h": "HUR", "std": "HUR", "std.": "HUR",
	"stück": "C62", "stueck": "C62", "stk": "C62", "stk.": "C62",
	"pauschal": "C62", "pausch.": "C62",
	"tag": "DAY", "tag(e)": "DAY", "tage": "DAY",
	"monat": "MON", "monat(e)": "MON", "monate": "MON",
	"kg": "KGM", "km": "KMT", "m": "MTR", "l": "LTR", "liter": "LTR",
	"m2": "MTK", "m3": "MTQ", "kwh": "KWH",
	// English
	"hour": "HUR", "hours": "HUR", "piece": "C62", "pieces": "C62",
	"day": "DAY", "days": "DAY", "month": "MON", "months": "MON",
	"flat": "C62", "unit": "C62", "units": "C62",
	// "(s)" forms used by the `invoice init` templates
	"hour(s)": "HUR", "day(s)": "DAY", "month(s)": "MON", "piece(s)": "C62", "unit(s)": "C62",
}

func mapUnitCode(unit string) string {
	key := strings.ToLower(strings.TrimSpace(unit))
	if code, ok := unitCodes[key]; ok {
		return code
	}
	return "C62" // default: piece/unit
}

// convertDate parses dateStr exactly like the PDF renderers do (locale
// format first) and returns it in CII format 102 (YYYYMMDD). Unparseable
// input is an error: passing it through would produce an invalid e-invoice.
func convertDate(loc *locale.Locale, field, dateStr string) (string, error) {
	t, err := loc.ParseDate(dateStr)
	if err != nil {
		return "", fmt.Errorf("invoice.%s: %w", field, err)
	}
	return t.Format("20060102"), nil
}

func xmlEsc(s string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(s)) // bytes.Buffer.Write never fails
	return buf.String()
}

// compact drops the spaces of the printed IBAN format ("DE89 3704
// ..."): the XML carries the electronic format that payment systems import.
func compact(s string) string {
	return strings.Join(strings.Fields(s), "")
}

func fmtAmount(f float64) string {
	return fmt.Sprintf("%.2f", config.RoundCents(f))
}

// fmtPrice keeps a sub-cent unit price exact (BT-146 has no 2-decimal
// limit), so price × quantity matches the line total computed from it.
func fmtPrice(f float64) string {
	return strconv.FormatFloat(f, 'f', locale.PriceDecimals(f), 64)
}

// code normalizes an ISO code (currency, country): the EN 16931 code lists
// are upper case, while the PDF renderers accept "eur" or " de ".
func code(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}

func fmtQuantity(f float64) string {
	if f == math.Floor(f) {
		return fmt.Sprintf("%.0f", f)
	}
	return fmt.Sprintf("%.4f", f)
}

// GenerateCII produces a Factur-X / ZUGFeRD CII XML (BASIC profile, EN 16931).
func GenerateCII(cfg *config.Config) ([]byte, error) {
	var b bytes.Buffer
	ind := 0

	w := func(format string, args ...any) {
		for i := 0; i < ind; i++ {
			b.WriteString("  ")
		}
		fmt.Fprintf(&b, format, args...)
		b.WriteByte('\n')
	}
	open := func(tag string) { w("<%s>", tag); ind++ }
	closeTag := func(tag string) { ind--; w("</%s>", tag) }

	// Defaults
	currency := code(cfg.Currency)
	if currency == "" {
		currency = "EUR"
	}
	sellerCountry := code(cfg.Company.Country)
	buyerCountry := code(cfg.Customer.Country)

	invoiceID := strings.TrimSpace(string(cfg.Invoice.Number))
	if invoiceID == "" {
		return nil, fmt.Errorf("invoice.number is required for an e-invoice")
	}
	if cfg.VAT.ReverseCharge && strings.TrimSpace(cfg.Customer.VatID) == "" {
		return nil, fmt.Errorf("customer.vat_id is required for a reverse charge e-invoice (EN 16931 BR-AE-02)")
	}
	if cfg.VAT.Liable && !cfg.VAT.ReverseCharge && cfg.VAT.Rate <= 0 {
		return nil, fmt.Errorf("vat.rate must be greater than 0 when vat.liable is true (EN 16931 BR-S-05)")
	}
	// BR-CO-26: at least one seller tax identifier — the VAT ID (BT-31,
	// schemeID VA) or the tax number (BT-32, schemeID FC). A small business
	// without a USt-IdNr (§19 UStG / Kleinunternehmer) invoices with its
	// Steuernummer/Steuer-ID in BT-32.
	if strings.TrimSpace(cfg.Company.VatID) == "" && strings.TrimSpace(cfg.Company.TaxNumber) == "" {
		return nil, fmt.Errorf("an e-invoice needs a seller tax identifier: company.vat_id (USt-IdNr, BT-31) or company.tax_number (Steuernummer/Steuer-ID, BT-32) — EN 16931 BR-CO-26")
	}
	// BR-9 / BR-11: the seller and the buyer postal address carry a country
	// code. It is never assumed: the PDF shows no country when none is
	// configured, so a default would exist in the XML only — and be wrong
	// for every party outside Germany.
	if sellerCountry == "" {
		return nil, fmt.Errorf("an e-invoice needs the seller's country: set company.country, e.g. DE — EN 16931 BR-9")
	}
	if buyerCountry == "" {
		return nil, fmt.Errorf("an e-invoice needs the buyer's country: set the customer's country, e.g. DE — EN 16931 BR-11")
	}
	for i, it := range cfg.Items {
		if it.Price < 0 {
			return nil, fmt.Errorf("items[%d].price must not be negative in an e-invoice (EN 16931 BR-27); use a negative quantity for a credit line", i+1)
		}
	}
	loc := cfg.Locale()
	issueDate, err := convertDate(loc, "date", cfg.Invoice.Date)
	if err != nil {
		return nil, err
	}
	dueDate := ""
	if strings.TrimSpace(cfg.Invoice.DueDate) != "" {
		if dueDate, err = convertDate(loc, "due_date", cfg.Invoice.DueDate); err != nil {
			return nil, err
		}
	}

	// Tax settings
	// S: standard rate, AE: reverse charge, E: exempt (small business).
	catCode, vatRate := "S", cfg.VAT.Rate
	switch {
	case cfg.VAT.ReverseCharge:
		catCode, vatRate = "AE", 0
	case !cfg.VAT.Liable:
		catCode, vatRate = "E", 0
	}

	type lineData struct {
		id, name          string
		qty, price, total float64
		unit, vCode       string
		vRate             float64
		// start and end are the item's date of service (BG-26), format 102.
		start, end string
	}
	var lines []lineData
	// The invoice period (BG-14) spans every item's date of service.
	periodStart, periodEnd := "", ""

	for i, it := range cfg.Items {
		total := config.LineTotal(it)
		name := it.Description
		if it.Details != "" {
			name += " - " + strings.Join(strings.Fields(strings.TrimSpace(it.Details)), " ")
		}
		ln := lineData{
			id:    fmt.Sprintf("%d", i+1),
			name:  name,
			qty:   it.Quantity,
			unit:  mapUnitCode(it.Unit),
			price: it.Price,
			total: total,
			vCode: catCode,
			vRate: vatRate,
		}
		if first, last, ok := it.ServicePeriod(); ok {
			field := fmt.Sprintf("items[%d] date", i+1)
			if ln.start, err = convertDate(loc, field, first); err != nil {
				return nil, err
			}
			if ln.end, err = convertDate(loc, field, last); err != nil {
				return nil, err
			}
			if periodStart == "" || ln.start < periodStart {
				periodStart = ln.start
			}
			if ln.end > periodEnd {
				periodEnd = ln.end
			}
		}
		lines = append(lines, ln)
	}
	allDated := config.AllItemsDated(cfg.Items)

	// Same computation as both PDF renderers, so PDF and XML always agree.
	taxBasis := config.CalcNet(cfg.Items)
	lineTotal := taxBasis
	taxAmount := config.CalcTax(taxBasis, cfg.VAT)
	grandTotal := config.RoundCents(taxBasis + taxAmount)

	// === XML output ===
	w(`<?xml version="1.0" encoding="UTF-8"?>`)
	b.WriteString("<rsm:CrossIndustryInvoice\n")
	b.WriteString(`    xmlns:rsm="urn:un:unece:uncefact:data:standard:CrossIndustryInvoice:100"` + "\n")
	b.WriteString(`    xmlns:ram="urn:un:unece:uncefact:data:standard:ReusableAggregateBusinessInformationEntity:100"` + "\n")
	b.WriteString(`    xmlns:udt="urn:un:unece:uncefact:data:standard:UnqualifiedDataType:100"` + "\n")
	b.WriteString(`    xmlns:qdt="urn:un:unece:uncefact:data:standard:QualifiedDataType:100">` + "\n")
	ind = 1

	// Document context
	open("rsm:ExchangedDocumentContext")
	open("ram:GuidelineSpecifiedDocumentContextParameter")
	w("<ram:ID>urn:cen.eu:en16931:2017#compliant#urn:factur-x.eu:1p0:basic</ram:ID>")
	closeTag("ram:GuidelineSpecifiedDocumentContextParameter")
	closeTag("rsm:ExchangedDocumentContext")

	// Document header
	open("rsm:ExchangedDocument")
	w("<ram:ID>%s</ram:ID>", xmlEsc(invoiceID))
	w("<ram:TypeCode>380</ram:TypeCode>")
	open("ram:IssueDateTime")
	w(`<udt:DateTimeString format="102">%s</udt:DateTimeString>`, issueDate)
	closeTag("ram:IssueDateTime")
	// BT-22: the invoice notes, e.g. the offer the invoice is based on.
	if notes := strings.TrimSpace(cfg.Notes); notes != "" {
		open("ram:IncludedNote")
		w("<ram:Content>%s</ram:Content>", xmlEsc(notes))
		closeTag("ram:IncludedNote")
	}
	closeTag("rsm:ExchangedDocument")

	// Trade transaction
	open("rsm:SupplyChainTradeTransaction")

	// Line items
	for _, ln := range lines {
		open("ram:IncludedSupplyChainTradeLineItem")

		open("ram:AssociatedDocumentLineDocument")
		w("<ram:LineID>%s</ram:LineID>", ln.id)
		closeTag("ram:AssociatedDocumentLineDocument")

		open("ram:SpecifiedTradeProduct")
		w("<ram:Name>%s</ram:Name>", xmlEsc(ln.name))
		closeTag("ram:SpecifiedTradeProduct")

		open("ram:SpecifiedLineTradeAgreement")
		open("ram:NetPriceProductTradePrice")
		w("<ram:ChargeAmount>%s</ram:ChargeAmount>", fmtPrice(ln.price))
		closeTag("ram:NetPriceProductTradePrice")
		closeTag("ram:SpecifiedLineTradeAgreement")

		open("ram:SpecifiedLineTradeDelivery")
		w(`<ram:BilledQuantity unitCode="%s">%s</ram:BilledQuantity>`, ln.unit, fmtQuantity(ln.qty))
		closeTag("ram:SpecifiedLineTradeDelivery")

		open("ram:SpecifiedLineTradeSettlement")
		open("ram:ApplicableTradeTax")
		w("<ram:TypeCode>VAT</ram:TypeCode>")
		w("<ram:CategoryCode>%s</ram:CategoryCode>", ln.vCode)
		w("<ram:RateApplicablePercent>%s</ram:RateApplicablePercent>", fmtAmount(ln.vRate))
		closeTag("ram:ApplicableTradeTax")
		// BG-26: the item's date of service (a day has start = end).
		if ln.start != "" {
			open("ram:BillingSpecifiedPeriod")
			open("ram:StartDateTime")
			w(`<udt:DateTimeString format="102">%s</udt:DateTimeString>`, ln.start)
			closeTag("ram:StartDateTime")
			open("ram:EndDateTime")
			w(`<udt:DateTimeString format="102">%s</udt:DateTimeString>`, ln.end)
			closeTag("ram:EndDateTime")
			closeTag("ram:BillingSpecifiedPeriod")
		}
		open("ram:SpecifiedTradeSettlementLineMonetarySummation")
		w("<ram:LineTotalAmount>%s</ram:LineTotalAmount>", fmtAmount(ln.total))
		closeTag("ram:SpecifiedTradeSettlementLineMonetarySummation")
		closeTag("ram:SpecifiedLineTradeSettlement")

		closeTag("ram:IncludedSupplyChainTradeLineItem")
	}

	// Seller
	open("ram:ApplicableHeaderTradeAgreement")
	open("ram:SellerTradeParty")
	// BT-29: the seller identification. A business without a USt-IdNr
	// (§19 UStG / Kleinunternehmer) carries its Steuernummer here: the
	// official schematron's BR-CO-26 accepts this identifier, but not the
	// FC-scheme tax registration (BT-32) alone.
	if cfg.Company.VatID == "" && cfg.Company.TaxNumber != "" {
		w("<ram:ID>%s</ram:ID>", xmlEsc(cfg.Company.TaxNumber))
	}
	w("<ram:Name>%s</ram:Name>", xmlEsc(cfg.Company.Name))
	// Empty elements are invalid (they fail PEPPOL-EN16931-R008): every
	// element but the mandatory country is written only when it carries
	// data.
	open("ram:PostalTradeAddress")
	if cfg.Company.ZIP != "" {
		w("<ram:PostcodeCode>%s</ram:PostcodeCode>", xmlEsc(cfg.Company.ZIP))
	}
	if cfg.Company.Address != "" {
		w("<ram:LineOne>%s</ram:LineOne>", xmlEsc(cfg.Company.Address))
	}
	if cfg.Company.City != "" {
		w("<ram:CityName>%s</ram:CityName>", xmlEsc(cfg.Company.City))
	}
	w("<ram:CountryID>%s</ram:CountryID>", xmlEsc(sellerCountry))
	closeTag("ram:PostalTradeAddress")
	if cfg.Company.Email != "" {
		open("ram:URIUniversalCommunication")
		w(`<ram:URIID schemeID="EM">%s</ram:URIID>`, xmlEsc(cfg.Company.Email))
		closeTag("ram:URIUniversalCommunication")
	}
	if cfg.Company.VatID != "" {
		open("ram:SpecifiedTaxRegistration")
		w(`<ram:ID schemeID="VA">%s</ram:ID>`, xmlEsc(cfg.Company.VatID))
		closeTag("ram:SpecifiedTaxRegistration")
	}
	if cfg.Company.TaxNumber != "" {
		open("ram:SpecifiedTaxRegistration")
		w(`<ram:ID schemeID="FC">%s</ram:ID>`, xmlEsc(cfg.Company.TaxNumber))
		closeTag("ram:SpecifiedTaxRegistration")
	}
	closeTag("ram:SellerTradeParty")

	// Buyer
	open("ram:BuyerTradeParty")
	w("<ram:Name>%s</ram:Name>", xmlEsc(cfg.Customer.Name))
	// Same as above: no empty elements — only the parts that carry data,
	// and the mandatory country.
	zip := cfg.Customer.ZIP
	zip = strings.TrimPrefix(zip, "D-")
	zip = strings.TrimPrefix(zip, "DE-")
	open("ram:PostalTradeAddress")
	if zip != "" {
		w("<ram:PostcodeCode>%s</ram:PostcodeCode>", xmlEsc(zip))
	}
	if cfg.Customer.Address != "" {
		w("<ram:LineOne>%s</ram:LineOne>", xmlEsc(cfg.Customer.Address))
	}
	if cfg.Customer.City != "" {
		w("<ram:CityName>%s</ram:CityName>", xmlEsc(cfg.Customer.City))
	}
	w("<ram:CountryID>%s</ram:CountryID>", xmlEsc(buyerCountry))
	closeTag("ram:PostalTradeAddress")
	if cfg.Customer.VatID != "" {
		open("ram:SpecifiedTaxRegistration")
		w(`<ram:ID schemeID="VA">%s</ram:ID>`, xmlEsc(cfg.Customer.VatID))
		closeTag("ram:SpecifiedTaxRegistration")
	}
	closeTag("ram:BuyerTradeParty")
	closeTag("ram:ApplicableHeaderTradeAgreement")

	// Delivery: when an item has no date of its own, its time of supply
	// is the invoice date (BT-72). When every item is dated, the invoice
	// period (BG-14, below) carries the time of supply instead.
	if allDated {
		w("<ram:ApplicableHeaderTradeDelivery/>")
	} else {
		open("ram:ApplicableHeaderTradeDelivery")
		open("ram:ActualDeliverySupplyChainEvent")
		open("ram:OccurrenceDateTime")
		w(`<udt:DateTimeString format="102">%s</udt:DateTimeString>`, issueDate)
		closeTag("ram:OccurrenceDateTime")
		closeTag("ram:ActualDeliverySupplyChainEvent")
		closeTag("ram:ApplicableHeaderTradeDelivery")
	}

	// Settlement
	open("ram:ApplicableHeaderTradeSettlement")
	w("<ram:InvoiceCurrencyCode>%s</ram:InvoiceCurrencyCode>", xmlEsc(currency))

	// Payment means (SEPA)
	if cfg.Company.Bank.IBAN != "" {
		open("ram:SpecifiedTradeSettlementPaymentMeans")
		w("<ram:TypeCode>58</ram:TypeCode>")
		open("ram:PayeePartyCreditorFinancialAccount")
		w("<ram:IBANID>%s</ram:IBANID>", xmlEsc(compact(cfg.Company.Bank.IBAN)))
		closeTag("ram:PayeePartyCreditorFinancialAccount")
		// No BIC (BT-86): the BASIC profile schema has no element for it.
		closeTag("ram:SpecifiedTradeSettlementPaymentMeans")
	}

	// Tax breakdown
	open("ram:ApplicableTradeTax")
	w("<ram:CalculatedAmount>%s</ram:CalculatedAmount>", fmtAmount(taxAmount))
	w("<ram:TypeCode>VAT</ram:TypeCode>")
	if catCode != "S" {
		reason := "VAT exempt pursuant to § 19 UStG (small business exemption)."
		if catCode == "AE" {
			reason = "Reverse charge"
		}
		if cfg.Notice != "" {
			reason = cfg.Notice
		}
		w("<ram:ExemptionReason>%s</ram:ExemptionReason>", xmlEsc(reason))
	}
	w("<ram:BasisAmount>%s</ram:BasisAmount>", fmtAmount(taxBasis))
	w("<ram:CategoryCode>%s</ram:CategoryCode>", catCode)
	w("<ram:RateApplicablePercent>%s</ram:RateApplicablePercent>", fmtAmount(vatRate))
	closeTag("ram:ApplicableTradeTax")

	// BG-14: the invoice period spanning every item's date of service, in
	// schema order after the VAT breakdown.
	if allDated {
		open("ram:BillingSpecifiedPeriod")
		open("ram:StartDateTime")
		w(`<udt:DateTimeString format="102">%s</udt:DateTimeString>`, periodStart)
		closeTag("ram:StartDateTime")
		open("ram:EndDateTime")
		w(`<udt:DateTimeString format="102">%s</udt:DateTimeString>`, periodEnd)
		closeTag("ram:EndDateTime")
		closeTag("ram:BillingSpecifiedPeriod")
	}

	// Payment terms (BT-20) and due date (BT-9). EN 16931 BR-CO-25 requires
	// at least one of them when an amount is due.
	payTerms := strings.Join(strings.Fields(cfg.PayTerms), " ")
	if grandTotal > 0 && dueDate == "" && payTerms == "" {
		return nil, fmt.Errorf("invoice.due_date or payment_terms is required for an e-invoice with an amount due (EN 16931 BR-CO-25)")
	}
	if dueDate != "" || payTerms != "" {
		open("ram:SpecifiedTradePaymentTerms")
		if payTerms != "" {
			w("<ram:Description>%s</ram:Description>", xmlEsc(payTerms))
		}
		if dueDate != "" {
			open("ram:DueDateDateTime")
			w(`<udt:DateTimeString format="102">%s</udt:DateTimeString>`, dueDate)
			closeTag("ram:DueDateDateTime")
		}
		closeTag("ram:SpecifiedTradePaymentTerms")
	}

	// Monetary totals
	open("ram:SpecifiedTradeSettlementHeaderMonetarySummation")
	w("<ram:LineTotalAmount>%s</ram:LineTotalAmount>", fmtAmount(lineTotal))
	w("<ram:TaxBasisTotalAmount>%s</ram:TaxBasisTotalAmount>", fmtAmount(taxBasis))
	w(`<ram:TaxTotalAmount currencyID="%s">%s</ram:TaxTotalAmount>`, xmlEsc(currency), fmtAmount(taxAmount))
	w("<ram:GrandTotalAmount>%s</ram:GrandTotalAmount>", fmtAmount(grandTotal))
	w("<ram:DuePayableAmount>%s</ram:DuePayableAmount>", fmtAmount(grandTotal))
	closeTag("ram:SpecifiedTradeSettlementHeaderMonetarySummation")

	closeTag("ram:ApplicableHeaderTradeSettlement")
	closeTag("rsm:SupplyChainTradeTransaction")

	ind = 0
	w("</rsm:CrossIndustryInvoice>")

	return b.Bytes(), nil
}
