package main

// End-to-end tests that build the actual CLI binary and exercise it as a
// subprocess: the commands exit with a status, and the ledger they write
// is checked with the ledger package.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/ledger"
)

var binPath string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "invoice-cli-test-*")
	if err != nil {
		panic(err)
	}
	name := "invoice-test-bin"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	binPath = filepath.Join(dir, name)

	cmd := exec.Command("go", "build", "-o", binPath, ".")
	cmd.Dir = mustGetwd()
	out, err := cmd.CombinedOutput()
	if err != nil {
		_ = os.RemoveAll(dir)
		panic("failed to build CLI binary for tests: " + err.Error() + "\n" + string(out))
	}

	// os.Exit skips deferred calls, so clean up explicitly.
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// requireFonts skips tests that render with the built-in renderer when no
// TTF font is installed. Any other failure must fail the test, not hide
// behind a skip.
func requireFonts(t *testing.T) {
	t.Helper()
	if _, _, err := config.FindFonts(&config.Config{}); err != nil {
		t.Skipf("no TTF fonts available: %v", err)
	}
}

func mustGetwd() string {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return wd
}

func run(t *testing.T, dir string, args ...string) (stdout, stderr string, exitCode int) {
	return runEnv(t, dir, nil, args...)
}

// runEnv runs the CLI with additional environment variables on top of
// the test process environment.
func runEnv(t *testing.T, dir string, env []string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	cmd := exec.Command(binPath, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	var outBuf, errBuf strings.Builder
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return outBuf.String(), errBuf.String(), exitErr.ExitCode()
		}
		t.Fatalf("failed to run binary: %v", err)
	}
	return outBuf.String(), errBuf.String(), 0
}

// mustRun runs the CLI and fails the test on a non-zero exit.
func mustRun(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	stdout, stderr, code := runEnv(t, dir, env, args...)
	if code != 0 {
		t.Fatalf("invoice %s failed (%d):\n%s\n%s", strings.Join(args, " "), code, stdout, stderr)
	}
	return stdout
}

// mustFail runs the CLI and fails the test on a zero exit.
func mustFail(t *testing.T, dir string, env []string, args ...string) (stdout, stderr string) {
	t.Helper()
	stdout, stderr, code := runEnv(t, dir, env, args...)
	if code == 0 {
		t.Fatalf("invoice %s must fail, but succeeded:\n%s\n%s", strings.Join(args, " "), stdout, stderr)
	}
	return stdout, stderr
}

// num is a number of the current year: num("inv", 1) = inv-2026-001.
func num(prefix string, seq int) string { return ledger.Format(prefix, time.Now().Year(), seq) }

func todayISO() string { return time.Now().Format("2006-01-02") }

// initConfigs runs `invoice init <kind>` for each kind in dir.
func initConfigs(t *testing.T, dir string, kinds ...string) {
	t.Helper()
	for _, kind := range kinds {
		if _, stderr, code := run(t, dir, "init", kind, "--lang", "en"); code != 0 {
			t.Fatalf("init %s failed: %s", kind, stderr)
		}
	}
}

// readFacturXPDF parses the PDF with a stateless pdfcpu configuration, so the
// test neither reads nor creates the developer's pdfcpu config directory, and
// asserts that it carries exactly one factur-x.xml attachment associated as
// the PDF's Alternative representation.
func readFacturXPDF(t *testing.T, path string) *model.Context {
	t.Helper()
	pdfCtx := readPDF(t, path)
	attachments, err := pdfCtx.ListAttachments(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(attachments) != 1 || attachments[0].FileName != "factur-x.xml" {
		t.Fatalf("missing Factur-X attachment: %+v", attachments)
	}
	_, obj, err := pdfCtx.SearchEmbeddedFilesNameTreeNodeByContent(t.Context(), "factur-x.xml")
	if err != nil {
		t.Fatal(err)
	}
	fileSpec, err := pdfCtx.DereferenceDict(obj)
	if err != nil {
		t.Fatal(err)
	}
	if rel := fileSpec.NameEntry("AFRelationship"); rel == nil || *rel != "Alternative" {
		t.Fatalf("AFRelationship = %v, want Alternative", rel)
	}
	return pdfCtx
}

func readPDF(t *testing.T, path string) *model.Context {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	pdfCtx, err := api.ReadAndValidate(t.Context(), f, model.NewStatelessConfiguration())
	if err != nil {
		t.Fatal(err)
	}
	return pdfCtx
}

// setupDataDir builds the mounted /data volume layout: company.yaml,
// customers/acme.yaml, products/hosting.yaml and products/consulting.yaml,
// with empty invoices/ and out/. env points INVOICE_DATA_DIR at it.
func setupDataDir(t *testing.T) (dir, data string, env []string) {
	t.Helper()
	dir = t.TempDir()
	data = filepath.Join(dir, "data")
	for _, sub := range []string{"customers", "products", "invoices", "out"} {
		if err := os.MkdirAll(filepath.Join(data, sub), 0750); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"company.yaml": `
company:
  name: Test GmbH
  country: DE
  vat_id: DE123456789
vat:
  liable: true
  rate: 19.0
payment_terms: "Zahlbar innerhalb von 14 Tagen."
`,
		filepath.Join("customers", "acme.yaml"): `
name: Acme Corp
address: Road 1
zip: "12345"
city: Munich
country: DE
`,
		filepath.Join("products", "hosting.yaml"): `
description: Managed Hosting
details: Updates and monitoring
unit: month
price: 89.0
`,
		filepath.Join("products", "consulting.yaml"): `
description: Consulting
unit: h
price: 95.0
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(data, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, data, []string{"INVOICE_DATA_DIR=" + data}
}

func writeDefinition(t *testing.T, data, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(data, "invoices", name+".yaml"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

// appendCompany appends keys to the data volume's company.yaml.
func appendCompany(t *testing.T, dataDir, content string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dataDir, "company.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(content); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

// outFile returns the single file in data/out matching the glob.
func outFile(t *testing.T, data, pattern string) string {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(data, "out", pattern))
	if len(matches) != 1 {
		t.Fatalf("expected exactly one %s in out, found %v", pattern, matches)
	}
	return matches[0]
}

func countOut(t *testing.T, data, pattern string) int {
	t.Helper()
	matches, _ := filepath.Glob(filepath.Join(data, "out", pattern))
	return len(matches)
}

// readLedger opens the ledger of data/out read-only.
func readLedger(t *testing.T, data string) *ledger.Ledger {
	t.Helper()
	l, err := ledger.Open(filepath.Join(data, "out"), ledger.Options{ReadOnly: true})
	if err != nil {
		t.Fatalf("reading the ledger: %v", err)
	}
	return l
}

func mustEntry(t *testing.T, data, number string) *ledger.Entry {
	t.Helper()
	e, ok := readLedger(t, data).Lookup(number)
	if !ok {
		t.Fatalf("%s is not in the ledger", number)
	}
	return e
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

const hostingInvoice = `
customer: acme
invoice:
  due_days: 14
items:
  - product: hosting
    quantity: 1
`

// ============================================================
// Basic commands
// ============================================================

func TestCLIHelp(t *testing.T) {
	stdout := mustRun(t, t.TempDir(), nil, "help")
	for _, want := range []string{"USAGE", "invoice issue", "invoice run", "invoice preview", "invoice ledger"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("help lacks %q", want)
		}
	}
}

func TestCLINoArgsShowsHelpAndFails(t *testing.T) {
	stdout, _, code := run(t, t.TempDir())
	if code == 0 {
		t.Error("expected non-zero exit code when called with no arguments")
	}
	if !strings.Contains(stdout, "USAGE") {
		t.Error("expected help text on stdout when called with no arguments")
	}
}

func TestCLIVersion(t *testing.T) {
	if stdout := mustRun(t, t.TempDir(), nil, "version"); !strings.Contains(stdout, "invoice ") {
		t.Errorf("unexpected version output: %s", stdout)
	}
}

func TestCLIReplacedAndUnknownCommands(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"generate", "x.yaml"}, {"quote", "x.yaml"}, {"x.yaml"}} {
		_, stderr := mustFail(t, dir, nil, args...)
		if !strings.Contains(stderr, "invoice issue <definition>") {
			t.Errorf("%v must point at invoice issue: %s", args, stderr)
		}
	}
	if _, stderr := mustFail(t, dir, nil, "bogus"); !strings.Contains(stderr, "Unknown command") {
		t.Errorf("unknown command: %s", stderr)
	}
	if _, stderr := mustFail(t, dir, nil, "run", "extra"); !strings.Contains(stderr, "run takes no arguments") {
		t.Errorf("run with an argument: %s", stderr)
	}
}

func TestCLIInitAndIssueInvoice(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company", "invoice")

	stdout := mustRun(t, dir, nil, "issue", "-fpdf", "invoice.yaml")
	if !strings.Contains(stdout, "Issued invoice "+num("inv", 1)) {
		t.Errorf("unexpected output: %s", stdout)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "out", "*_Rechnung_"+num("inv", 1)+".pdf"))
	if len(matches) != 1 {
		t.Fatalf("expected exactly one issued PDF in out/, found %v", matches)
	}
	if info, err := os.Stat(matches[0]); err != nil || info.Size() < 100 {
		t.Errorf("issued PDF missing or too small: %v", err)
	}
}

func TestCLIInitAndIssueOffer(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company", "offer")

	stdout := mustRun(t, dir, nil, "issue", "-fpdf", "offer.yaml")
	if !strings.Contains(stdout, "Issued offer "+num("off", 1)) {
		t.Errorf("unexpected output: %s", stdout)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "out", "*_Angebot_"+num("off", 1)+".pdf"))
	if len(matches) != 1 {
		t.Fatalf("expected exactly one offer PDF, found %v", matches)
	}
}

func TestCLIInitPaperless(t *testing.T) {
	dir := t.TempDir()
	mustRun(t, dir, nil, "init", "paperless")
	if _, err := os.Stat(filepath.Join(dir, "paperless.yaml")); err != nil {
		t.Errorf("expected paperless.yaml to be created: %v", err)
	}
}

func TestCLIInitHonorsLangAfterSubcommand(t *testing.T) {
	dir := t.TempDir()
	mustRun(t, dir, nil, "init", "company", "--lang", "en")
	if !strings.Contains(readFile(t, filepath.Join(dir, "company.yaml")), `language: "en"`) {
		t.Error("--lang after the subcommand was ignored")
	}
}

func TestCLIInitCreatesGitignoreForLocalOverrides(t *testing.T) {
	dir := t.TempDir()
	initConfigs(t, dir, "paperless")
	if data := readFile(t, filepath.Join(dir, ".gitignore")); !strings.Contains(data, "*.local.yaml") {
		t.Fatalf(".gitignore = %q", data)
	}
}

func TestParseInterspersedDoubleDash(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	out := fs.String("o", "", "")
	pos, err := parseInterspersed(fs, []string{"-o", "x.pdf", "--", "-a.yaml", "-o", "y"})
	if err != nil {
		t.Fatal(err)
	}
	if *out != "x.pdf" || strings.Join(pos, " ") != "-a.yaml -o y" {
		t.Errorf("o=%q positional=%q", *out, pos)
	}
}

// ============================================================
// Definitions
// ============================================================

// A definition never carries a number or a date: they are assigned when
// it is issued. A number like "../../evil" therefore never reaches a
// file name.
func TestCLIRejectsNumbersAndDatesInDefinitions(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "manual", `
customer: acme
invoice:
  number: "../../evil"
  date: "2026-03-01"
items:
  - product: hosting
    quantity: 1
`)
	_, stderr := mustFail(t, dir, env, "issue", "-fpdf", "manual")
	for _, want := range []string{"numbers are assigned when the document is issued", "dated on the day it is issued"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %s", want, stderr)
		}
	}
	if n := countOut(t, data, "*.pdf"); n != 0 {
		t.Errorf("nothing may be rendered, found %d PDFs", n)
	}
	if es := readLedger(t, data).Entries(); len(es) != 0 {
		t.Errorf("nothing may be claimed: %+v", es)
	}
	entries, _ := os.ReadDir(filepath.Dir(dir))
	for _, e := range entries {
		if strings.Contains(e.Name(), "evil") {
			t.Errorf("a file escaped the output directory: %s", e.Name())
		}
	}

	// Numbering is a company setting, and ids must be file-name safe.
	writeDefinition(t, data, "bad-numbering", hostingInvoice+"numbering:\n  invoice:\n    prefix: x\n")
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "bad-numbering"); !strings.Contains(stderr, "numbering: is a company setting") {
		t.Errorf("numbering in a definition: %s", stderr)
	}
	writeDefinition(t, data, "bad-id", hostingInvoice+"id: ../escape\n")
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "bad-id"); !strings.Contains(stderr, "definition id") {
		t.Errorf("an id with a path: %s", stderr)
	}
}

func TestCLIRejectsSnapshotAsDefinition(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "hosting", hostingInvoice)
	mustRun(t, dir, env, "issue", "-fpdf", "hosting")
	snapshot := readFile(t, outFile(t, data, "*"+num("inv", 1)+".yaml"))
	writeDefinition(t, data, "copied-snapshot", snapshot)
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "copied-snapshot"); !strings.Contains(stderr, "snapshot of an issued document") {
		t.Errorf("a snapshot used as a definition: %s", stderr)
	}
}

func TestCLILocalOverrideTakesPrecedence(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company", "invoice")
	if err := os.WriteFile(filepath.Join(dir, "company.local.yaml"), []byte("company:\n  name: \"Overridden GmbH\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mustRun(t, dir, nil, "issue", "-fpdf", "-html", "invoice.yaml")
	matches, _ := filepath.Glob(filepath.Join(dir, "out", "*.html"))
	if len(matches) != 1 {
		t.Fatalf("expected exactly one HTML file, found %v", matches)
	}
	if !strings.Contains(readFile(t, matches[0]), "Overridden GmbH") {
		t.Error("the company name from the local override must be used")
	}
}

func TestCLIReverseChargeInvoice(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "rc", `
language: "de"
vat:
  reverse_charge: true
customer:
  name: "Google Commerce Limited"
  address: "Gordon House, Barrow Street"
  zip: "D04 E5W5"
  city: "Dublin 4"
  country: "IE"
  vat_id: "IE9825613N"
invoice:
  due_days: 14
items:
  - description: "App-Verkäufe"
    quantity: 1
    price: 2.53
zugferd: true
`)
	mustRun(t, dir, env, "issue", "-fpdf", "-html", "rc")
	html := readFile(t, outFile(t, data, "*.html"))
	if !strings.Contains(html, "Steuerschuldnerschaft des Leistungsempfängers") || strings.Contains(html, "Steuer (19%)") {
		t.Error("a reverse charge invoice carries the note and no VAT")
	}
}

// An e-invoice states the country of both parties and never guesses one:
// the XML used to say DE where the PDF showed no country at all (B15).
// The problem is reported before a number is claimed; without an
// e-invoice a missing country is fine — the PDF shows none.
func TestCLIEInvoiceNeedsBothCountries(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	appendCompany(t, data, "zugferd: true\n")
	writeDefinition(t, data, "hosting", hostingInvoice)
	companyFile := filepath.Join(data, "company.yaml")
	customerFile := filepath.Join(data, "customers", "acme.yaml")
	original := map[string]string{companyFile: readFile(t, companyFile), customerFile: readFile(t, customerFile)}
	// setCountries rewrites both files from the originals: with the
	// country line, or without it.
	setCountries := func(seller, buyer bool) {
		t.Helper()
		for file, has := range map[string]bool{companyFile: seller, customerFile: buyer} {
			var keep []string
			for _, line := range strings.Split(original[file], "\n") {
				if has || strings.TrimSpace(line) != "country: DE" {
					keep = append(keep, line)
				}
			}
			if err := os.WriteFile(file, []byte(strings.Join(keep, "\n")), 0600); err != nil {
				t.Fatal(err)
			}
			if got := strings.Contains(readFile(t, file), "country:"); got != has {
				t.Fatalf("%s: country present = %v, want %v", file, got, has)
			}
		}
	}
	claimed := func() bool {
		_, ok := readLedger(t, data).Lookup(num("inv", 1))
		return ok
	}

	setCountries(false, true)
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "hosting"); !strings.Contains(stderr, "company.country is required for an e-invoice") {
		t.Errorf("a seller without a country: %s", stderr)
	}
	setCountries(true, false)
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "hosting"); !strings.Contains(stderr, "customer.country is required for an e-invoice") {
		t.Errorf("a buyer without a country: %s", stderr)
	}
	setCountries(false, false)
	stdout, stderr := mustFail(t, dir, env, "issue", "-fpdf", "hosting")
	if both := stdout + stderr; !strings.Contains(both, "company.country is required") || !strings.Contains(both, "customer.country is required") {
		t.Errorf("both problems are reported at once: %s", both)
	}
	if claimed() {
		t.Fatal("a number was claimed for a document that cannot be issued")
	}

	// Neither party has a country, and there is no e-invoice: issued.
	writeDefinition(t, data, "hosting", hostingInvoice+"zugferd: false\n")
	mustRun(t, dir, env, "issue", "-fpdf", "hosting")
	if !claimed() || countOut(t, data, "*_factur-x.xml") != 0 {
		t.Error("the invoice must be issued without an e-invoice")
	}
}

// A definition's dates are read in its own language: a French due date
// 20/03 is 20 March.
func TestCLIDefinitionDatesInOwnLanguage(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	next := time.Now().Year() + 1
	writeDefinition(t, data, "facture", fmt.Sprintf(`
language: "fr"
customer: acme
invoice:
  due_date: "20/03/%d"
items:
  - product: hosting
    quantity: 1
zugferd: true
`, next))
	mustRun(t, dir, env, "issue", "-fpdf", "facture")
	xml := readFile(t, outFile(t, data, "*_factur-x.xml"))
	if !strings.Contains(xml, fmt.Sprintf(">%d0320<", next)) {
		t.Errorf("XML lacks the due date 20 March:\n%s", xml)
	}

	// A due date before the issue date is refused.
	writeDefinition(t, data, "overdue", `
customer: acme
invoice:
  due_date: "2020-01-01"
items:
  - product: hosting
`)
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "overdue"); !strings.Contains(stderr, "is before the issue date") {
		t.Errorf("a due date in the past: %s", stderr)
	}
}

// TestCLIDedicatedMounts proves the dedicated-mount layout: every data
// location is wired through its own INVOICE_* environment variable.
func TestCLIDedicatedMounts(t *testing.T) {
	requireFonts(t)
	dir, data, _ := setupDataDir(t)
	writeDefinition(t, data, "hosting", hostingInvoice)
	env := []string{
		"INVOICE_COMPANY=" + filepath.Join(data, "company.yaml"),
		"INVOICE_CUSTOMERS_DIR=" + filepath.Join(data, "customers"),
		"INVOICE_PRODUCTS_DIR=" + filepath.Join(data, "products"),
		"INVOICE_INVOICES_DIR=" + filepath.Join(data, "invoices"),
		"INVOICE_OUT_DIR=" + filepath.Join(data, "out"),
	}
	mustRun(t, dir, env, "issue", "-fpdf", "hosting")
	snapshot := readFile(t, outFile(t, data, "*_Rechnung_"+num("inv", 1)+".yaml"))
	for _, want := range []string{"name: Acme Corp", "description: Managed Hosting", "price: 89"} {
		if !strings.Contains(snapshot, want) {
			t.Errorf("snapshot lacks %q:\n%s", want, snapshot)
		}
	}

	// An explicitly requested company config that does not exist is a
	// loud error: a document must never lose or swap its sender.
	env[0] = "INVOICE_COMPANY=" + filepath.Join(dir, "missing.yaml")
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "hosting"); !strings.Contains(stderr, "company config not found") {
		t.Errorf("missing company config: %s", stderr)
	}
}

// TestCLIReferenceKeyIsFileName pins the reference semantics: the key is
// the file name without extension, subdirectories and .yml work, and
// traversal or absolute references are rejected.
func TestCLIReferenceKeyIsFileName(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	for path, content := range map[string]string{
		filepath.Join(data, "customers", "eu", "acme.yml"): "name: EU Acme\naddress: Road 1\ncountry: DE\n",
		filepath.Join(data, "products", "special.yml"):     "description: Special Hosting\nprice: 42.0\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeDefinition(t, data, "nested", "customer: eu/acme\nitems:\n  - product: special\n    quantity: 1\n")
	mustRun(t, dir, env, "issue", "-fpdf", "nested")
	snapshot := readFile(t, outFile(t, data, "*"+num("inv", 1)+".yaml"))
	if !strings.Contains(snapshot, "name: EU Acme") || !strings.Contains(snapshot, "description: Special Hosting") {
		t.Errorf("references did not resolve from the file-name key:\n%s", snapshot)
	}
	for i, ref := range []string{"../../etc/passwd", "/etc/passwd"} {
		name := fmt.Sprintf("bad%d", i)
		writeDefinition(t, data, name, "customer: \""+ref+"\"\nitems:\n  - description: x\n    quantity: 1\n    price: 1\n")
		_, stderr := mustFail(t, dir, env, "issue", "-fpdf", name)
		if !strings.Contains(stderr, "must not contain '..'") && !strings.Contains(stderr, "must be relative") {
			t.Errorf("reference %q rejected with an unexpected error: %s", ref, stderr)
		}
	}
}

// TestCLIDefaultsToLocalLayout: no flags, no environment — company.yaml
// next to the definition, customers/ and products/ in the working
// directory, and out/ below it.
func TestCLIDefaultsToLocalLayout(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	for path, content := range map[string]string{
		filepath.Join(dir, "company.yaml"):             "company:\n  name: Test GmbH\nvat:\n  liable: false\n",
		filepath.Join(dir, "customers", "acme.yaml"):   "name: Acme\naddress: Road 1\n",
		filepath.Join(dir, "products", "hosting.yaml"): "description: Hosting\nprice: 10.0\n",
		filepath.Join(dir, "inv.yaml"):                 "customer: acme\nitems:\n  - product: hosting\n    quantity: 1\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mustRun(t, dir, nil, "issue", "-fpdf", "inv.yaml")
	snaps, _ := filepath.Glob(filepath.Join(dir, "out", "*_Rechnung_"+num("inv", 1)+".yaml"))
	if len(snaps) != 1 {
		t.Fatalf("expected the snapshot in ./out, found %v", snaps)
	}
	content := readFile(t, snaps[0])
	for _, want := range []string{"name: Test GmbH", "name: Acme", "description: Hosting"} {
		if !strings.Contains(content, want) {
			t.Errorf("local defaults did not resolve %q:\n%s", want, content)
		}
	}
}

// ============================================================
// Issuing
// ============================================================

func TestCLIIssueRecordsTheDocument(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	appendCompany(t, data, "zugferd: true\n")
	writeDefinition(t, data, "hosting", hostingInvoice)

	stdout := mustRun(t, dir, env, "issue", "-fpdf", "hosting")
	number := num("inv", 1)
	if !strings.Contains(stdout, "Issued invoice "+number+" (hosting)") {
		t.Errorf("unexpected output: %s", stdout)
	}
	pdf := outFile(t, data, "*_Rechnung_"+number+".pdf")
	readFacturXPDF(t, pdf)
	snapshot := readFile(t, outFile(t, data, "*_Rechnung_"+number+".yaml"))
	for _, want := range []string{"number: " + number, `date: "` + todayISO() + `"`, "name: Acme Corp", "details: Updates and monitoring"} {
		if !strings.Contains(snapshot, want) {
			t.Errorf("snapshot lacks %q:\n%s", want, snapshot)
		}
	}
	for _, unwanted := range []string{"numbering:", "kind:", "smtp:"} {
		if strings.Contains(snapshot, unwanted) {
			t.Errorf("snapshot must not carry %q", unwanted)
		}
	}

	e := mustEntry(t, data, number)
	if e.State() != ledger.StateIssued || e.Claim.Definition != "hosting" || e.Claim.Date != todayISO() {
		t.Errorf("ledger entry: %+v", e.Claim)
	}
	sum, err := hashFile(pdf)
	if err != nil || e.Issued.PDFSHA256 != sum || e.Issued.XMLSHA256 == "" || e.Issued.SnapshotSHA256 == "" || e.Issued.Deliver {
		t.Errorf("issued record: %+v (pdf sum %s)", e.Issued, sum)
	}
}

// Issuing an unchanged definition again does nothing — also after a
// product price changed: the issued document never changes.
func TestCLIIssueIsIdempotent(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "hosting", hostingInvoice)
	mustRun(t, dir, env, "issue", "-fpdf", "hosting")
	pdf := outFile(t, data, "*.pdf")
	before, _ := hashFile(pdf)

	if err := os.WriteFile(filepath.Join(data, "products", "hosting.yaml"), []byte("description: Managed Hosting\nunit: month\nprice: 99.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if stdout := mustRun(t, dir, env, "issue", "-fpdf", "hosting"); !strings.Contains(stdout, "nothing to do") {
		t.Errorf("a second issue must do nothing: %s", stdout)
	}
	after, _ := hashFile(pdf)
	if before != after || countOut(t, data, "*.pdf") != 1 {
		t.Error("the issued PDF must stay as it was")
	}

	// A changed invoice is refused.
	writeDefinition(t, data, "hosting", strings.Replace(hostingInvoice, "quantity: 1", "quantity: 2", 1))
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "hosting"); !strings.Contains(stderr, "an issued invoice cannot be changed") {
		t.Errorf("a changed invoice: %s", stderr)
	}
}

// An offer has its own sequence and never an e-invoice; a changed offer
// becomes a revision; removing kind: offer issues the invoice for it,
// and there is no way back.
func TestCLIOfferToInvoice(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	appendCompany(t, data, "zugferd: true\n")
	offer := "kind: offer\ncustomer: acme\ninvoice:\n  valid_days: 30\nitems:\n  - product: consulting\n    quantity: 10\n"
	writeDefinition(t, data, "relaunch", offer)

	mustRun(t, dir, env, "issue", "-fpdf", "relaunch")
	first := num("off", 1)
	pdf := outFile(t, data, "*_Angebot_"+first+".pdf")
	if atts, err := readPDF(t, pdf).ListAttachments(t.Context()); err != nil || len(atts) != 0 {
		t.Errorf("an offer must not carry an e-invoice: %v %v", atts, err)
	}
	if countOut(t, data, "*_factur-x.xml") != 0 {
		t.Error("no e-invoice XML for an offer")
	}
	snapshot := readFile(t, outFile(t, data, "*_Angebot_"+first+".yaml"))
	validUntil := time.Now().AddDate(0, 0, 30).Format("2006-01-02")
	if !strings.Contains(snapshot, "zugferd: false") || !strings.Contains(snapshot, "valid_until: \""+validUntil+"\"") {
		t.Errorf("offer snapshot:\n%s", snapshot)
	}

	// The customer asks for more: a revision with its own number.
	writeDefinition(t, data, "relaunch", strings.Replace(offer, "quantity: 10", "quantity: 12", 1))
	mustRun(t, dir, env, "issue", "-fpdf", "relaunch")
	second := num("off", 2)
	if e := mustEntry(t, data, second); e.Claim.Supersedes != first {
		t.Errorf("the revision must name the offer it replaces: %+v", e.Claim)
	}

	// The catalogue price rises after the offer: the invoice still bills
	// the offered price.
	if err := os.WriteFile(filepath.Join(data, "products", "consulting.yaml"), []byte("description: Consulting\nunit: h\nprice: 120.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Accepted: remove kind: offer, bill the hours actually worked and
	// an item the offer did not have.
	accepted := "customer: acme\ninvoice:\n  due_days: 14\nitems:\n  - product: consulting\n    quantity: 14\n  - product: hosting\n    quantity: 1\n"
	writeDefinition(t, data, "relaunch", accepted)
	preview := mustRun(t, dir, env, "preview", "-fpdf", "relaunch")
	stdout := mustRun(t, dir, env, "issue", "-fpdf", "relaunch")
	for _, out := range []string{preview, stdout} {
		for _, want := range []string{"Differences to " + second, "Consulting: quantity 12 -> 14", "Managed Hosting: added (1 x 89.00)", "net total 1140.00 -> 1419.00"} {
			if !strings.Contains(out, want) {
				t.Errorf("the differences report lacks %q:\n%s", want, out)
			}
		}
	}
	inv := mustEntry(t, data, num("inv", 1))
	if inv.Claim.Offer != second || inv.Claim.Definition != "relaunch" {
		t.Errorf("the invoice must name its offer: %+v", inv.Claim)
	}
	readFacturXPDF(t, outFile(t, data, "*_Rechnung_"+num("inv", 1)+".pdf"))
	snapshot = readFile(t, outFile(t, data, "*_Rechnung_"+num("inv", 1)+".yaml"))
	reference := "Gemäß Angebot " + second + " vom "
	for _, want := range []string{"price: 95", "price: 89", "offer: " + second, reference, "product_ref: consulting"} {
		if !strings.Contains(snapshot, want) {
			t.Errorf("invoice snapshot lacks %q:\n%s", want, snapshot)
		}
	}
	if xml := readFile(t, outFile(t, data, "*_Rechnung_"+num("inv", 1)+"_factur-x.xml")); !strings.Contains(xml, "<ram:Content>"+reference) {
		t.Errorf("the e-invoice must name the offer (BT-22):\n%s", xml)
	}

	// No way back.
	writeDefinition(t, data, "relaunch", offer)
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "relaunch"); !strings.Contains(stderr, "cannot become an offer again") {
		t.Errorf("back to an offer: %s", stderr)
	}
}

// An explicit price, also 0, wins over the offered and the catalogue
// price.
func TestCLIExplicitPriceWins(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "deal", "kind: offer\ncustomer: acme\nitems:\n  - product: consulting\n    quantity: 2\n")
	mustRun(t, dir, env, "issue", "-fpdf", "deal")
	writeDefinition(t, data, "deal", "customer: acme\nitems:\n  - product: consulting\n    quantity: 2\n    price: 80\n  - product: hosting\n    price: 0\n")
	mustRun(t, dir, env, "issue", "-fpdf", "deal")
	snapshot := readFile(t, outFile(t, data, "*_Rechnung_*.yaml"))
	if !strings.Contains(snapshot, "price: 80") || !strings.Contains(snapshot, "price: 0") || strings.Contains(snapshot, "price: 95") || strings.Contains(snapshot, "price: 89") {
		t.Errorf("explicit prices must win:\n%s", snapshot)
	}
}

// offer_terms replaces the payment terms on offers — on the PDF and in
// the mail — and never appears on invoices.
func TestCLIOfferTerms(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	appendCompany(t, data, "offer_terms: \"Reply to this mail to accept the offer.\"\n")
	writeDefinition(t, data, "offer", "kind: offer\ncustomer: acme\nitems:\n  - product: consulting\n")
	writeDefinition(t, data, "invoice", "customer: acme\nitems:\n  - product: hosting\n")
	mustRun(t, dir, env, "issue", "-fpdf", "-html", "offer", "invoice")
	offerHTML := readFile(t, outFile(t, data, "*_Angebot_*.html"))
	invoiceHTML := readFile(t, outFile(t, data, "*_Rechnung_*.html"))
	if !strings.Contains(offerHTML, "Reply to this mail to accept the offer.") || strings.Contains(offerHTML, "Zahlbar innerhalb") {
		t.Error("an offer carries the offer terms instead of the payment terms")
	}
	if strings.Contains(invoiceHTML, "accept the offer") || !strings.Contains(invoiceHTML, "Zahlbar innerhalb") {
		t.Error("an invoice carries the payment terms, never the offer terms")
	}
}

func TestCLIOfferRejectsZugferd(t *testing.T) {
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "offer", "kind: offer\ncustomer: acme\nitems:\n  - product: hosting\nzugferd: true\n")
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "offer"); !strings.Contains(stderr, "an offer never carries an e-invoice") {
		t.Errorf("zugferd: true on an offer: %s", stderr)
	}
}

// A file that is new to the ledger but has the exact content of an
// issued one is most likely a renamed file: it is refused unless asked
// for explicitly.
func TestCLIRenamedDefinitionRefused(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "old-name", hostingInvoice)
	mustRun(t, dir, env, "issue", "-fpdf", "old-name")
	if err := os.Rename(filepath.Join(data, "invoices", "old-name.yaml"), filepath.Join(data, "invoices", "new-name.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "new-name"); !strings.Contains(stderr, "a renamed file?") {
		t.Errorf("a renamed definition: %s", stderr)
	}
	mustRun(t, dir, env, "issue", "-fpdf", "--allow-same-content", "new-name")
	if e := mustEntry(t, data, num("inv", 2)); e.Claim.Definition != "new-name" {
		t.Errorf("explicitly allowed: %+v", e.Claim)
	}
}

// preview renders without a number and records nothing.
func TestCLIPreview(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	appendCompany(t, data, "zugferd: true\nlanguage: en\n")
	writeDefinition(t, data, "hosting", hostingInvoice)
	stdout := mustRun(t, dir, env, "preview", "-fpdf", "-html", "hosting")
	pdf := filepath.Join(data, "out", "preview", "hosting.pdf")
	if !strings.Contains(stdout, pdf) {
		t.Errorf("preview output: %s", stdout)
	}
	if atts, err := readPDF(t, pdf).ListAttachments(t.Context()); err != nil || len(atts) != 0 {
		t.Errorf("a preview must not embed the e-invoice: %v %v", atts, err)
	}
	if _, err := os.Stat(filepath.Join(data, "out", "preview", "hosting_factur-x.xml")); err != nil {
		t.Errorf("the XML is written next to the preview for validation: %v", err)
	}
	if html := readFile(t, filepath.Join(data, "out", "preview", "hosting.html")); !strings.Contains(html, "PREVIEW") {
		t.Error("the number field of a preview says PREVIEW")
	}
	if _, err := os.Stat(filepath.Join(data, "out", ledger.ListsDir)); err == nil {
		t.Error("a preview must not create the ledger")
	}
	if countOut(t, data, "*.pdf") != 0 {
		t.Error("a preview writes nothing into out/ itself")
	}
}

func TestCLINumberingPrefixesAndFloors(t *testing.T) {
	requireFonts(t)
	year := time.Now().Year()

	t.Run("floor and custom prefix", func(t *testing.T) {
		dir, data, env := setupDataDir(t)
		appendCompany(t, data, fmt.Sprintf("numbering:\n  invoice:\n    prefix: re\n    first: {%d: 30}\n", year))
		writeDefinition(t, data, "hosting", hostingInvoice)
		mustRun(t, dir, env, "issue", "-fpdf", "hosting")
		mustEntry(t, data, num("re", 30))
	})
	t.Run("transition alias numbering.first", func(t *testing.T) {
		dir, data, env := setupDataDir(t)
		appendCompany(t, data, fmt.Sprintf("numbering:\n  first: {%d: 7}\n", year))
		writeDefinition(t, data, "hosting", hostingInvoice)
		mustRun(t, dir, env, "issue", "-fpdf", "hosting")
		mustEntry(t, data, num("inv", 7))
	})
	t.Run("kinds need their own prefix", func(t *testing.T) {
		dir, data, env := setupDataDir(t)
		appendCompany(t, data, "numbering:\n  invoice: {prefix: doc}\n  offer: {prefix: DOC}\n")
		writeDefinition(t, data, "hosting", hostingInvoice)
		if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "hosting"); !strings.Contains(stderr, "need different prefixes") {
			t.Errorf("equal prefixes: %s", stderr)
		}
	})
}

// A render failure after the claim leaves the number incomplete; the
// next run resumes it with the same number and date. void abandons one.
func TestCLIIncompleteClaimIsResumedOrVoided(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "hosting", hostingInvoice)
	// An executable that is not Chrome: rendering fails after the claim.
	broken := append(append([]string{}, env...), "INVOICE_CHROME="+binPath)
	_, stderr := mustFail(t, dir, broken, "issue", "hosting")
	number := num("inv", 1)
	if !strings.Contains(stderr, "the number stays claimed and the next run resumes it") {
		t.Errorf("render failure: %s", stderr)
	}
	if e := mustEntry(t, data, number); e.State() != ledger.StateIncomplete {
		t.Fatalf("the claim must stay incomplete: %+v", e)
	}
	if list := mustRun(t, dir, env, "ledger"); !strings.Contains(list, "incomplete") {
		t.Errorf("ledger list: %s", list)
	}

	stdout := mustRun(t, dir, env, "run", "-fpdf")
	if !strings.Contains(stdout, "Resuming "+number) {
		t.Errorf("run must resume the claim: %s", stdout)
	}
	if e := mustEntry(t, data, number); e.State() != ledger.StateIssued || e.Claim.Date != todayISO() {
		t.Errorf("resumed entry: %+v", e)
	}
	if len(readLedger(t, data).Entries()) != 1 {
		t.Error("resuming must not claim another number")
	}

	// A second definition fails the same way and is voided instead.
	writeDefinition(t, data, "consulting", "customer: acme\nitems:\n  - product: consulting\n    quantity: 2\n")
	mustFail(t, dir, broken, "issue", "consulting")
	second := num("inv", 2)
	if _, stderr := mustFail(t, dir, env, "void", second); !strings.Contains(stderr, "a reason is required") {
		t.Errorf("void without reason: %s", stderr)
	}
	mustRun(t, dir, env, "void", second, "--reason", "definition was wrong")
	if _, stderr := mustFail(t, dir, env, "void", number, "--reason", "x"); !strings.Contains(stderr, "cannot be voided") {
		t.Errorf("voiding an issued number: %s", stderr)
	}
	// The void number is never handed out again.
	mustRun(t, dir, env, "issue", "-fpdf", "consulting")
	if e := mustEntry(t, data, num("inv", 3)); e.Claim.Definition != "consulting" {
		t.Errorf("after a void: %+v", e.Claim)
	}
}

// ============================================================
// Recurring invoices and the daily run
// ============================================================

func monthStart(offset int) time.Time {
	now := time.Now()
	return time.Date(now.Year(), now.Month()+time.Month(offset), 1, 0, 0, 0, 0, time.Local)
}

func recurringDefinition(start, end time.Time, quantity int) string {
	return fmt.Sprintf(`
customer: acme
invoice:
  due_days: 14
items:
  - product: hosting
    quantity: %d
schedule:
  every: month
  on: 1
  start: "%s"
  end: "%s"
`, quantity, start.Format("2006-01-02"), end.Format("2006-01-02"))
}

func TestCLIRecurringApproveAndBill(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	start, end := monthStart(-2), monthStart(0)
	writeDefinition(t, data, "hosting", recurringDefinition(start, end, 1))

	// Not approved: the run leaves it alone and says so.
	if stdout := mustRun(t, dir, env, "run", "-fpdf"); !strings.Contains(stdout, "Not issued yet: hosting") {
		t.Errorf("an unapproved definition must be reported: %s", stdout)
	}
	if countOut(t, data, "*.pdf") != 0 {
		t.Fatal("an unapproved definition must not be billed")
	}

	dry := mustRun(t, dir, env, "issue", "-fpdf", "--dry-run", "hosting")
	if !strings.Contains(dry, "Would approve hosting") || !strings.Contains(dry, "Would issue invoice "+num("inv", 3)) {
		t.Errorf("dry run: %s", dry)
	}
	if countOut(t, data, "*.pdf") != 0 || readLedger(t, data).LatestApproval("hosting") != nil {
		t.Fatal("a dry run must not write")
	}

	stdout := mustRun(t, dir, env, "issue", "-fpdf", "hosting")
	if !strings.Contains(stdout, "Approved hosting") {
		t.Errorf("approval: %s", stdout)
	}
	// Three periods, oldest first, all dated today.
	for i, period := range []time.Time{monthStart(-2), monthStart(-1), monthStart(0)} {
		e := mustEntry(t, data, num("inv", i+1))
		if e.Claim.Period != period.Format("2006-01") || e.Claim.Date != todayISO() || e.State() != ledger.StateIssued {
			t.Errorf("period %d: %+v", i, e.Claim)
		}
		snapshot := readFile(t, outFile(t, data, "*"+num("inv", i+1)+".yaml"))
		if !strings.Contains(snapshot, "period: "+period.Format("2006-01")) {
			t.Errorf("snapshot of %s lacks its period", num("inv", i+1))
		}
	}

	// Idempotent.
	mustRun(t, dir, env, "run", "-fpdf")
	if countOut(t, data, "*.pdf") != 3 {
		t.Fatalf("a second run must not bill again")
	}

	// An edit is not billed until it is approved.
	writeDefinition(t, data, "hosting", recurringDefinition(start, monthStart(1), 2))
	_, stderr, _ := runEnv(t, dir, env, "run", "-fpdf")
	if !strings.Contains(stderr, "hosting has unapproved changes") {
		t.Errorf("the run must report the unapproved edit: %s", stderr)
	}
	stdout = mustRun(t, dir, env, "issue", "-fpdf", "hosting")
	if !strings.Contains(stdout, "+     quantity: 2") || !strings.Contains(stdout, "Nothing due for hosting yet") {
		t.Errorf("re-approval must show the change: %s", stdout)
	}
	if n := len(readLedger(t, data).Entries()); n != 3 {
		t.Errorf("no period was due after the re-approval, got %d entries", n)
	}
}

// A start date in the future yields nothing — and terminates.
func TestCLIRecurringFutureStart(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "later", recurringDefinition(monthStart(13), monthStart(20), 1))
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binPath, "issue", "-fpdf", "later")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatal("issue did not terminate for a start date in the future")
	}
	if err != nil || !strings.Contains(string(out), "Nothing due for later yet") {
		t.Errorf("future start: %v\n%s", err, out)
	}
	mustRun(t, dir, env, "run", "-fpdf")
	if countOut(t, data, "*.pdf") != 0 {
		t.Error("nothing is due before the start date")
	}
}

func TestCLIRunReportsMissingFiles(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "hosting", hostingInvoice)
	mustRun(t, dir, env, "issue", "-fpdf", "hosting")
	if err := os.Remove(outFile(t, data, "*.pdf")); err != nil {
		t.Fatal(err)
	}
	if _, stderr := mustFail(t, dir, env, "run", "-fpdf"); !strings.Contains(stderr, "is missing from") {
		t.Errorf("a missing PDF must fail the run: %s", stderr)
	}
}

// ============================================================
// The ledger commands
// ============================================================

func TestCLILedgerListAndVerify(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "hosting", hostingInvoice)
	writeDefinition(t, data, "offer", "kind: offer\ncustomer: acme\nitems:\n  - product: consulting\n")
	mustRun(t, dir, env, "issue", "-fpdf", "hosting", "offer")

	list := mustRun(t, dir, env, "ledger")
	for _, want := range []string{num("inv", 1), num("off", 1), "issued", "hosting"} {
		if !strings.Contains(list, want) {
			t.Errorf("ledger list lacks %q:\n%s", want, list)
		}
	}
	if only := mustRun(t, dir, env, "ledger", "--kind", "offer"); strings.Contains(only, num("inv", 1)) {
		t.Errorf("--kind offer lists an invoice:\n%s", only)
	}
	mustRun(t, dir, env, "ledger", "verify")

	pdf := outFile(t, data, "*_Rechnung_*.pdf")
	if err := os.WriteFile(pdf, []byte("%PDF tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, stderr := mustFail(t, dir, env, "ledger", "verify"); !strings.Contains(stderr, "changed since it was issued") {
		t.Errorf("a changed PDF: %s", stderr)
	}
}

// ledger import takes an old snapshot archive into the ledger once,
// under its existing numbers, without mailing anything again.
func TestCLILedgerImport(t *testing.T) {
	dir, data, env := setupDataDir(t)
	year := time.Now().Year()
	legacy := func(name, number, extra string) {
		t.Helper()
		base := filepath.Join(data, "out", name)
		content := fmt.Sprintf("invoice:\n  number: %q\n  date: \"%d-11-01\"\n%s", number, year, extra)
		if err := os.WriteFile(base+".yaml", []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(base+".pdf", []byte("%PDF legacy "+number), 0600); err != nil {
			t.Fatal(err)
		}
	}
	legacy("a", fmt.Sprintf("%d-027", year), "document: invoice\n")
	legacy("b", fmt.Sprintf("%d-028", year), "document: quote\n")
	legacy("c", fmt.Sprintf("%d-029", year), "document: invoice\nmail: true\nrecurring:\n  definition: hosting\n  period: "+fmt.Sprintf("%d-11", year)+"\n")
	// The one-off definition still carries its hand-written number.
	writeDefinition(t, data, "oneoff", fmt.Sprintf("customer: acme\ninvoice:\n  number: %d-027\nitems:\n  - product: hosting\n", year))
	writeDefinition(t, data, "hosting", recurringDefinition(monthStart(-1), monthStart(-1), 1))

	stdout := mustRun(t, dir, env, "ledger", "import")
	if !strings.Contains(stdout, "Imported 3 document(s)") || !strings.Contains(stdout, "Approved hosting as it is") {
		t.Errorf("import: %s", stdout)
	}
	l := readLedger(t, data)
	oneoff, _ := l.Lookup(fmt.Sprintf("%d-027", year))
	quote, _ := l.Lookup(fmt.Sprintf("%d-028", year))
	rec, _ := l.Lookup(fmt.Sprintf("%d-029", year))
	if oneoff == nil || oneoff.Claim.Definition != "oneoff" || quote == nil || quote.Claim.Kind != ledger.KindOffer ||
		rec == nil || rec.Claim.Period != fmt.Sprintf("%d-11", year) || rec.DeliveryPending() {
		t.Fatalf("imported entries: %+v %+v %+v", oneoff, quote, rec)
	}
	if again := mustRun(t, dir, env, "ledger", "import"); !strings.Contains(again, "Imported 0 document(s)") {
		t.Errorf("a repeated import: %s", again)
	}
	mustRun(t, dir, env, "ledger", "verify")
	// The imported numbers count: the next invoice continues after 029.
	writeDefinition(t, data, "new", "customer: acme\nitems:\n  - product: consulting\n")
	if requireFontsOK() {
		mustRun(t, dir, env, "issue", "-fpdf", "new")
		mustEntry(t, data, num("inv", 30))
	}
}

func TestCLILedgerImportRefusesDuplicates(t *testing.T) {
	dir, data, env := setupDataDir(t)
	for _, name := range []string{"first", "second"} {
		if err := os.WriteFile(filepath.Join(data, "out", name+".yaml"), []byte("invoice:\n  number: \"2026-001\"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	_, stderr := mustFail(t, dir, env, "ledger", "import")
	if !strings.Contains(stderr, "the same number is in 2 snapshots") || !strings.Contains(stderr, "nothing was imported") {
		t.Errorf("duplicates: %s", stderr)
	}
	if len(readLedger(t, data).Entries()) != 0 {
		t.Error("nothing may be imported")
	}
}

func requireFontsOK() bool {
	_, _, err := config.FindFonts(&config.Config{})
	return err == nil
}

// ============================================================
// Dates of service
// ============================================================

func TestCLIItemDates(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	appendCompany(t, data, "zugferd: true\n")
	writeDefinition(t, data, "dated", `
customer: acme
items:
  - product: consulting
    quantity: 3
    date: "2026-12-03"
  - product: hosting
    date: "2026-11"
  - description: Server migration
    quantity: 1
    price: 800
    from: "2026-11-16"
    to: "2026-12-04"
`)
	mustRun(t, dir, env, "issue", "-fpdf", "-html", "dated")
	first := num("inv", 1)
	html := readFile(t, outFile(t, data, "*"+first+".html"))
	for _, want := range []string{"Leistungsdatum: 03.12.2026", "Leistungszeitraum: 01.11.2026 – 30.11.2026", "Leistungszeitraum: 16.11.2026 – 04.12.2026"} {
		if !strings.Contains(html, want) {
			t.Errorf("HTML lacks %q", want)
		}
	}
	if strings.Contains(html, "Leistungsdatum entspricht Rechnungsdatum") {
		t.Error("with every item dated, no invoice-wide service note")
	}
	snapshot := readFile(t, outFile(t, data, "*"+first+".yaml"))
	for _, want := range []string{`date: "2026-12-03"`, `from: "2026-11-01"`, `to: "2026-11-30"`, `from: "2026-11-16"`} {
		if !strings.Contains(snapshot, want) {
			t.Errorf("snapshot lacks %q:\n%s", want, snapshot)
		}
	}
	xml := strings.Join(strings.Fields(readFile(t, outFile(t, data, "*"+first+"_factur-x.xml"))), " ")
	if !strings.Contains(xml, "<ram:ApplicableHeaderTradeDelivery/>") || !strings.Contains(xml, ">20261101<") || !strings.Contains(xml, ">20261204<") {
		t.Errorf("the e-invoice must carry the invoice period 2026-11-01..2026-12-04:\n%s", xml)
	}

	// Undated items: the invoice date is the date of service, said on
	// the PDF and given as the delivery date in the XML.
	writeDefinition(t, data, "undated", hostingInvoice)
	mustRun(t, dir, env, "issue", "-fpdf", "-html", "undated")
	second := num("inv", 2)
	if html := readFile(t, outFile(t, data, "*"+second+".html")); !strings.Contains(html, "Leistungsdatum entspricht Rechnungsdatum.") {
		t.Error("an undated invoice states the time of supply")
	}
	xml = readFile(t, outFile(t, data, "*"+second+"_factur-x.xml"))
	if !strings.Contains(xml, "<ram:ActualDeliverySupplyChainEvent>") || !strings.Contains(xml, ">"+time.Now().Format("20060102")+"<") {
		t.Errorf("the delivery date of an undated invoice is the issue date:\n%s", xml)
	}

	writeDefinition(t, data, "bad-dates", `
customer: acme
items:
  - product: hosting
    date: "2026-13-45"
  - product: hosting
    from: "2026-12-01"
  - product: hosting
    from: "2026-12-05"
    to: "2026-12-01"
  - product: hosting
    date: "2026-12-01"
    from: "2026-12-01"
    to: "2026-12-02"
`)
	_, stderr := mustFail(t, dir, env, "issue", "-fpdf", "bad-dates")
	for _, want := range []string{"items[1].date", "items[2]: from and to must both be dates", "items[3]: to 2026-12-01 is before from", "items[4]: set either date or from/to"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr lacks %q: %s", want, stderr)
		}
	}
}

// The items of a recurring invoice cover the billing period — or, with
// arrears, the period before.
func TestCLIRecurringServicePeriods(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	last := monthStart(-1)
	writeDefinition(t, data, "advance", recurringDefinition(last, last, 1))
	writeDefinition(t, data, "arrears", strings.Replace(recurringDefinition(last, last, 1), "schedule:\n", "schedule:\n  arrears: true\n", 1))
	mustRun(t, dir, env, "issue", "-fpdf", "advance", "arrears")
	for i, month := range []time.Time{last, monthStart(-2)} {
		snapshot := readFile(t, outFile(t, data, "*"+num("inv", i+1)+".yaml"))
		from, to := month.Format("2006-01-02"), month.AddDate(0, 1, -1).Format("2006-01-02")
		if !strings.Contains(snapshot, `from: "`+from+`"`) || !strings.Contains(snapshot, `to: "`+to+`"`) {
			t.Errorf("%s must cover %s..%s:\n%s", num("inv", i+1), from, to, snapshot)
		}
	}
}

// --pending issues every definition that was never issued, in id order.
func TestCLIIssuePending(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "hosting", hostingInvoice)
	writeDefinition(t, data, "offer", "kind: offer\ncustomer: acme\nitems:\n  - product: consulting\n")
	writeDefinition(t, data, "later", recurringDefinition(monthStart(0), monthStart(0), 1))

	dry := mustRun(t, dir, env, "issue", "-fpdf", "--dry-run", "--pending")
	for _, want := range []string{
		"Would issue invoice " + num("inv", 1) + " for hosting",
		"Would approve later",
		"Would issue invoice " + num("inv", 2) + " for later, period " + monthStart(0).Format("2006-01"),
		"Would issue offer " + num("off", 1) + " for offer",
	} {
		if !strings.Contains(dry, want) {
			t.Errorf("dry run lacks %q:\n%s", want, dry)
		}
	}
	if len(readLedger(t, data).Entries()) != 0 || countOut(t, data, "*.pdf") != 0 {
		t.Fatal("a dry run must not write")
	}

	mustRun(t, dir, env, "issue", "-fpdf", "--pending")
	l := readLedger(t, data)
	if n := len(l.Entries()); n != 3 {
		t.Fatalf("expected 3 documents, got %d", n)
	}
	if e := mustEntry(t, data, num("inv", 1)); e.Claim.Definition != "hosting" {
		t.Errorf("hosting: %+v", e.Claim)
	}
	if e := mustEntry(t, data, num("inv", 2)); e.Claim.Period != monthStart(0).Format("2006-01") {
		t.Errorf("the recurring definition must be billed: %+v", e.Claim)
	}
	if e := mustEntry(t, data, num("off", 1)); e.Claim.Kind != ledger.KindOffer {
		t.Errorf("offer: %+v", e.Claim)
	}

	if again := mustRun(t, dir, env, "issue", "-fpdf", "--pending"); !strings.Contains(again, "Nothing to issue") {
		t.Errorf("a second --pending must find nothing: %s", again)
	}
	if _, stderr := mustFail(t, dir, env, "issue", "--pending", "hosting"); !strings.Contains(stderr, "--pending takes no definitions") {
		t.Errorf("--pending with a definition: %s", stderr)
	}
}
