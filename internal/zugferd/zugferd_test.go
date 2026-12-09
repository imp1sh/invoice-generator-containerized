package zugferd

import (
	"encoding/xml"
	"regexp"
	"strings"
	"testing"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
)

func sampleConfig() *config.Config {
	return &config.Config{
		Currency: "EUR",
		Company: config.Company{
			Name:    "Test GmbH",
			Address: "Main St 1",
			ZIP:     "12345",
			City:    "Berlin",
			Country: "DE",
			Email:   "info@test.de",
			VatID:   "DE123456789",
			Bank:    config.BankInfo{IBAN: "DE89370400440532013000", BIC: "COBADEFFXXX"},
		},
		Customer: config.Customer{
			Name:    "Client GmbH",
			Address: "Client Rd 42",
			ZIP:     "54321",
			City:    "Munich",
			Country: "DE",
			VatID:   "DE987654321",
		},
		Invoice: config.InvInfo{
			Number:  "2026-001",
			Date:    "01.03.2026",
			DueDate: "15.03.2026",
		},
		Items: []config.Item{
			{Description: "Consulting", Quantity: 10, Unit: "hours", Price: 85.00},
		},
		VAT: config.VATConfig{Liable: true, Rate: 19.0},
	}
}

func TestGenerateCIIWellFormedXML(t *testing.T) {
	xmlBytes, err := GenerateCII(sampleConfig())
	if err != nil {
		t.Fatalf("GenerateCII failed: %v", err)
	}

	// Well-formedness check: walk every token; any syntax error surfaces here.
	dec := xml.NewDecoder(strings.NewReader(string(xmlBytes)))
	for {
		_, err := dec.Token()
		if err != nil {
			if err.Error() == "EOF" {
				break
			}
			t.Fatalf("generated XML is not well-formed: %v", err)
		}
	}
}

func TestGenerateCIIContainsCoreFields(t *testing.T) {
	xmlBytes, err := GenerateCII(sampleConfig())
	if err != nil {
		t.Fatalf("GenerateCII failed: %v", err)
	}
	out := string(xmlBytes)

	for _, want := range []string{
		"<?xml version=\"1.0\" encoding=\"UTF-8\"?>",
		"urn:factur-x.eu:1p0:basic",
		"<ram:ID>2026-001</ram:ID>",
		"<ram:Name>Test GmbH</ram:Name>",
		"<ram:Name>Client GmbH</ram:Name>",
		"<ram:IBANID>DE89370400440532013000</ram:IBANID>",
		"<ram:GrandTotalAmount>1011.50</ram:GrandTotalAmount>", // 850 net + 19% VAT
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated CII XML missing expected fragment: %q", want)
		}
	}
}

func TestGenerateCIIVatExemption(t *testing.T) {
	cfg := sampleConfig()
	cfg.VAT = config.VATConfig{Liable: false}
	cfg.Notice = "Small business exemption §19 UStG"

	xmlBytes, err := GenerateCII(cfg)
	if err != nil {
		t.Fatalf("GenerateCII failed: %v", err)
	}
	out := string(xmlBytes)
	if !strings.Contains(out, "<ram:CategoryCode>E</ram:CategoryCode>") {
		t.Error("expected exemption category code 'E' when not VAT liable")
	}
	if !strings.Contains(out, "Small business exemption") {
		t.Error("expected custom notice to be used as exemption reason")
	}
	if !strings.Contains(out, "<ram:CalculatedAmount>0.00</ram:CalculatedAmount>") {
		t.Error("expected zero tax amount when VAT exempt")
	}
}

func TestGenerateCIIEscapesXML(t *testing.T) {
	cfg := sampleConfig()
	cfg.Company.Name = `A & B <GmbH>`
	xmlBytes, err := GenerateCII(cfg)
	if err != nil {
		t.Fatalf("GenerateCII failed: %v", err)
	}
	out := string(xmlBytes)
	if strings.Contains(out, "<GmbH>") {
		t.Error("company name with XML special characters was not escaped")
	}
	if !strings.Contains(out, "&amp;") {
		t.Error("expected '&' to be escaped as '&amp;'")
	}
}

func TestMapUnitCode(t *testing.T) {
	cases := map[string]string{
		"Stunde(n)": "HUR",
		"hours":     "HUR",
		"hour(s)":   "HUR",
		"Stück":     "C62",
		"kg":        "KGM",
		"unknown-x": "C62", // default fallback
		"":          "C62",
	}
	for in, want := range cases {
		if got := mapUnitCode(in); got != want {
			t.Errorf("mapUnitCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestConvertDate(t *testing.T) {
	cases := []struct{ lang, in, want string }{
		{"de", "01.03.2026", "20260301"},
		{"de", "2026-03-01", "20260301"},
		{"en", "03/01/2026", "20260301"},
		{"fr", "05/03/2026", "20260305"}, // day first in fr, not US month first
		{"nl", "15-03-2026", "20260315"}, // nl's own format was passed through raw
	}
	for _, c := range cases {
		got, err := convertDate(locale.Get(c.lang), "date", c.in)
		if err != nil || got != c.want {
			t.Errorf("convertDate(%s, %q) = %q, %v; want %q", c.lang, c.in, got, err, c.want)
		}
	}
	// Unparseable input is an error: it must never reach a format="102" field.
	if _, err := convertDate(locale.Get("de"), "date", "garbage & more"); err == nil {
		t.Error("expected error for unparseable date")
	}
}

func TestGenerateCIIRejectsMissingNumberAndDate(t *testing.T) {
	cfg := sampleConfig()
	cfg.Invoice.Number = ""
	if _, err := GenerateCII(cfg); err == nil {
		t.Error("expected error for missing invoice number")
	}
	cfg = sampleConfig()
	cfg.Invoice.Date = ""
	if _, err := GenerateCII(cfg); err == nil {
		t.Error("expected error for missing invoice date")
	}
}

func TestFmtAmountAndQuantity(t *testing.T) {
	if got := fmtAmount(85); got != "85.00" {
		t.Errorf("fmtAmount(85) = %q, want %q", got, "85.00")
	}
	if got := fmtAmount(85.005); got != "85.01" {
		t.Errorf("fmtAmount(85.005) rounding = %q, want %q", got, "85.01")
	}
	if got := fmtQuantity(10); got != "10" {
		t.Errorf("fmtQuantity(10) = %q, want %q", got, "10")
	}
	if got := fmtQuantity(1.5); got != "1.5000" {
		t.Errorf("fmtQuantity(1.5) = %q, want %q", got, "1.5000")
	}
}

func TestGenerateCIIPaymentTermsWithoutDueDate(t *testing.T) {
	cfg := sampleConfig()
	cfg.Invoice.DueDate = ""
	cfg.PayTerms = "Payable within 14 days\nnet."
	xmlBytes, err := GenerateCII(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(xmlBytes), "<ram:Description>Payable within 14 days net.</ram:Description>") {
		t.Error("payment terms (BT-20) must be emitted when there is no due date (BR-CO-25)")
	}
}

func TestGenerateCIIRejectsLiableWithoutRate(t *testing.T) {
	cfg := sampleConfig()
	cfg.VAT = config.VATConfig{Liable: true, Rate: 0}
	if _, err := GenerateCII(cfg); err == nil {
		t.Error("expected error for liable VAT with rate 0 (BR-S-05)")
	}
}

func TestGenerateCIIMatchesBASICAndCodeLists(t *testing.T) {
	cfg := sampleConfig()
	cfg.Currency = " eur"
	cfg.Company.Country = "de"
	cfg.Customer.Country = "at "
	cfg.Company.Bank.IBAN = "DE89 3704 0044 0532 0130 00"
	cfg.Items = []config.Item{{Description: "Power", Quantity: 1000, Unit: "Std.", Price: 0.125}}
	out, err := GenerateCII(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{
		"<ram:InvoiceCurrencyCode>EUR<", `currencyID="EUR"`,
		"<ram:CountryID>DE<", "<ram:CountryID>AT<",
		"<ram:IBANID>DE89370400440532013000<",
		// price x quantity must give the line total: 0.125 x 1000 = 125.00
		"<ram:ChargeAmount>0.125<", "<ram:LineTotalAmount>125.00<",
		`unitCode="HUR"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("XML lacks %s", want)
		}
	}
	// The BASIC schema has no element for the BIC (BT-86).
	if strings.Contains(s, "BICID") {
		t.Error("BASIC XML must not contain a BIC")
	}
}

func TestGenerateCIIRejectsInvalidEInvoices(t *testing.T) {
	cases := map[string]func(*config.Config){
		"BR-CO-26": func(c *config.Config) { c.Company.VatID = ""; c.Company.TaxNumber = "" },
		"BR-27":    func(c *config.Config) { c.Items[0].Price = -20 },
		"BR-CO-25": func(c *config.Config) { c.Invoice.DueDate = ""; c.PayTerms = "" },
		// A missing country is never filled in with DE (B15).
		"BR-9":  func(c *config.Config) { c.Company.Country = "" },
		"BR-11": func(c *config.Config) { c.Customer.Country = "  " },
	}
	for rule, mutate := range cases {
		cfg := sampleConfig()
		mutate(cfg)
		if _, err := GenerateCII(cfg); err == nil || !strings.Contains(err.Error(), rule) {
			t.Errorf("%s: got %v, want an error naming the rule", rule, err)
		}
	}
}

// BR-CO-26 is satisfied by either seller tax identifier: a small business
// without a USt-IdNr (§19 UStG) invoices with its Steuernummer in BT-32.
func TestGenerateCIITaxNumberOnlySeller(t *testing.T) {
	cfg := sampleConfig()
	cfg.Company.VatID = ""
	cfg.Company.TaxNumber = "12/345/67890"
	out, err := GenerateCII(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if !strings.Contains(s, `<ram:ID schemeID="FC">12/345/67890</ram:ID>`) {
		t.Error("seller tax number (BT-32) missing from the XML")
	}
	// BT-29: the schematron's BR-CO-26 needs the seller identification
	// for a business without a USt-IdNr — the tax number, as plain ram:ID.
	if !strings.Contains(s, "<ram:ID>12/345/67890</ram:ID>") {
		t.Error("seller identifier (BT-29) missing from the XML")
	}
	if strings.Contains(s, "DE123456789") {
		t.Error("the seller's emptied VAT ID must not appear in the XML")
	}
	if strings.Contains(s, "></") {
		t.Error("empty XML elements present")
	}
}

// A customer without a postal address must not produce empty XML
// elements (PEPPOL-EN16931-R008): the address block is reduced to the
// parts that carry data.
func TestGenerateCIIOmitsEmptyAddressElements(t *testing.T) {
	cfg := sampleConfig()
	cfg.Customer.Address = ""
	cfg.Customer.ZIP = ""
	cfg.Customer.City = ""
	out, err := GenerateCII(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	if strings.Contains(s, "></") {
		t.Error("empty XML elements present")
	}
	for _, empty := range []string{
		"<ram:PostcodeCode></ram:PostcodeCode>",
		"<ram:LineOne></ram:LineOne>",
		"<ram:CityName></ram:CityName>",
	} {
		if strings.Contains(s, empty) {
			t.Errorf("empty buyer address element %s written", empty)
		}
	}
	if !strings.Contains(s, "<ram:CountryID>DE<") {
		t.Error("buyer country is missing")
	}
}

func TestGenerateCIIReverseCharge(t *testing.T) {
	cfg := sampleConfig()
	cfg.VAT.ReverseCharge = true
	cfg.Customer.Country = "IE"
	cfg.Customer.VatID = "IE9825613N"
	out, err := GenerateCII(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for _, want := range []string{
		"<ram:CategoryCode>AE<", "<ram:ExemptionReason>Reverse charge<",
		"<ram:TaxTotalAmount currencyID=\"EUR\">0.00<", "<ram:GrandTotalAmount>850.00<",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("XML lacks %s", want)
		}
	}
	if strings.Contains(s, "<ram:CategoryCode>S<") {
		t.Error("reverse charge XML still has standard-rated lines")
	}
	cfg.Customer.VatID = ""
	if _, err := GenerateCII(cfg); err == nil || !strings.Contains(err.Error(), "BR-AE-02") {
		t.Errorf("missing customer VAT ID: got %v", err)
	}
}

// The notes go into the e-invoice as BT-22, in schema order after the
// issue date — e.g. the offer an invoice is based on.
func TestGenerateCIIIncludesNotes(t *testing.T) {
	cfg := sampleConfig()
	cfg.Notes = "Gemäß Angebot off-2026-001 vom 01.12.2026. <thanks>"
	xmlBytes, err := GenerateCII(cfg)
	if err != nil {
		t.Fatal(err)
	}
	out := string(xmlBytes)
	note := "<ram:IncludedNote>"
	if !strings.Contains(out, "<ram:Content>Gemäß Angebot off-2026-001 vom 01.12.2026. &lt;thanks&gt;</ram:Content>") {
		t.Errorf("the note is missing or unescaped:\n%s", out)
	}
	if strings.Index(out, "</ram:IssueDateTime>") > strings.Index(out, note) || strings.Index(out, note) > strings.Index(out, "</rsm:ExchangedDocument>") {
		t.Error("IncludedNote must follow IssueDateTime inside ExchangedDocument")
	}
	cfg.Notes = "  "
	if xmlBytes, _ = GenerateCII(cfg); strings.Contains(string(xmlBytes), note) {
		t.Error("no empty note element")
	}
}

// Each dated item carries its date of service as BG-26. When every item
// is dated, the invoice period BG-14 spans them and the header has no
// delivery date; otherwise the invoice date stays the delivery date
// (BT-72) for the undated items.
func TestGenerateCIIServiceDates(t *testing.T) {
	flat := func(xml []byte) string { return regexp.MustCompile(`>\s+<`).ReplaceAllString(string(xml), "><") }
	cfg := sampleConfig()
	cfg.Items = []config.Item{
		{Description: "Consulting", Quantity: 2, Unit: "h", Price: 85, Date: "2026-03-01"},
		{Description: "Travel", Quantity: 1, Price: 20},
	}
	xmlBytes, err := GenerateCII(cfg)
	if err != nil {
		t.Fatal(err)
	}
	out := flat(xmlBytes)
	line := `</ram:ApplicableTradeTax><ram:BillingSpecifiedPeriod><ram:StartDateTime><udt:DateTimeString format="102">20260301</udt:DateTimeString></ram:StartDateTime><ram:EndDateTime><udt:DateTimeString format="102">20260301</udt:DateTimeString></ram:EndDateTime></ram:BillingSpecifiedPeriod><ram:SpecifiedTradeSettlementLineMonetarySummation>`
	if !strings.Contains(out, line) || strings.Count(out, "<ram:BillingSpecifiedPeriod>") != 1 {
		t.Errorf("one line period, in schema order, expected:\n%s", out)
	}
	if !strings.Contains(out, "<ram:ActualDeliverySupplyChainEvent>") {
		t.Error("an undated item keeps the invoice date as the delivery date")
	}

	cfg.Items[1].From, cfg.Items[1].To = "2026-02-01", "2026-02-28"
	xmlBytes, err = GenerateCII(cfg)
	if err != nil {
		t.Fatal(err)
	}
	out = flat(xmlBytes)
	if strings.Contains(out, "<ram:ActualDeliverySupplyChainEvent>") || !strings.Contains(out, "<ram:ApplicableHeaderTradeDelivery/>") {
		t.Error("with every item dated, the header has no delivery date")
	}
	if strings.Count(out, "<ram:BillingSpecifiedPeriod>") != 3 {
		t.Errorf("two line periods and the invoice period expected:\n%s", out)
	}
	header := `</ram:ApplicableTradeTax><ram:BillingSpecifiedPeriod><ram:StartDateTime><udt:DateTimeString format="102">20260201</udt:DateTimeString></ram:StartDateTime><ram:EndDateTime><udt:DateTimeString format="102">20260301</udt:DateTimeString></ram:EndDateTime></ram:BillingSpecifiedPeriod><ram:SpecifiedTradePaymentTerms>`
	if !strings.Contains(out, header) {
		t.Errorf("the invoice period must span 2026-02-01 to 2026-03-01 between the VAT breakdown and the payment terms:\n%s", out)
	}
}
