package epcqr

import (
	"crypto/sha256"
	"encoding/hex"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
)

// The layout of EPC069-12: service tag, version, character set, SEPA
// credit transfer, BIC, name, IBAN, amount, purpose, structured reference,
// unstructured remittance. The example is the usual one for the format
// (a donation), without a purpose code.
func TestPayloadFollowsTheSpecification(t *testing.T) {
	got, err := Transfer{
		BIC: "BHBLDEHHXXX", Name: "Wikimedia Foerdergesellschaft", IBAN: "DE33100205000001194700",
		Amount: 123.45, Remittance: "Ihre Spende fuer Wikipedia",
	}.Payload()
	if err != nil {
		t.Fatal(err)
	}
	want := "BCD\n002\n1\nSCT\nBHBLDEHHXXX\nWikimedia Foerdergesellschaft\nDE33100205000001194700\nEUR123.45\n\n\nIhre Spende fuer Wikipedia"
	if got != want {
		t.Errorf("payload:\n%q\nwant:\n%q", got, want)
	}
	if lines := strings.Split(got, "\n"); len(lines) != 11 {
		t.Errorf("%d lines, want 11", len(lines))
	}
}

func TestNormalizeIBAN(t *testing.T) {
	valid := map[string]string{
		"DE89 3704 0044 0532 0130 00":   "DE89370400440532013000",
		"de89370400440532013000":        "DE89370400440532013000",
		" GB82 WEST 1234 5698 7654 32 ": "GB82WEST12345698765432",
		"NL91ABNA0417164300":            "NL91ABNA0417164300",
		"FR1420041010050500013M02606":   "FR1420041010050500013M02606",
		"CH9300762011623852957":         "CH9300762011623852957",
		"AT611904300234573201":          "AT611904300234573201",
	}
	for in, want := range valid {
		if got, err := NormalizeIBAN(in); err != nil || got != want {
			t.Errorf("NormalizeIBAN(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	invalid := map[string]string{
		"":                            "15 to 34",
		"DE89 3704 0044 0532 0130 01": "check digits",       // the last digit is wrong
		"DE88 3704 0044 0532 0130 00": "check digits",       // so is a check digit
		"DE8937040044053201300":       "check digits",       // a digit is missing
		"89DE370400440532013000":      "country code",       // digits first
		"DEAB370400440532013000":      "two check digits",   // letters instead of the check digits
		"DE89-3704-0044-0532-0130-00": "letters and digits", // a punctuation mark
		"DE89370400440532013000" + strings.Repeat("0", 13): "15 to 34", // 35 characters
	}
	for in, why := range invalid {
		if got, err := NormalizeIBAN(in); err == nil || !strings.Contains(err.Error(), why) {
			t.Errorf("NormalizeIBAN(%q) = %q, %v; want an error about %q", in, got, err, why)
		}
	}
}

func TestPayloadFields(t *testing.T) {
	base := Transfer{Name: "Test GmbH", IBAN: "DE89 3704 0044 0532 0130 00", Amount: 1190, Remittance: "Rechnung inv-2026-001"}
	payload := func(mutate func(*Transfer)) (string, error) {
		tr := base
		mutate(&tr)
		return tr.Payload()
	}
	field := func(p string, n int) string { return strings.Split(p, "\n")[n] }
	const (
		bicLine, nameLine, ibanLine, amountLine, remittanceLine = 4, 5, 6, 7, 10
	)

	t.Run("the BIC is optional and normalized", func(t *testing.T) {
		p, err := payload(func(*Transfer) {})
		if err != nil || field(p, bicLine) != "" {
			t.Fatalf("no BIC: %q, %v", p, err)
		}
		p, err = payload(func(tr *Transfer) { tr.BIC = "coba de ff xxx" })
		if err != nil || field(p, bicLine) != "COBADEFFXXX" {
			t.Errorf("BIC = %q, %v", field(p, bicLine), err)
		}
		p, err = payload(func(tr *Transfer) { tr.BIC = "COBADEFF" })
		if err != nil || field(p, bicLine) != "COBADEFF" {
			t.Errorf("an 8-character BIC = %q, %v", field(p, bicLine), err)
		}
		for _, bad := range []string{"COBA", "COBADEFFXX", "COBADEFFXXXX", "1OBADEFFXXX", "COBA-EFFXXX"} {
			if _, err := payload(func(tr *Transfer) { tr.BIC = bad }); err == nil {
				t.Errorf("BIC %q must be refused", bad)
			}
		}
	})

	t.Run("the IBAN has no spaces", func(t *testing.T) {
		p, _ := payload(func(*Transfer) {})
		if field(p, ibanLine) != "DE89370400440532013000" {
			t.Errorf("IBAN = %q", field(p, ibanLine))
		}
	})

	t.Run("the amount has a dot and two decimals", func(t *testing.T) {
		for amount, want := range map[float64]string{1190: "EUR1190.00", 0.01: "EUR0.01", 12.3: "EUR12.30", 999999999.99: "EUR999999999.99", 1234567.5: "EUR1234567.50"} {
			p, err := payload(func(tr *Transfer) { tr.Amount = amount })
			if err != nil || field(p, amountLine) != want {
				t.Errorf("amount %v = %q, %v; want %q", amount, field(p, amountLine), err, want)
			}
		}
		for _, amount := range []float64{0, -5, 0.004, 1000000000, math.NaN(), math.Inf(1)} {
			if _, err := payload(func(tr *Transfer) { tr.Amount = amount }); err == nil {
				t.Errorf("an amount of %v must be refused", amount)
			}
		}
	})

	t.Run("name and remittance are one line and cut to their limits", func(t *testing.T) {
		p, err := payload(func(tr *Transfer) {
			tr.Name = "  Test\r\nGmbH\t& Co. \n"
			tr.Remittance = "Rechnung\n2026-001"
		})
		if err != nil || field(p, nameLine) != "Test GmbH & Co." || field(p, remittanceLine) != "Rechnung 2026-001" {
			t.Errorf("name %q, remittance %q, %v", field(p, nameLine), field(p, remittanceLine), err)
		}
		p, err = payload(func(tr *Transfer) {
			tr.Name = strings.Repeat("N", 100)
			tr.Remittance = strings.Repeat("R", 200)
		})
		if err != nil || utf8.RuneCountInString(field(p, nameLine)) != 70 || utf8.RuneCountInString(field(p, remittanceLine)) != 140 {
			t.Errorf("lengths %d and %d, %v", utf8.RuneCountInString(field(p, nameLine)), utf8.RuneCountInString(field(p, remittanceLine)), err)
		}
		if _, err := payload(func(tr *Transfer) { tr.Name = " \n " }); err == nil {
			t.Error("a name of white space must be refused")
		}
	})

	t.Run("umlauts stay (UTF-8, character set 1)", func(t *testing.T) {
		p, err := payload(func(tr *Transfer) { tr.Name = "Müller & Söhne"; tr.Remittance = "Rechnung für Größe" })
		if err != nil || field(p, nameLine) != "Müller & Söhne" || field(p, remittanceLine) != "Rechnung für Größe" || field(p, 2) != "1" {
			t.Errorf("%q, %v", p, err)
		}
	})

	t.Run("a payload never exceeds 331 bytes: the name gives way, the invoice number stays", func(t *testing.T) {
		p, err := payload(func(tr *Transfer) {
			tr.Name = strings.Repeat("ÄÖÜß", 20) // 70 characters, two bytes each
			tr.BIC = "COBADEFFXXX"
			tr.Remittance = strings.Repeat("ä", 80) + " 7" // 162 bytes: the whole payload is 365
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(p) > maxPayload {
			t.Errorf("%d bytes", len(p))
		}
		if !strings.HasSuffix(p, " 7") {
			t.Errorf("the end of the remittance text was cut: %q", field(p, remittanceLine))
		}
		if name := field(p, nameLine); name == "" || utf8.RuneCountInString(name) >= 70 {
			t.Errorf("the name should have been shortened, not dropped: %q", name)
		}
		if !utf8.ValidString(p) {
			t.Error("the payload is not valid UTF-8 after cutting")
		}
	})

	t.Run("a remittance text that alone fills the code is refused, not cut", func(t *testing.T) {
		// 140 two-byte characters: no amount of shortening the name helps.
		_, err := payload(func(tr *Transfer) { tr.Remittance = strings.Repeat("ä", 140) })
		if err == nil || !strings.Contains(err.Error(), "331") {
			t.Errorf("error = %v, want one about the 331 bytes", err)
		}
	})
}

func TestCodeIsAValidQRMatrix(t *testing.T) {
	payload, err := Transfer{BIC: "COBADEFFXXX", Name: "Example Software GmbH", IBAN: "DE89370400440532013000", Amount: 1190, Remittance: "Rechnung inv-2026-001"}.Payload()
	if err != nil {
		t.Fatal(err)
	}
	code, err := New(payload)
	if err != nil {
		t.Fatal(err)
	}
	if code.Payload != payload {
		t.Error("the code lost its payload")
	}
	// Versions 1 to 13 are 21 to 69 modules wide: 17 + 4 per version.
	if code.Size < 21 || code.Size > 69 || (code.Size-17)%4 != 0 {
		t.Fatalf("size %d is not a QR version", code.Size)
	}
	// The three finder patterns: a dark 7x7 ring around a dark 3x3 square,
	// in the top left, top right and bottom left corners.
	finder := func(ox, oy int) {
		t.Helper()
		for i := 0; i < 7; i++ {
			for j := 0; j < 7; j++ {
				ring := i == 0 || i == 6 || j == 0 || j == 6
				core := i >= 2 && i <= 4 && j >= 2 && j <= 4
				if code.Dark(ox+i, oy+j) != (ring || core) {
					t.Fatalf("finder pattern at %d,%d is wrong at %d,%d", ox, oy, i, j)
				}
			}
		}
	}
	finder(0, 0)
	finder(code.Size-7, 0)
	finder(0, code.Size-7)
	if code.Dark(-1, 0) || code.Dark(0, code.Size) {
		t.Error("modules outside the code must be light")
	}
}

func TestRunsCoverEveryDarkModuleOnce(t *testing.T) {
	code, err := New("BCD\n002\n1\nSCT\n\nTest\nDE89370400440532013000\nEUR1.00\n\n\nx")
	if err != nil {
		t.Fatal(err)
	}
	covered := make([]int, code.Size*code.Size)
	runs := 0
	code.Runs(func(x, y, n int) {
		runs++
		if n < 1 || x+n > code.Size {
			t.Fatalf("run %d,%d length %d leaves the code", x, y, n)
		}
		if x > 0 && code.Dark(x-1, y) || code.Dark(x+n, y) {
			t.Errorf("run %d,%d length %d could be longer", x, y, n)
		}
		for i := 0; i < n; i++ {
			covered[y*code.Size+x+i]++
		}
	})
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if want := map[bool]int{true: 1, false: 0}[code.Dark(x, y)]; covered[y*code.Size+x] != want {
				t.Fatalf("module %d,%d is covered %d times, want %d", x, y, covered[y*code.Size+x], want)
			}
		}
	}
	svg := code.SVG("30mm")
	side := strconv.Itoa(code.Size + 2*QuietZone)
	if !strings.HasPrefix(svg, `<svg `) || !strings.HasSuffix(svg, `</svg>`) ||
		!strings.Contains(svg, `viewBox="0 0 `+side+" "+side+`"`) {
		t.Errorf("the SVG is malformed: %.160s", svg)
	}
	if !strings.Contains(svg, `width="30mm" height="30mm"`) {
		t.Errorf("the SVG has no size of its own: %.200s", svg)
	}
	if got := strings.Count(svg, "M"); got != runs {
		t.Errorf("the SVG path has %d runs, the code %d", got, runs)
	}
	if strings.ContainsAny(svg, "\n\r") {
		t.Error("the SVG must be one line")
	}
}

// A mirrored or transposed matrix is a valid-looking code that scans as
// nothing, and every test above would agree with it, since they all read
// the same matrix. So this one is pinned: the payload below, as rendered
// into the PDFs of both renderers, was decoded with ZXing and with zbar,
// and the hash is that matrix. After a deliberate change (another version
// of the QR library, say), render an invoice, decode it with a phone or
// zbarimg, and only then update the hash.
func TestMatrixIsTheOneThatWasScanned(t *testing.T) {
	code, err := New("BCD\n002\n1\nSCT\nCOBADEFFXXX\nExample Software GmbH\nDE89370400440532013000\nEUR607.50\n\n\nRechnung inv-2026-001")
	if err != nil {
		t.Fatal(err)
	}
	h := sha256.New()
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if code.Dark(x, y) {
				h.Write([]byte{'1'})
			} else {
				h.Write([]byte{'0'})
			}
		}
		h.Write([]byte{'\n'})
	}
	const want = "67a45d951af4bf23986e0d9db89ff20848568a939fa66cce5b568cafd6b15cd2"
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		t.Errorf("the module matrix changed (size %d): sha256 %s, verified %s", code.Size, got, want)
	}
}

// The SVG draws the modules where the matrix has them, shifted by the
// quiet zone: read its path back and compare module by module.
func TestSVGDrawsTheModulesOfTheCode(t *testing.T) {
	code, err := New("BCD\n002\n1\nSCT\nCOBADEFFXXX\nExample Software GmbH\nDE89370400440532013000\nEUR1190.00\n\n\nRechnung inv-2026-001")
	if err != nil {
		t.Fatal(err)
	}
	d := regexp.MustCompile(`<path fill="#000" d="([^"]*)"`).FindStringSubmatch(code.SVG("30mm"))
	if d == nil {
		t.Fatal("the SVG has no black path")
	}
	got := make([]bool, code.Size*code.Size)
	num := func(s string) int {
		n, err := strconv.Atoi(s)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for _, m := range regexp.MustCompile(`M(\d+) (\d+)h(\d+)v1h-(\d+)z`).FindAllStringSubmatch(d[1], -1) {
		x, y, length := num(m[1])-QuietZone, num(m[2])-QuietZone, num(m[3])
		if m[3] != m[4] || x < 0 || y < 0 || y >= code.Size || x+length > code.Size {
			t.Fatalf("run %v lies outside the code", m[0])
		}
		for i := 0; i < length; i++ {
			got[y*code.Size+x+i] = true
		}
	}
	for y := 0; y < code.Size; y++ {
		for x := 0; x < code.Size; x++ {
			if got[y*code.Size+x] != code.Dark(x, y) {
				t.Fatalf("module %d,%d: the SVG has dark=%v, the code dark=%v", x, y, got[y*code.Size+x], code.Dark(x, y))
			}
		}
	}
}

func invoice() *config.Config {
	return &config.Config{
		Currency: "EUR",
		Company: config.Company{
			Name: "Test GmbH",
			Bank: config.BankInfo{IBAN: "DE89 3704 0044 0532 0130 00", BIC: "COBADEFFXXX", Holder: "Jane Doe"},
		},
		Invoice: config.InvInfo{Number: "inv-2026-001"},
		Items:   []config.Item{{Description: "Work", Quantity: 10, Price: 85}, {Description: "Fee", Quantity: 1, Price: 150}},
		VAT:     config.VATConfig{Liable: true, Rate: 19},
	}
}

func TestForInvoiceBuildsTheTransferOfTheDocument(t *testing.T) {
	code, note := ForInvoice(invoice(), config.DocInvoice, locale.Get("de"))
	if code == nil || note != "" {
		t.Fatalf("code %v, note %q", code, note)
	}
	// 10 x 85 + 150 = 1000 net, 190 VAT: the gross total of the invoice.
	want := "BCD\n002\n1\nSCT\nCOBADEFFXXX\nJane Doe\nDE89370400440532013000\nEUR1190.00\n\n\nRechnung inv-2026-001"
	if code.Payload != want {
		t.Errorf("payload:\n%q\nwant:\n%q", code.Payload, want)
	}

	// In English the remittance text names an invoice, and without an
	// account holder the company is the beneficiary.
	cfg := invoice()
	cfg.Company.Bank.Holder = ""
	code, _ = ForInvoice(cfg, config.DocInvoice, locale.Get("en"))
	if code == nil {
		t.Fatal("no code for the English invoice")
	}
	if !strings.Contains(code.Payload, "\nTest GmbH\n") || !strings.HasSuffix(code.Payload, "\nInvoice inv-2026-001") {
		t.Errorf("payload %q", code.Payload)
	}

	// Reverse charge: no VAT, so the net total is what is due.
	cfg = invoice()
	cfg.VAT.ReverseCharge = true
	code, _ = ForInvoice(cfg, config.DocInvoice, locale.Get("de"))
	if code == nil {
		t.Fatal("no code for the reverse charge invoice")
	}
	if !strings.Contains(code.Payload, "\nEUR1000.00\n") {
		t.Errorf("reverse charge payload %q", code.Payload)
	}
}

func TestForInvoiceKnowsWhenThereIsNoCode(t *testing.T) {
	no := false
	cases := []struct {
		name     string
		mutate   func(*config.Config)
		docType  config.DocType
		wantCode bool
		wantNote string // "" = silent
	}{
		{"the standard case", func(*config.Config) {}, config.DocInvoice, true, ""},
		{"epc_qr: true is the default", func(c *config.Config) { yes := true; c.EPCQR = &yes }, config.DocInvoice, true, ""},
		{"an offer is not paid", func(*config.Config) {}, config.DocQuote, false, ""},
		{"epc_qr: false opts out", func(c *config.Config) { c.EPCQR = &no }, config.DocInvoice, false, ""},
		{"a paid invoice owes nothing", func(c *config.Config) { c.Invoice.Status = "paid" }, config.DocInvoice, false, ""},
		{"other status words keep the code", func(c *config.Config) { c.Invoice.Status = "SENT" }, config.DocInvoice, true, ""},
		{"EUR in any case", func(c *config.Config) { c.Currency = " eur " }, config.DocInvoice, true, ""},
		{"no currency is EUR", func(c *config.Config) { c.Currency = "" }, config.DocInvoice, true, ""},
		{"a code can only transfer EUR", func(c *config.Config) { c.Currency = "USD" }, config.DocInvoice, false, ""},
		{"nothing to pay", func(c *config.Config) { c.Items = nil }, config.DocInvoice, false, ""},
		{"a credit balance is not paid by transfer", func(c *config.Config) { c.Items = []config.Item{{Quantity: -1, Price: 50}} }, config.DocInvoice, false, ""},
		{"no IBAN is worth a note", func(c *config.Config) { c.Company.Bank.IBAN = " " }, config.DocInvoice, false, "company.bank.iban is not set"},
		{"a mistyped IBAN is worth a note", func(c *config.Config) { c.Company.Bank.IBAN = "DE89 3704 0044 0532 0130 01" }, config.DocInvoice, false, "check digits"},
		{"a broken BIC is worth a note", func(c *config.Config) { c.Company.Bank.BIC = "COBA" }, config.DocInvoice, false, "not a BIC"},
		{"no BIC at all is fine", func(c *config.Config) { c.Company.Bank.BIC = "" }, config.DocInvoice, true, ""},
		{"no holder and no company name", func(c *config.Config) { c.Company.Bank.Holder, c.Company.Name = "", "" }, config.DocInvoice, false, "no account holder"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := invoice()
			tc.mutate(cfg)
			code, note := ForInvoice(cfg, tc.docType, locale.Get("de"))
			if (code != nil) != tc.wantCode {
				t.Errorf("code = %v, want a code: %v", code != nil, tc.wantCode)
			}
			if tc.wantNote == "" && note != "" || tc.wantNote != "" && !strings.Contains(note, tc.wantNote) {
				t.Errorf("note = %q, want %q", note, tc.wantNote)
			}
		})
	}
}

func TestWantsEPCQR(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		set  *bool
		want bool
	}{{nil, true}, {&yes, true}, {&no, false}} {
		if got := (&config.Config{EPCQR: tc.set}).WantsEPCQR(); got != tc.want {
			t.Errorf("WantsEPCQR(%v) = %v, want %v", tc.set, got, tc.want)
		}
	}
}
