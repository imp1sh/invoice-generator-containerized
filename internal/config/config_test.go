package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCalcNet(t *testing.T) {
	items := []Item{
		{Quantity: 10, Price: 85.00},
		{Quantity: 1, Price: 150.00},
	}
	if got := CalcNet(items); got != 1000.00 {
		t.Errorf("CalcNet = %v, want 1000.00", got)
	}
}

func TestCalcNetRoundsPerLine(t *testing.T) {
	items := []Item{
		{Quantity: 3, Price: 0.1},
		{Quantity: 1, Price: 0.05},
	}
	got := CalcNet(items)
	want := 0.35
	if diff := got - want; diff > 0.001 || diff < -0.001 {
		t.Errorf("CalcNet = %v, want %v", got, want)
	}
}

func TestCalcTax(t *testing.T) {
	vat := VATConfig{Liable: true, Rate: 19.0}
	if got := CalcTax(1000, vat); got != 190.00 {
		t.Errorf("CalcTax = %v, want 190.00", got)
	}
	if got := CalcTax(1000, VATConfig{Liable: false, Rate: 19.0}); got != 0 {
		t.Errorf("CalcTax for non-liable should be 0, got %v", got)
	}
	if got := CalcTax(1000, VATConfig{Liable: true, Rate: 0}); got != 0 {
		t.Errorf("CalcTax with zero rate should be 0, got %v", got)
	}
	if got := CalcTax(1000, VATConfig{Liable: true, Rate: -5}); got != 0 {
		t.Errorf("CalcTax with negative rate should be 0, got %v", got)
	}
}

func writeTempConfig(t *testing.T, name, content string) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("failed to write temp config: %v", err)
	}
	return path
}

const sampleYAML = `
language: "en"
company:
  name: "Test GmbH"
customer:
  name: "Client GmbH"
invoice:
  number: 2026-001
  date: "01.03.2026"
items:
  - description: "Work"
    quantity: 2
    price: 50.0
`

const sampleTOML = `
language = "en"

[company]
name = "Test GmbH"

[customer]
name = "Client GmbH"

[invoice]
number = "2026-001"
date = "01.03.2026"

[[items]]
description = "Work"
quantity = 2
price = 50.0
`

func TestLoadYAML(t *testing.T) {
	path := writeTempConfig(t, "invoice.yaml", sampleYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(yaml) failed: %v", err)
	}
	if cfg.Company.Name != "Test GmbH" || cfg.Customer.Name != "Client GmbH" {
		t.Errorf("unexpected config: %+v", cfg)
	}
	if len(cfg.Items) != 1 || cfg.Items[0].Quantity != 2 {
		t.Errorf("unexpected items: %+v", cfg.Items)
	}
}

func TestLoadTOML(t *testing.T) {
	path := writeTempConfig(t, "invoice.toml", sampleTOML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(toml) failed: %v", err)
	}
	if cfg.Company.Name != "Test GmbH" {
		t.Errorf("unexpected config: %+v", cfg)
	}
}

func TestLoadExtensionlessDetection(t *testing.T) {
	path := writeTempConfig(t, "invoice.conf", sampleYAML)
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load(extensionless yaml) failed: %v", err)
	}
	if cfg.Company.Name != "Test GmbH" {
		t.Errorf("unexpected config: %+v", cfg)
	}
}

func TestLoadInvalid(t *testing.T) {
	path := writeTempConfig(t, "invoice.conf", "{{{ not valid : yaml or toml @@@")
	if _, err := Load(path); err == nil {
		t.Error("expected error loading invalid config, got nil")
	}
}

func TestLoadMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "does-not-exist.yaml")); err == nil {
		t.Error("expected error loading missing file, got nil")
	}
}

func TestLoadTooLarge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.yaml")
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("could not create file: %v", err)
	}
	if err := f.Truncate(MaxFileSize + 1); err != nil {
		f.Close()
		t.Fatalf("could not truncate file: %v", err)
	}
	f.Close()

	if _, err := Load(path); err == nil {
		t.Error("expected error for oversized config file, got nil")
	} else if !strings.Contains(err.Error(), "too large") {
		t.Errorf("expected 'too large' error, got: %v", err)
	}
}

func TestLocalOverridePath(t *testing.T) {
	cases := map[string]string{
		"company.yaml":      "company.local.yaml",
		"/a/b/company.toml": "/a/b/company.local.toml",
		"invoice.yml":       "invoice.local.yml",
	}
	for in, want := range cases {
		if got := LocalOverridePath(in); filepath.ToSlash(got) != filepath.ToSlash(want) {
			t.Errorf("LocalOverridePath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLoadWithLocalOverrideAppliesWhenPresent(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "company.yaml")
	local := filepath.Join(dir, "company.local.yaml")

	os.WriteFile(base, []byte(`
company:
  name: "Template GmbH"
currency: "EUR"
`), 0600)
	os.WriteFile(local, []byte(`
company:
  name: "Real Company GmbH"
  vat_id: "DE999999999"
`), 0600)

	cfg, overridePath, err := LoadWithLocalOverride(base)
	if err != nil {
		t.Fatalf("LoadWithLocalOverride failed: %v", err)
	}
	if overridePath != local {
		t.Errorf("expected override path %q, got %q", local, overridePath)
	}
	if cfg.Company.Name != "Real Company GmbH" {
		t.Errorf("local override should take precedence, got company name %q", cfg.Company.Name)
	}
	if cfg.Company.VatID != "DE999999999" {
		t.Errorf("expected VAT ID from override, got %q", cfg.Company.VatID)
	}
	if cfg.Currency != "EUR" {
		t.Errorf("base-only field should fall through from base, got currency %q", cfg.Currency)
	}
}

func TestLoadWithLocalOverrideAbsentIsNoop(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "company.yaml")
	os.WriteFile(base, []byte(`company:
  name: "Only Base GmbH"
`), 0600)

	cfg, overridePath, err := LoadWithLocalOverride(base)
	if err != nil {
		t.Fatalf("LoadWithLocalOverride failed: %v", err)
	}
	if overridePath != "" {
		t.Errorf("expected no override path, got %q", overridePath)
	}
	if cfg.Company.Name != "Only Base GmbH" {
		t.Errorf("unexpected company name: %q", cfg.Company.Name)
	}
}

func TestLoadWithLocalOverrideMergesPerKey(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "company.yaml")
	os.WriteFile(base, []byte(`
company:
  name: "Template GmbH"
  address: "Sample Street 1"
  bank:
    iban: "DE00 SAMPLE"
    bic: "SAMPLEBIC"
vat:
  liable: true
  rate: 19
`), 0600)
	// Only the secret bank data and the small-business VAT status — no
	// company.name — must still be applied, key by key.
	os.WriteFile(filepath.Join(dir, "company.local.yaml"), []byte(`
company:
  bank:
    iban: "DE99 REAL"
vat:
  liable: false
`), 0600)

	cfg, _, err := LoadWithLocalOverride(base)
	if err != nil {
		t.Fatalf("LoadWithLocalOverride failed: %v", err)
	}
	if cfg.Company.Bank.IBAN != "DE99 REAL" {
		t.Errorf("override IBAN must win, got %q", cfg.Company.Bank.IBAN)
	}
	if cfg.Company.Bank.BIC != "SAMPLEBIC" || cfg.Company.Address != "Sample Street 1" || cfg.Company.Name != "Template GmbH" {
		t.Errorf("keys the override leaves out must keep base values, got %+v", cfg.Company)
	}
	if cfg.VAT.Liable {
		t.Errorf("explicit liable: false must override base, got %+v", cfg.VAT)
	}
}

func TestLoadIntoLayersCompanyThenInvoice(t *testing.T) {
	dir := t.TempDir()
	company := filepath.Join(dir, "co", "company.yaml")
	invoice := filepath.Join(dir, "inv", "invoice.yaml")
	os.MkdirAll(filepath.Dir(company), 0700)
	os.MkdirAll(filepath.Dir(invoice), 0700)
	os.WriteFile(company, []byte("logo: \"logo.png\"\ncurrency: EUR\nvat:\n  liable: true\n  rate: 19\n"), 0600)
	os.WriteFile(invoice, []byte("currency: USD\nvat:\n  liable: false\ninvoice:\n  number: 0042\n"), 0600)

	cfg := &Config{}
	if _, err := LoadInto(cfg, company); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadInto(cfg, invoice); err != nil {
		t.Fatal(err)
	}
	if cfg.Currency != "USD" || cfg.VAT.Liable {
		t.Errorf("invoice keys must win over company keys, got currency=%q vat=%+v", cfg.Currency, cfg.VAT)
	}
	if want := filepath.Join(dir, "co", "logo.png"); cfg.Logo != want {
		t.Errorf("relative logo must resolve against the company file's directory: got %q, want %q", cfg.Logo, want)
	}
	if cfg.Invoice.Number != "0042" {
		t.Errorf("invoice number must be kept literally, got %q", cfg.Invoice.Number)
	}
}

func TestDocNumberTOMLInteger(t *testing.T) {
	path := filepath.Join(t.TempDir(), "i.toml")
	os.WriteFile(path, []byte("[invoice]\nnumber = 12\n"), 0600)
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Invoice.Number != "12" {
		t.Errorf("got %q", cfg.Invoice.Number)
	}
}

// mail is a bool or a mapping/table with cc, and YAML and TOML must
// mean the same by it: the table form used to leave delivery off in
// TOML while its snapshot recorded a request, and the bool was refused
// (B13).
func TestMailRequestFormsAgreeInYAMLAndTOML(t *testing.T) {
	cases := []struct {
		name       string
		yaml, toml string
		want       MailRequest
		// yamlErr and tomlErr are what each format's error must say; an
		// empty one means the document decodes to want.
		yamlErr, tomlErr string
	}{
		{"true", "mail: true\n", "mail = true\n", MailRequest{Enabled: true}, "", ""},
		{"false", "mail: false\n", "mail = false\n", MailRequest{}, "", ""},
		{"cc enables delivery", "mail:\n  cc: [a@x.de, b@x.de]\n", "[mail]\ncc = [\"a@x.de\", \"b@x.de\"]\n",
			MailRequest{Enabled: true, CC: []string{"a@x.de", "b@x.de"}}, "", ""},
		{"an empty mapping enables delivery", "mail: {}\n", "[mail]\n", MailRequest{Enabled: true}, "", ""},
		{"a typo is an error", "mail:\n  c: [a@x.de]\n", "[mail]\nc = [\"a@x.de\"]\n", MailRequest{},
			`unknown key "c"`, `unknown key "c"`},
		{"cc is a list", "mail:\n  cc: a@x.de\n", "[mail]\ncc = \"a@x.de\"\n", MailRequest{},
			"cannot unmarshal", "mail.cc must be a list"},
		{"neither bool nor mapping", "mail: 5\n", "mail = 5\n", MailRequest{}, "mail must be", "mail must be"},
	}
	for _, tc := range cases {
		for format, src := range map[string]string{"yaml": tc.yaml, "toml": tc.toml} {
			t.Run(tc.name+"/"+format, func(t *testing.T) {
				var cfg Config
				err := DecodeLayer(&cfg, []byte(src), "definition."+format, t.TempDir())
				if wantErr := map[string]string{"yaml": tc.yamlErr, "toml": tc.tomlErr}[format]; wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), wantErr) {
						t.Fatalf("error = %v, want one mentioning %q", err, wantErr)
					}
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(cfg.Mail, tc.want) {
					t.Errorf("mail = %+v, want %+v", cfg.Mail, tc.want)
				}
			})
		}
	}
}

// epc_qr is on unless a layer says false, in YAML and TOML alike; a later
// layer wins, like every other setting.
func TestEPCQRSettingLayers(t *testing.T) {
	dir := t.TempDir()
	decode := func(cfg *Config, name, src string) {
		t.Helper()
		if err := DecodeLayer(cfg, []byte(src), name, dir); err != nil {
			t.Fatal(err)
		}
	}

	var cfg Config
	if !cfg.WantsEPCQR() {
		t.Error("an unset epc_qr means yes")
	}
	decode(&cfg, "company.yaml", "epc_qr: false\n")
	if cfg.WantsEPCQR() {
		t.Error("epc_qr: false in company.yaml turns it off for every invoice")
	}
	decode(&cfg, "invoice.yaml", "epc_qr: true\n")
	if !cfg.WantsEPCQR() {
		t.Error("a definition turns it back on for one invoice")
	}
	decode(&cfg, "invoice.local.yaml", "customer: acme\n") // a layer that says nothing keeps it
	if !cfg.WantsEPCQR() {
		t.Error("a layer without the key must not change it")
	}

	var toml Config
	decode(&toml, "company.toml", "epc_qr = false\n")
	if toml.WantsEPCQR() {
		t.Error("epc_qr = false in TOML turns it off")
	}

	// The snapshot says so only when a layer did.
	if data, err := MarshalSnapshot(&Config{}); err != nil || strings.Contains(string(data), "epc_qr") {
		t.Errorf("an unset epc_qr must not appear in the snapshot: %v\n%s", err, data)
	}
	if data, err := MarshalSnapshot(&cfg); err != nil || !strings.Contains(string(data), "epc_qr: true") {
		t.Errorf("an explicit epc_qr belongs in the snapshot: %v\n%s", err, data)
	}
}

// A later layer overrides the earlier one's mail request in TOML as it
// does in YAML: mail = false cancels the company default, a table
// replaces it.
func TestMailRequestLayersInTOML(t *testing.T) {
	var cfg Config
	dir := t.TempDir()
	if err := DecodeLayer(&cfg, []byte("mail = true\n"), "company.toml", dir); err != nil {
		t.Fatal(err)
	}
	if !cfg.Mail.Enabled {
		t.Fatal("the company default must enable delivery")
	}
	if err := DecodeLayer(&cfg, []byte("[mail]\ncc = [\"a@x.de\"]\n"), "invoice.toml", dir); err != nil {
		t.Fatal(err)
	}
	if !cfg.Mail.Enabled || !reflect.DeepEqual(cfg.Mail.CC, []string{"a@x.de"}) {
		t.Errorf("the table must replace the default: %+v", cfg.Mail)
	}
	if err := DecodeLayer(&cfg, []byte("mail = false\n"), "invoice.local.toml", dir); err != nil {
		t.Fatal(err)
	}
	if cfg.Mail.Enabled || len(cfg.Mail.CC) != 0 {
		t.Errorf("mail = false must cancel the request: %+v", cfg.Mail)
	}
}

func TestRoundCentsHalfUp(t *testing.T) {
	cases := map[float64]float64{1.005: 1.01, 2.675: 2.68, -1.005: -1.01, -0.001: 0}
	for in, want := range cases {
		if got := RoundCents(in); got != want {
			t.Errorf("RoundCents(%v) = %v, want %v", in, got, want)
		}
	}
	if got := LineTotal(Item{Quantity: 0.5, Price: 2.01}); got != 1.01 {
		t.Errorf("LineTotal(0.5 × 2.01) = %v, want 1.01", got)
	}
	// net 3084.50 at 19% is 586.055 → 586.06 (the summed float used to be 3084.4999…)
	items := []Item{{Quantity: 2, Price: 405.08}, {Quantity: 2, Price: 79.34}, {Quantity: 2, Price: 884.53}, {Quantity: 2, Price: 173.30}}
	if tax := CalcTax(CalcNet(items), VATConfig{Liable: true, Rate: 19}); tax != 586.06 {
		t.Errorf("CalcTax = %v, want 586.06", tax)
	}
}

func TestSanitizeFilenamePart(t *testing.T) {
	cases := map[string]string{
		"2026-001":             "2026-001",
		"a/b\\c":               "a-b-c",
		"":                     "unnamed",
		"  ":                   "unnamed",
		"foo\x00bar":           "foobar",
		`Acme: "Best" <Co>?*|`: "Acme_Best_Co",
		// Whitespace collapses to single underscores: the generated
		// file names have no spaces, underscores are the only separator.
		"My Company GmbH":    "My_Company_GmbH",
		"tabs\tand\n spaces": "tabs_and_spaces",
	}
	for in, want := range cases {
		if got := SanitizeFilenamePart(in); got != want {
			t.Errorf("SanitizeFilenamePart(%q) = %q, want %q", in, got, want)
		}
	}

	dangerous := []string{
		"../../etc/passwd", "..\\..\\windows\\win",
		"../../../etc/passwd", "..\\..\\secrets", "a/../b",
	}
	for _, in := range dangerous {
		got := SanitizeFilenamePart(in)
		if strings.Contains(got, "/") || strings.Contains(got, "\\") || strings.Contains(got, "..") {
			t.Errorf("SanitizeFilenamePart(%q) = %q still contains unsafe path characters", in, got)
		}
	}
}

func TestFindFontsExplicitConfig(t *testing.T) {
	dir := t.TempDir()
	reg := filepath.Join(dir, "regular.ttf")
	bold := filepath.Join(dir, "bold.ttf")
	os.WriteFile(reg, []byte("fake"), 0600)
	os.WriteFile(bold, []byte("fake"), 0600)

	cfg := &Config{Font: FontCfg{Regular: reg, Bold: bold}}
	gotReg, gotBold, err := FindFonts(cfg)
	if err != nil {
		t.Fatalf("FindFonts failed: %v", err)
	}
	if gotReg != reg || gotBold != bold {
		t.Errorf("FindFonts = (%q, %q), want (%q, %q)", gotReg, gotBold, reg, bold)
	}
}

func TestFindFontsExplicitConfigMissing(t *testing.T) {
	cfg := &Config{Font: FontCfg{Regular: "/does/not/exist/reg.ttf", Bold: "/does/not/exist/bold.ttf"}}
	if _, _, err := FindFonts(cfg); err == nil {
		t.Error("expected error for missing configured font, got nil")
	}
}

func TestFindFontsEnvOverride(t *testing.T) {
	dir := t.TempDir()
	reg := filepath.Join(dir, "regular.ttf")
	bold := filepath.Join(dir, "bold.ttf")
	os.WriteFile(reg, []byte("fake"), 0600)
	os.WriteFile(bold, []byte("fake"), 0600)

	t.Setenv("INVOICE_FONT_REGULAR", reg)
	t.Setenv("INVOICE_FONT_BOLD", bold)

	cfg := &Config{}
	gotReg, gotBold, err := FindFonts(cfg)
	if err != nil {
		t.Fatalf("FindFonts via env failed: %v", err)
	}
	if gotReg != reg || gotBold != bold {
		t.Errorf("FindFonts via env = (%q, %q), want (%q, %q)", gotReg, gotBold, reg, bold)
	}
}

func TestLoadIntoTOMLItemsReplaceEarlierItems(t *testing.T) {
	// BurntSushi/toml decodes into the existing slice; a later file's item
	// must not inherit fields (here details) from the earlier file's item.
	base := writeTempConfig(t, "invoice.toml", "[[items]]\ndescription = \"Sample\"\ndetails = \"internal note\"\nquantity = 1.0\nprice = 10.0\n")
	if err := os.WriteFile(LocalOverridePath(base), []byte("[[items]]\ndescription = \"Real\"\nquantity = 2.0\nprice = 5.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &Config{}
	if _, err := LoadInto(cfg, base); err != nil {
		t.Fatal(err)
	}
	// The item wrote price and quantity, so both are recorded as set —
	// exactly what the YAML decoder records for the same item.
	if len(cfg.Items) != 1 || cfg.Items[0] != (Item{Description: "Real", Quantity: 2, Price: 5, priceSet: true, quantitySet: true}) {
		t.Errorf("items = %+v", cfg.Items)
	}
}

func TestLoadRejectsUnknownKeys(t *testing.T) {
	// e.g. the German schema before v1.1, which silently dropped the VAT.
	for name, content := range map[string]string{
		"company.yaml": "mwst:\n  pflichtig: true\n  satz: 19\n",
		"company.toml": "[mwst]\nsatz = 19\n",
	} {
		if _, err := Load(writeTempConfig(t, name, content)); err == nil || !strings.Contains(err.Error(), "mwst") {
			t.Errorf("%s: got %v, want an error naming mwst", name, err)
		}
	}
}

func TestRelativeFontPathsResolveAgainstConfigDir(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "b.ttf")
	path := writeTempConfig(t, "company.yaml", "font:\n  regular: fonts/r.ttf\n  bold: '"+abs+"'\n")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(filepath.Dir(path), "fonts", "r.ttf"); cfg.Font.Regular != want || cfg.Font.Bold != abs {
		t.Errorf("fonts = %q, %q", cfg.Font.Regular, cfg.Font.Bold)
	}
}

func TestApplyLanguageOverrides(t *testing.T) {
	cfg := &Config{
		Language:  "en",
		PayTerms:  "Zahlbar innerhalb von 14 Tagen.",
		PayMethod: "Überweisung",
		Notice:    "Gemäß § 19 UStG enthält die Rechnung keine Umsatzsteuer.",
		LanguageOverrides: map[string]LanguageText{
			"en": {
				PaymentTerms:  "Payable within 14 days of the invoice date.",
				PaymentMethod: "Bank transfer",
				Notice:        "According to § 19 UStG, no VAT is charged.",
			},
		},
	}
	ApplyLanguageOverrides(cfg)
	if cfg.PayTerms != "Payable within 14 days of the invoice date." {
		t.Errorf("payment terms = %q, want the English variant", cfg.PayTerms)
	}
	if cfg.PayMethod != "Bank transfer" {
		t.Errorf("payment method = %q, want the English variant", cfg.PayMethod)
	}
	if cfg.Notice != "According to § 19 UStG, no VAT is charged." {
		t.Errorf("notice = %q, want the English variant", cfg.Notice)
	}
}

func TestApplyLanguageOverridesDefaults(t *testing.T) {
	// An empty language means German; empty fields keep the defaults;
	// a language without an entry leaves everything untouched.
	cfg := &Config{
		PayTerms:  "base terms",
		PayMethod: "base method",
		LanguageOverrides: map[string]LanguageText{
			"de": {PaymentMethod: "Überweisung"},
		},
	}
	ApplyLanguageOverrides(cfg)
	if cfg.PayTerms != "base terms" {
		t.Errorf("payment terms = %q, empty override fields must keep the default", cfg.PayTerms)
	}
	if cfg.PayMethod != "Überweisung" {
		t.Errorf("payment method = %q, the German default must apply", cfg.PayMethod)
	}

	cfg = &Config{Language: "fr", PayTerms: "base terms", LanguageOverrides: map[string]LanguageText{"de": {PaymentTerms: "deutsch"}}}
	ApplyLanguageOverrides(cfg)
	if cfg.PayTerms != "base terms" {
		t.Errorf("payment terms = %q, a missing language entry must leave the config untouched", cfg.PayTerms)
	}
}

// The language is written in many forms, and the PDF is English for all
// of them: the overrides must follow, whichever form the document or the
// override key uses (B10).
func TestApplyLanguageOverridesNormalizesTheLanguage(t *testing.T) {
	text := func(s string) LanguageText { return LanguageText{PaymentTerms: s} }
	cases := []struct {
		name      string
		language  string
		overrides map[string]LanguageText
		want      string
	}{
		{"region", "en_US", map[string]LanguageText{"en": text("en")}, "en"},
		{"hyphenated region", "en-GB", map[string]LanguageText{"en": text("en")}, "en"},
		{"upper case", "EN", map[string]LanguageText{"en": text("en")}, "en"},
		{"padded", " en ", map[string]LanguageText{"en": text("en")}, "en"},
		{"upper case key", "en", map[string]LanguageText{"EN": text("EN")}, "EN"},
		{"regional key", "en", map[string]LanguageText{"en_US": text("en_US")}, "en_US"},
		{"the code as written wins", "en_US", map[string]LanguageText{"en": text("en"), "en_US": text("en_US")}, "en_US"},
		{"the normalized code beats a mere key match", "en_US", map[string]LanguageText{"en": text("en"), "EN": text("EN")}, "en"},
		{"two matching keys: the first in key order", "en", map[string]LanguageText{"en_US": text("en_US"), "en-GB": text("en-GB")}, "en-GB"},
		{"unset language is German", "", map[string]LanguageText{"DE": text("DE")}, "DE"},
		{"another language", "fr_CA", map[string]LanguageText{"en": text("en")}, "base"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &Config{Language: tc.language, PayTerms: "base", LanguageOverrides: tc.overrides}
			ApplyLanguageOverrides(cfg)
			if cfg.PayTerms != tc.want {
				t.Errorf("payment terms = %q, want %q", cfg.PayTerms, tc.want)
			}
		})
	}
}

// Config.Locale is the one place a document's locale is built: the
// language and every format: override, including the currency symbol.
func TestConfigLocale(t *testing.T) {
	before := true
	cfg := &Config{
		Language: "EN_us",
		Formatting: FmtCfg{
			DecimalSep:     ",",
			CurrencySymbol: "US$",
			CurrencyBefore: &before,
		},
	}
	loc := cfg.Locale()
	if loc.Labels.InvoiceTitle != "Invoice" {
		t.Errorf("language: title = %q", loc.Labels.InvoiceTitle)
	}
	if got := loc.FormatCurrency(1234.5, "USD"); got != "US$1,234,50" {
		t.Errorf("FormatCurrency = %q, want the decimal separator, position and symbol of the config", got)
	}

	// Another document with no overrides must not inherit any of it.
	other := (&Config{Language: "en"}).Locale()
	if got := other.FormatCurrency(1234.5, "USD"); got != "$1,234.50" {
		t.Errorf("a second document's locale = %q, want the plain English one", got)
	}
}
