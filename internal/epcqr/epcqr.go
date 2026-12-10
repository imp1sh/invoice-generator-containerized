// Package epcqr builds the EPC QR code of an invoice, the "GiroCode"
// (EPC069-12): a QR code that a banking app scans to fill in a SEPA
// credit transfer — the creditor's IBAN, the amount and the invoice
// number — so that the customer does not have to type them.
package epcqr

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
)

// The limits of EPC069-12.
const (
	maxName       = 70  // characters of the beneficiary's name
	maxRemittance = 140 // characters of the unstructured remittance text
	maxPayload    = 331 // bytes: what a QR code of version 13 holds at level M
	maxAmount     = 999999999.99
)

// bicPattern is a BIC: bank, country, location and an optional branch.
var bicPattern = regexp.MustCompile(`^[A-Z]{6}[A-Z0-9]{2}([A-Z0-9]{3})?$`)

// Transfer is what a banking app needs to fill in a SEPA credit transfer.
type Transfer struct {
	// BIC of the beneficiary's bank; optional since version 002.
	BIC string
	// Name of the beneficiary: the account holder.
	Name string
	IBAN string
	// Amount in EUR.
	Amount float64
	// Remittance is the unstructured text for the payer's statement.
	Remittance string
}

// Payload renders the transfer as the text of the QR code: service tag
// BCD, version 002 (the BIC is optional), UTF-8, SEPA credit transfer,
// then the fields one per line. Optional fields that follow the last one
// in use are left out, as the specification allows.
func (t Transfer) Payload() (string, error) {
	iban, err := NormalizeIBAN(t.IBAN)
	if err != nil {
		return "", err
	}
	bic := strings.ToUpper(strings.Join(strings.Fields(t.BIC), ""))
	if bic != "" && !bicPattern.MatchString(bic) {
		return "", fmt.Errorf("%q is not a BIC (8 or 11 letters and digits)", t.BIC)
	}
	name := oneLine(t.Name, maxName)
	if name == "" {
		return "", errors.New("there is no account holder: set company.bank.account_holder or company.name")
	}
	if !(t.Amount >= 0.01 && t.Amount <= maxAmount) { // written so that NaN fails too
		return "", fmt.Errorf("an amount of %.2f EUR is outside what an EPC QR code carries (0.01 to 999999999.99)", t.Amount)
	}
	remittance := oneLine(t.Remittance, maxRemittance)

	for {
		payload := strings.Join([]string{
			"BCD", "002", "1", "SCT",
			bic, name, iban,
			"EUR" + strconv.FormatFloat(t.Amount, 'f', 2, 64),
			"",         // purpose
			"",         // structured remittance
			remittance, // unstructured remittance
		}, "\n")
		if len(payload) <= maxPayload {
			return payload, nil
		}
		// Too long for a code a phone reads well: cut the name, which the
		// bank knows from the IBAN anyway; the invoice number in the
		// remittance text is the part that must survive.
		runes := []rune(name)
		if len(runes) <= 1 {
			return "", fmt.Errorf("the payload is %d bytes, more than the %d an EPC QR code carries", len(payload), maxPayload)
		}
		name = strings.TrimSpace(string(runes[:len(runes)-1]))
	}
}

// oneLine makes s fit one line of the payload: control characters such as
// line breaks become spaces, runs of white space shrink to one space, and
// the text is cut to max characters.
func oneLine(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if runes := []rune(s); len(runes) > max {
		s = strings.TrimSpace(string(runes[:max]))
	}
	return s
}

// NormalizeIBAN returns the IBAN without spaces and in capitals, or an
// error when it is not one: the shape (two letters, two check digits, up
// to 30 letters and digits) and the ISO 7064 mod 97-10 check digits are
// verified, so a typo in the configuration cannot end up in a code that a
// customer's bank would pay.
func NormalizeIBAN(s string) (string, error) {
	iban := strings.ToUpper(strings.Join(strings.Fields(s), ""))
	bad := func(why string) (string, error) { return "", fmt.Errorf("%q is not an IBAN (%s)", s, why) }
	if len(iban) < 15 || len(iban) > 34 {
		return bad("it has 15 to 34 characters")
	}
	for i := 0; i < len(iban); i++ {
		c := iban[i]
		letter, digit := c >= 'A' && c <= 'Z', c >= '0' && c <= '9'
		switch {
		case i < 2 && !letter:
			return bad("it starts with a country code")
		case i >= 2 && i < 4 && !digit:
			return bad("the country code is followed by two check digits")
		case !letter && !digit:
			return bad("it has letters and digits only")
		}
	}
	// Move the first four characters to the end, read letters as 10 to 35
	// and take the number modulo 97: a valid IBAN leaves 1.
	remainder := 0
	for _, c := range []byte(iban[4:] + iban[:4]) {
		if c >= 'A' {
			remainder = (remainder*100 + int(c-'A') + 10) % 97
		} else {
			remainder = (remainder*10 + int(c-'0')) % 97
		}
	}
	if remainder != 1 {
		return bad("its check digits do not match")
	}
	return iban, nil
}

// ForInvoice returns the EPC QR code of a document, or nil. Most of the
// time nil is the right answer and nothing needs saying: an offer is not
// paid, epc_qr: false opts out, a document marked PAID owes nothing, the
// code can only transfer EUR, and an invoice with nothing to pay has no
// transfer. When the bank data is the reason (no IBAN, or one that is not
// valid), note says so, for the operator who expected a code.
func ForInvoice(cfg *config.Config, docType config.DocType, loc *locale.Locale) (code *Code, note string) {
	if docType != config.DocInvoice || !cfg.WantsEPCQR() {
		return nil, ""
	}
	if strings.EqualFold(strings.TrimSpace(cfg.Invoice.Status), "PAID") {
		return nil, ""
	}
	if currency := strings.ToUpper(strings.TrimSpace(cfg.Currency)); currency != "" && currency != "EUR" {
		return nil, ""
	}
	net := config.CalcNet(cfg.Items)
	gross := config.RoundCents(net + config.CalcTax(net, cfg.VAT))
	if gross <= 0 {
		return nil, ""
	}

	bank := cfg.Company.Bank
	if strings.TrimSpace(bank.IBAN) == "" {
		return nil, "company.bank.iban is not set"
	}
	holder := bank.Holder
	if strings.TrimSpace(holder) == "" {
		holder = cfg.Company.Name
	}
	transfer := Transfer{
		BIC:        bank.BIC,
		Name:       holder,
		IBAN:       bank.IBAN,
		Amount:     gross,
		Remittance: strings.TrimSpace(loc.Labels.InvoiceTitle + " " + string(cfg.Invoice.Number)),
	}
	payload, err := transfer.Payload()
	if err != nil {
		return nil, err.Error()
	}
	code, err = New(payload)
	if err != nil {
		return nil, err.Error()
	}
	return code, ""
}
