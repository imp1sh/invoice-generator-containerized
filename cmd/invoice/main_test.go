package main

// End-to-end tests that build the actual CLI binary and exercise it as a
// subprocess. This is the only reliable way to test a command that calls
// os.Exit() on error paths.

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/pdfcpu/pdfcpu/pkg/api"
	"github.com/pdfcpu/pdfcpu/pkg/pdfcpu/model"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/render"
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
// TTF font is installed. Any other generation failure must fail the test,
// not hide behind a skip.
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

func TestCLIHelp(t *testing.T) {
	dir := t.TempDir()
	stdout, _, code := run(t, dir, "help")
	if code != 0 {
		t.Fatalf("help exited with code %d", code)
	}
	if !strings.Contains(stdout, "USAGE") || !strings.Contains(stdout, "invoice quote") {
		t.Errorf("help output missing expected content: %s", stdout)
	}
}

func TestCLINoArgsShowsHelpAndFails(t *testing.T) {
	dir := t.TempDir()
	stdout, _, code := run(t, dir)
	if code == 0 {
		t.Error("expected non-zero exit code when called with no arguments")
	}
	if !strings.Contains(stdout, "USAGE") {
		t.Error("expected help text on stdout when called with no arguments")
	}
}

func TestCLIVersion(t *testing.T) {
	dir := t.TempDir()
	stdout, _, code := run(t, dir, "version")
	if code != 0 {
		t.Fatalf("version exited with code %d", code)
	}
	if !strings.Contains(stdout, "invoice ") {
		t.Errorf("unexpected version output: %s", stdout)
	}
}

func TestCLIInitAndGenerateInvoice(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()

	initConfigs(t, dir, "company", "invoice")

	stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "invoice.yaml")
	if code != 0 {
		t.Fatalf("generate invoice failed: %s / %s", stdout, stderr)
	}
	if !strings.Contains(stdout, "Invoice created") {
		t.Errorf("unexpected output: %s", stdout)
	}

	matches, _ := filepath.Glob(filepath.Join(dir, "*Rechnung*.pdf"))
	if len(matches) != 1 {
		t.Fatalf("expected exactly one generated PDF, found %v", matches)
	}
	info, err := os.Stat(matches[0])
	if err != nil || info.Size() < 100 {
		t.Errorf("generated PDF missing or too small: %v, size=%v", err, info)
	}
}

func TestCLIInitAndGenerateQuote(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()

	initConfigs(t, dir, "company", "quote")

	stdout, stderr, code := run(t, dir, "quote", "-company", "company.yaml", "-fpdf", "quote.yaml")
	if code != 0 {
		t.Fatalf("generate quote failed: %s / %s", stdout, stderr)
	}
	if !strings.Contains(stdout, "Quote created") {
		t.Errorf("unexpected output: %s", stdout)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "*Angebot*.pdf"))
	if len(matches) != 1 {
		t.Fatalf("expected exactly one generated quote PDF, found %v", matches)
	}
}

func TestCLIQuoteRejectsZugferd(t *testing.T) {
	dir := t.TempDir()
	initConfigs(t, dir, "company", "quote")

	_, stderr, code := run(t, dir, "quote", "-zugferd", "-company", "company.yaml", "quote.yaml")
	if code == 0 {
		t.Error("expected non-zero exit when combining -zugferd with a quote")
	}
	if !strings.Contains(stderr, "zugferd") {
		t.Errorf("expected error mentioning zugferd, got: %s", stderr)
	}
}

func TestCLILocalOverrideTakesPrecedence(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company", "invoice")

	// Real, untracked override with a different company name.
	err := os.WriteFile(filepath.Join(dir, "company.local.yaml"), []byte(`
company:
  name: "Overridden GmbH"
`), 0600)
	if err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "-html", "invoice.yaml")
	if code != 0 {
		t.Fatalf("generate invoice failed: %s / %s", stdout, stderr)
	}
	if !strings.Contains(stdout, "Using local override") {
		t.Errorf("expected CLI to report using the local override, got: %s", stdout)
	}

	matches, _ := filepath.Glob(filepath.Join(dir, "*Rechnung*.html"))
	if len(matches) != 1 {
		t.Fatalf("expected exactly one generated HTML file, found %v", matches)
	}
	html, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatalf("could not read generated HTML: %v", err)
	}
	if !strings.Contains(string(html), "Overridden GmbH") {
		t.Error("expected rendered invoice to use the company name from the local override")
	}
}

func TestCLIInitPaperless(t *testing.T) {
	dir := t.TempDir()
	stdout, stderr, code := run(t, dir, "init", "paperless")
	if code != 0 {
		t.Fatalf("init paperless failed: %s / %s", stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "paperless.yaml")); err != nil {
		t.Errorf("expected paperless.yaml to be created: %v", err)
	}
}

func TestCLIPaperlessUpload(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company", "invoice")

	var uploaded bool
	mux := http.NewServeMux()
	mux.HandleFunc("/api/tags/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			body, _ := json.Marshal(map[string]int{"id": 1})
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(body)
			return
		}
		_, _ = w.Write([]byte(`{"count":0,"results":[]}`))
	})
	mux.HandleFunc("/api/documents/post_document/", func(w http.ResponseWriter, r *http.Request) {
		uploaded = true
		w.WriteHeader(http.StatusOK)
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	paperlessYAML := "url: \"" + server.URL + "\"\napi_key: \"test-key\"\ntags:\n  - \"Invoices\"\n"
	if err := os.WriteFile(filepath.Join(dir, "paperless.yaml"), []byte(paperlessYAML), 0600); err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "-paperless", "invoice.yaml")
	if code != 0 {
		t.Fatalf("generate invoice failed: %s / %s", stdout, stderr)
	}
	if !uploaded {
		t.Errorf("expected the generated PDF to be uploaded to the fake Paperless server, stdout=%s stderr=%s", stdout, stderr)
	}
	if !strings.Contains(stdout, "Uploaded to Paperless") {
		t.Errorf("expected CLI to report the upload, got: %s", stdout)
	}
}

func TestCLIRejectsPathTraversalInInvoiceNumber(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company")

	malicious := `
language: "en"
customer:
  name: "Client GmbH"
invoice:
  number: "../../evil"
  date: "01.03.2026"
items:
  - description: "Work"
    quantity: 1
    price: 10.0
`
	if err := os.WriteFile(filepath.Join(dir, "invoice.yaml"), []byte(malicious), 0600); err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "invoice.yaml")
	if code != 0 {
		t.Fatalf("generate invoice failed: %s / %s", stdout, stderr)
	}

	// The output must stay inside dir — no file should have been written
	// to a parent directory.
	parent := filepath.Dir(dir)
	entries, _ := os.ReadDir(parent)
	for _, e := range entries {
		if strings.Contains(e.Name(), "evil") {
			t.Errorf("path traversal via invoice number escaped the output directory: %s", e.Name())
		}
	}
}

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
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	pdfCtx, err := api.ReadAndValidate(t.Context(), f, model.NewStatelessConfiguration())
	if err != nil {
		t.Fatal(err)
	}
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

func TestCLIZugferdKeepsHTMLTemplateRenderer(t *testing.T) {
	if render.FindChrome() == "" {
		t.Skip("Chrome is not available")
	}
	dir := t.TempDir()
	initConfigs(t, dir, "company", "invoice")
	custom := filepath.Join(dir, "custom.html")
	if err := os.WriteFile(custom, []byte(`<html><body>HTML TEMPLATE {{.CompanyName}}</body></html>`), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "zugferd.pdf")
	arg := out
	if runtime.GOOS != "windows" {
		// The OS resolves "ro/link/.." through the symlink to dir/a, while
		// lexical cleaning gives the read-only ro: every step must agree
		// with the OS. Not filepath.Join, which would clean the path first.
		ro := filepath.Join(dir, "ro")
		for _, d := range []string{filepath.Join(dir, "a", "b"), ro} {
			if err := os.MkdirAll(d, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(filepath.Join(dir, "a", "b"), filepath.Join(ro, "link")); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(ro, 0500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(ro, 0700) })
		arg = filepath.Join(ro, "link") + "/../zugferd.pdf"
		out = filepath.Join(dir, "a", "zugferd.pdf")
	}
	stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-zugferd", "-t", custom, "-o", arg, "invoice.yaml")
	if code != 0 {
		t.Fatalf("ZUGFeRD generation failed: %s / %s", stdout, stderr)
	}
	if !strings.Contains(stdout, "rendered via HTML template + Chrome") {
		t.Fatalf("expected HTML renderer with ZUGFeRD, got: %s", stdout)
	}
	pdfCtx := readFacturXPDF(t, out)
	catalog, err := pdfCtx.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	// Chrome 154+ tags PDFs unless told not to, which bloats invoices.
	if _, tagged := catalog.Find("StructTreeRoot"); tagged {
		t.Fatal("Chrome output must stay an untagged PDF")
	}
}

func TestCLIChromeFailureIsAnError(t *testing.T) {
	// An existing executable that is not Chrome makes the browser fail to
	// start. Only a missing browser may fall back to fpdf; a real Chrome
	// failure must not silently swap the layout.
	t.Setenv("INVOICE_CHROME", binPath)
	dir := t.TempDir()
	initConfigs(t, dir, "company", "invoice")
	// Output of an earlier run for the same invoice number.
	previous := map[string]string{"x.pdf": "previous PDF", "x_factur-x.xml": "<previous/>"}
	for name, content := range previous {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "x.pdf")
	stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-zugferd", "-o", out, "invoice.yaml")
	if code != 1 || !strings.Contains(stderr, "rendering PDF via Chrome failed") {
		t.Fatalf("expected exit 1 with the Chrome error, got %d: %s / %s", code, stdout, stderr)
	}
	if strings.Contains(stderr, "Falling back to built-in renderer") {
		t.Fatalf("a failing Chrome must not fall back to fpdf: %s", stderr)
	}
	// A failed run keeps the earlier output and leaves no staging files.
	for name, content := range previous {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != content {
			t.Errorf("failed run changed %s: %q, %v", name, got, err)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	// company.yaml, invoice.yaml, .gitignore (from init), customers/ and
	// products/ (scaffolded by init invoice) and the two outputs.
	if len(entries) != 7 {
		t.Errorf("failed run left extra files: %v", entries)
	}
}

func TestCLIOutputsAreOwnerOnlyOnRerun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permission bits")
	}
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company", "invoice")
	// Files left by an earlier run, or created under a loose umask. The
	// chmod matters: WriteFile applies the umask, and under 077 the files
	// would already be 0600, so the test would pass without checking.
	outputs := []string{"x.pdf", "x.html", "x_factur-x.xml"}
	for _, name := range outputs {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, name), 0644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "x.pdf")
	if stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "-zugferd", "-html", "-o", out, "invoice.yaml"); code != 0 {
		t.Fatalf("generation failed: %s / %s", stdout, stderr)
	}
	for _, name := range outputs {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if perm := info.Mode().Perm(); perm != 0600 {
			t.Errorf("%s has mode %o, want 600: it contains customer data", name, perm)
		}
	}
}

func TestCLIOutputThroughSymlinkUpdatesTarget(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need extra privileges on Windows")
	}
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company", "invoice")
	target := filepath.Join(dir, "archive.pdf")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "latest.pdf")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "-zugferd", "-o", link, "invoice.yaml"); code != 0 {
		t.Fatalf("generation failed: %s / %s", stdout, stderr)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the run replaced the symlink (err: %v)", err)
	}
	readFacturXPDF(t, target)
}

func TestCLISidecarsNeverOverwriteThePDF(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company", "invoice")
	// Only ".pdf" is stripped for sidecar names: "x.HTML" gets "x.HTML.html",
	// and the dotted numbers below keep sidecars of their own.
	for _, out := range []string{"x.HTML", "Rechnung 2026.001", "Rechnung 2026.002"} {
		if stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "-zugferd", "-html", "-o", out, "invoice.yaml"); code != 0 {
			t.Fatalf("%s: generation failed: %s / %s", out, stdout, stderr)
		}
		pdf, err := os.ReadFile(filepath.Join(dir, out))
		if err != nil || !strings.HasPrefix(string(pdf), "%PDF") {
			t.Fatalf("%s is not the PDF (err %v)", out, err)
		}
		for _, sidecar := range []string{out + ".html", out + "_factur-x.xml"} {
			if _, err := os.Stat(filepath.Join(dir, sidecar)); err != nil {
				t.Errorf("missing sidecar: %v", err)
			}
		}
	}
}

func TestCLIInitHonorsLangAfterSubcommand(t *testing.T) {
	dir := t.TempDir()
	if _, stderr, code := run(t, dir, "init", "company", "--lang", "en"); code != 0 {
		t.Fatalf("init company failed: %s", stderr)
	}
	data, err := os.ReadFile(filepath.Join(dir, "company.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `language: "en"`) {
		t.Error("--lang after the subcommand was ignored")
	}
}

func TestCLIFlagsAfterConfigFileAndZugferdWithFpdf(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company", "invoice")
	out := filepath.Join(dir, "x.pdf")

	// Flags after the positional argument, as the help documents.
	stdout, stderr, code := run(t, dir, "invoice.yaml", "-company", "company.yaml", "-fpdf", "-zugferd", "-o", out)
	if code != 0 {
		t.Fatalf("generation failed: %s / %s", stdout, stderr)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatalf("-o after the config file was ignored: %v", err)
	}
	// The built-in renderer gets the same Factur-X embedding as Chrome.
	readFacturXPDF(t, out)
}

func TestCLIRejectsExtraArguments(t *testing.T) {
	dir := t.TempDir()
	_, stderr, code := run(t, dir, "a.yaml", "b.yaml")
	if code == 0 || !strings.Contains(stderr, "expected one config file") {
		t.Errorf("expected an error for two config files, got code=%d stderr=%s", code, stderr)
	}
}

func TestCLILangFlagKeepsTheConfigsDateOrder(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company")
	// A French file writes dd/mm/yyyy; -lang en must not read 05/03 as 3 May.
	fr := "language: \"fr\"\ncustomer:\n  name: \"Client SARL\"\ninvoice:\n  number: \"F-1\"\n  date: \"05/03/2026\"\n  due_date: \"20/03/2026\"\nitems:\n  - description: \"Work\"\n    quantity: 1\n    price: 10\n"
	if err := os.WriteFile(filepath.Join(dir, "facture.yaml"), []byte(fr), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "f.pdf")
	if stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "-zugferd", "-lang", "en", "-o", out, "facture.yaml"); code != 0 {
		t.Fatalf("generation failed: %s / %s", stdout, stderr)
	}
	xml, err := os.ReadFile(filepath.Join(dir, "f_factur-x.xml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{">20260305<", ">20260320<"} {
		if !strings.Contains(string(xml), want) {
			t.Errorf("XML lacks date %s", want)
		}
	}
}

func TestParseInterspersedDoubleDash(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	out := fs.String("o", "", "")
	pos := parseInterspersed(fs, []string{"-o", "x.pdf", "--", "-a.yaml", "-o", "y"})
	if *out != "x.pdf" || strings.Join(pos, " ") != "-a.yaml -o y" {
		t.Errorf("o=%q positional=%q", *out, pos)
	}
}

func TestCLIInitCreatesGitignoreForLocalOverrides(t *testing.T) {
	dir := t.TempDir()
	initConfigs(t, dir, "paperless")
	data, err := os.ReadFile(filepath.Join(dir, ".gitignore"))
	if err != nil || !strings.Contains(string(data), "*.local.yaml") {
		t.Fatalf(".gitignore = %q, %v", data, err)
	}
}

func TestCLIReverseChargeInvoice(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()
	initConfigs(t, dir, "company")
	inv := "language: \"de\"\nvat:\n  reverse_charge: true\ncustomer:\n  name: \"Google Commerce Limited\"\n  address: \"Gordon House, Barrow Street\"\n  zip: \"D04 E5W5\"\n  city: \"Dublin 4\"\n  country: \"IE\"\n  vat_id: \"IE9825613N\"\ninvoice:\n  number: \"RC-1\"\n  date: \"30.11.2026\"\n  due_date: \"14.12.2026\"\nitems:\n  - description: \"App-Verkäufe November 2026\"\n    quantity: 1\n    price: 2.53\n"
	if err := os.WriteFile(filepath.Join(dir, "rc.yaml"), []byte(inv), 0600); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, "rc.pdf")
	if stdout, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "-zugferd", "-html", "-o", out, "rc.yaml"); code != 0 {
		t.Fatalf("generation failed: %s / %s", stdout, stderr)
	}
	html, err := os.ReadFile(filepath.Join(dir, "rc.html"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(html), "Steuerschuldnerschaft des Leistungsempfängers") || strings.Contains(string(html), "Steuer (19%)") {
		t.Error("reverse charge invoice must carry the note and no VAT")
	}
}

// ============================================================
// Container workflow: data directory, references, run-due
// ============================================================

// setupDataDir builds the mounted /data volume layout: company.yaml,
// customers/acme.yaml, products/hosting.yaml and an empty out/.
func setupDataDir(t *testing.T) (dir, data string) {
	t.Helper()
	dir = t.TempDir()
	data = filepath.Join(dir, "data")
	for sub := range map[string]struct{}{"customers": {}, "products": {}, "invoices": {}, "out": {}} {
		if err := os.MkdirAll(filepath.Join(data, sub), 0750); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"company.yaml": `
company:
  name: Test GmbH
  vat_id: DE123456789
vat:
  liable: true
  rate: 19.0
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
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(data, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir, data
}

func TestCLIGenerateFromDataDir(t *testing.T) {
	requireFonts(t)
	dir, data := setupDataDir(t)

	definition := `
customer: acme
invoice:
  number: 2026-001
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
    comment: "January 2026"
`
	if err := os.WriteFile(filepath.Join(data, "invoices", "2026-03-acme.yaml"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}

	// INVOICE_DATA_DIR points at the mounted volume: company, customers,
	// products and out all resolve below it, like in the container.
	env := []string{"INVOICE_DATA_DIR=" + data}
	stdout, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml"))
	if code != 0 {
		t.Fatalf("generate failed: %s / %s", stdout, stderr)
	}

	matches, _ := filepath.Glob(filepath.Join(data, "out", "*Rechnung*2026-001.pdf"))
	if len(matches) != 1 {
		t.Fatalf("expected the PDF in the out dir, found %v", matches)
	}

	// The resolved snapshot is written next to the PDF and pins the
	// referenced data: customer inlined, product inlined with the
	// comment as the details sub-line.
	snapshots, _ := filepath.Glob(filepath.Join(data, "out", "*2026-001.yaml"))
	if len(snapshots) != 1 {
		t.Fatalf("expected one snapshot next to the PDF, found %v", snapshots)
	}
	snapshot, err := os.ReadFile(snapshots[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"name: Acme Corp", "description: Managed Hosting", "details: January 2026", "due_days: 14"} {
		if !strings.Contains(string(snapshot), want) {
			t.Errorf("snapshot lacks %q:\n%s", want, snapshot)
		}
	}
}

func TestCLIGenerateFromSnapshotAfterProductChange(t *testing.T) {
	requireFonts(t)
	dir, data := setupDataDir(t)

	definition := `
customer: acme
invoice:
  number: 2026-001
  date: "2026-03-01"
items:
  - product: hosting
    quantity: 1
`
	if err := os.WriteFile(filepath.Join(data, "invoices", "2026-03-acme.yaml"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	env := []string{"INVOICE_DATA_DIR=" + data}
	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
		t.Fatal(stderr)
	}
	snapshots, _ := filepath.Glob(filepath.Join(data, "out", "*2026-001.yaml"))
	if len(snapshots) != 1 {
		t.Fatalf("snapshot not written: %v", snapshots)
	}

	// The product price changes; the snapshot must still re-render the
	// invoice as it was generated, with the original price.
	if err := os.WriteFile(filepath.Join(data, "products", "hosting.yaml"),
		[]byte("description: Managed Hosting\nunit: month\nprice: 99.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	snapshotRel, _ := filepath.Rel(dir, snapshots[0])
	if stdout, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", "-o", filepath.Join(dir, "re-rendered.pdf"), snapshotRel); code != 0 {
		t.Fatalf("re-render from snapshot failed: %s / %s", stdout, stderr)
	}
	if _, err := os.Stat(filepath.Join(dir, "re-rendered.pdf")); err != nil {
		t.Fatalf("re-render did not produce a PDF: %v", err)
	}

	// The re-render used the pinned price: the fresh snapshot of the
	// re-render carries 89, not the changed 99.
	reSnapshot, err := os.ReadFile(filepath.Join(dir, "re-rendered.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(reSnapshot), "price: 89") {
		t.Errorf("re-render must use the pinned product price:\n%s", reSnapshot)
	}
}

func TestCLIRunDue(t *testing.T) {
	requireFonts(t)
	dir, data := setupDataDir(t)

	// A recurring definition: monthly on the 1st, bounded to three
	// periods so the test is deterministic regardless of the date.
	definition := `
customer: acme
invoice:
  due_days: 14
items:
  - product: hosting
    quantity: 1
schedule:
  every: month
  on: 1
  start: "2026-01-01"
  end: "2026-03-01"
`
	if err := os.WriteFile(filepath.Join(data, "invoices", "2026-recurring.yaml"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	env := []string{"INVOICE_DATA_DIR=" + data}

	// Dry run: nothing is generated, all three periods are announced.
	stdout, stderr, code := runEnv(t, dir, env, "run-due", "--dry-run", "-fpdf")
	if code != 0 {
		t.Fatalf("run-due dry run failed: %s / %s", stdout, stderr)
	}
	for _, want := range []string{"2026-001", "2026-002", "2026-003", "2026-01", "2026-02", "2026-03"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("dry run output lacks %q: %s", want, stdout)
		}
	}
	pdfs, _ := filepath.Glob(filepath.Join(data, "out", "*.pdf"))
	if len(pdfs) != 0 {
		t.Fatalf("dry run wrote PDFs: %v", pdfs)
	}

	// Real run: three invoices, dated on each scheduled day, numbered
	// in period order.
	stdout, stderr, code = runEnv(t, dir, env, "run-due", "-fpdf")
	if code != 0 {
		t.Fatalf("run-due failed: %s / %s", stdout, stderr)
	}
	pdfs, _ = filepath.Glob(filepath.Join(data, "out", "*Rechnung*.pdf"))
	if len(pdfs) != 3 {
		t.Fatalf("expected 3 PDFs, found %v (%s)", pdfs, stdout)
	}

	type snapshot struct {
		number, date, period string
	}
	want := []snapshot{
		{"2026-001", "2026-01-01", "2026-01"},
		{"2026-002", "2026-02-01", "2026-02"},
		{"2026-003", "2026-03-01", "2026-03"},
	}
	for _, w := range want {
		matches, _ := filepath.Glob(filepath.Join(data, "out", fmt.Sprintf("*%s.yaml", w.number)))
		if len(matches) != 1 {
			t.Errorf("snapshot %s not found: %v", w.number, matches)
			continue
		}
		content, err := os.ReadFile(matches[0])
		if err != nil {
			t.Fatal(err)
		}
		text := string(content)
		if !strings.Contains(text, "date: \""+w.date+"\"") {
			t.Errorf("%s: invoice not dated %s:\n%s", w.number, w.date, text)
		}
		if !strings.Contains(text, "period: "+w.period) {
			t.Errorf("%s: wrong period provenance:\n%s", w.number, text)
		}
		if !strings.Contains(text, "due_date: \"2026-01-15\"") && w.number == "2026-001" {
			t.Errorf("%s: due_days not applied:\n%s", w.number, text)
		}
	}

	// Idempotent: a rerun finds nothing to do and writes nothing.
	stdout, stderr, code = runEnv(t, dir, env, "run-due", "-fpdf")
	if code != 0 {
		t.Fatalf("run-due rerun failed: %s / %s", stdout, stderr)
	}
	if !strings.Contains(stdout, "Nothing due.") {
		t.Errorf("rerun must find nothing due: %s", stdout)
	}
	pdfs, _ = filepath.Glob(filepath.Join(data, "out", "*Rechnung*.pdf"))
	if len(pdfs) != 3 {
		t.Fatalf("rerun generated additional PDFs: %v", pdfs)
	}
}

func TestCLIRunDueSkipsManuallyGeneratedPeriod(t *testing.T) {
	requireFonts(t)
	dir, data := setupDataDir(t)

	// One recurring definition; the February invoice is generated
	// manually with an explicit number before run-due ever runs.
	definition := `
customer: acme
invoice:
  number: 2026-002
  date: "2026-02-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
schedule:
  every: month
  on: 1
  start: "2026-01-01"
  end: "2026-03-01"
`
	if err := os.WriteFile(filepath.Join(data, "invoices", "2026-recurring.yaml"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	env := []string{"INVOICE_DATA_DIR=" + data}

	stdout, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-recurring.yaml"))
	if code != 0 {
		t.Fatalf("manual generate failed: %s / %s", stdout, stderr)
	}
	manualSnapshots, _ := filepath.Glob(filepath.Join(data, "out", "*2026-002.yaml"))
	if len(manualSnapshots) != 1 {
		t.Fatalf("manual snapshot missing: %v", manualSnapshots)
	}
	manualSnapshot, err := os.ReadFile(manualSnapshots[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(manualSnapshot), "period: 2026-02") {
		t.Errorf("manual generate must mark the billing period:\n%s", manualSnapshot)
	}

	// run-due invoices January and March, but not the manually
	// generated February. The manual invoice took 2026-002, so the
	// run-due numbers continue with 2026-003 (January) and
	// 2026-004 (March).
	stdout, stderr, code = runEnv(t, dir, env, "run-due", "-fpdf")
	if code != 0 {
		t.Fatalf("run-due failed: %s / %s", stdout, stderr)
	}
	pdfs, _ := filepath.Glob(filepath.Join(data, "out", "*Rechnung*.pdf"))
	if len(pdfs) != 3 {
		t.Fatalf("expected manual + 2 generated PDFs, found %v (%s)", pdfs, stdout)
	}
	for _, number := range []string{"2026-003", "2026-004"} {
		matches, _ := filepath.Glob(filepath.Join(data, "out", fmt.Sprintf("*%s.yaml", number)))
		if len(matches) != 1 {
			t.Errorf("snapshot %s missing: %v", number, matches)
		}
	}
	// The manually generated February was not duplicated: the 2026-02
	// period exists exactly once in the out dir.
	snaps, _ := filepath.Glob(filepath.Join(data, "out", "*.yaml"))
	if len(snaps) != 3 {
		t.Fatalf("expected exactly 3 snapshots, found %v", snaps)
	}
}

// ============================================================
// Mount layouts and reference keys
// ============================================================

// TestCLIDedicatedMounts proves the dedicated-mount layout: every data
// location is wired through its individual INVOICE_* environment
// variable, without INVOICE_DATA_DIR — like five separate volumes
// mounted into a container.
func TestCLIDedicatedMounts(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()

	data := filepath.Join(dir, "data")
	company := filepath.Join(data, "company.yaml")
	customers := filepath.Join(data, "customers")
	products := filepath.Join(data, "products")
	invoices := filepath.Join(data, "invoices")
	out := filepath.Join(data, "out")
	for _, d := range []string{customers, products, invoices, out} {
		if err := os.MkdirAll(d, 0750); err != nil {
			t.Fatal(err)
		}
	}
	for path, content := range map[string]string{
		company: `
company:
  name: "Test GmbH"
  vat_id: DE123456789
vat:
  liable: false
`,
		filepath.Join(customers, "acme.yaml"): `
name: Acme Corp
address: Road 1
zip: "12345"
city: Munich
country: DE
`,
		filepath.Join(products, "hosting.yaml"): `
description: Managed Hosting
unit: month
price: 89.0
`,
	} {
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	definition := `
customer: acme
invoice:
  number: 2026-001
  date: "2026-03-01"
items:
  - product: hosting
    quantity: 1
`
	if err := os.WriteFile(filepath.Join(invoices, "2026-03-acme.yaml"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}

	env := []string{
		"INVOICE_COMPANY=" + company,
		"INVOICE_CUSTOMERS_DIR=" + customers,
		"INVOICE_PRODUCTS_DIR=" + products,
		"INVOICE_INVOICES_DIR=" + invoices,
		"INVOICE_OUT_DIR=" + out,
	}
	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join(invoices, "2026-03-acme.yaml")); code != 0 {
		t.Fatalf("generate with dedicated mounts failed: %s", stderr)
	}

	// The PDF and the snapshot land in the output volume; the customer
	// and product references resolved from their volumes.
	pdfs, _ := filepath.Glob(filepath.Join(out, "*Rechnung_2026-001.pdf"))
	if len(pdfs) != 1 {
		t.Fatalf("expected the PDF in the output volume, found %v", pdfs)
	}
	snaps, _ := filepath.Glob(filepath.Join(out, "*2026-001.yaml"))
	if len(snaps) != 1 {
		t.Fatalf("expected the snapshot in the output volume, found %v", snaps)
	}
	snapshot, err := os.ReadFile(snaps[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"name: Acme Corp", "description: Managed Hosting", "price: 89"} {
		if !strings.Contains(string(snapshot), want) {
			t.Errorf("snapshot lacks %q:\n%s", want, snapshot)
		}
	}

	// An explicitly requested company config that does not exist is a
	// loud error, not a silent fallback: an invoice must never lose or
	// swap its sender.
	envMissing := []string{"INVOICE_COMPANY=" + filepath.Join(dir, "missing.yaml")}
	_, stderr, code := runEnv(t, dir, envMissing, "generate", "-fpdf", filepath.Join(invoices, "2026-03-acme.yaml"))
	if code == 0 || !strings.Contains(stderr, "Company config not found") {
		t.Errorf("missing explicit company config must fail loudly, got code=%d stderr=%s", code, stderr)
	}
}

// TestCLIReferenceKeyIsFileName pins the primary-key semantics of
// customer and product references: the key is the file name without
// extension, subdirectory references resolve to nested files, .yml is
// accepted as well as .yaml, and traversal or absolute references are
// rejected.
func TestCLIReferenceKeyIsFileName(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()

	if err := os.WriteFile(filepath.Join(dir, "company.yaml"),
		[]byte("company:\n  name: Test GmbH\nvat:\n  liable: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for path, content := range map[string]string{
		filepath.Join(dir, "customers", "eu", "acme.yml"): "name: EU Acme\naddress: Road 1\ncountry: DE\n",
		filepath.Join(dir, "products", "hosting.yml"):     "description: Managed Hosting\nprice: 42.0\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// "customer: eu/acme" resolves customers/eu/acme.yml; the product
	// key "hosting" resolves products/hosting.yml.
	def := "customer: eu/acme\ninvoice:\n  number: R-1\n  date: \"2026-03-01\"\nitems:\n  - product: hosting\n    quantity: 1\n"
	if err := os.WriteFile(filepath.Join(dir, "inv.yaml"), []byte(def), 0600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "-o", filepath.Join(dir, "r1.pdf"), "inv.yaml"); code != 0 {
		t.Fatalf("nested .yml references must resolve: %s", stderr)
	}
	snapshot, err := os.ReadFile(filepath.Join(dir, "r1.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(snapshot), "name: EU Acme") || !strings.Contains(string(snapshot), "description: Managed Hosting") {
		t.Errorf("references did not resolve from the file-name key:\n%s", snapshot)
	}

	// Rejected: traversal and absolute references must never read
	// files outside the reference directories.
	for _, ref := range []string{"../../etc/passwd", "/etc/passwd"} {
		bad := "customer: \"" + ref + "\"\ninvoice:\n  number: R-2\nitems:\n  - description: x\n    quantity: 1\n    price: 1\n"
		if err := os.WriteFile(filepath.Join(dir, "bad.yaml"), []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		_, stderr, code := run(t, dir, "-company", "company.yaml", "-fpdf", "-o", filepath.Join(dir, "bad.pdf"), "bad.yaml")
		if code == 0 {
			t.Errorf("reference %q must be rejected", ref)
		} else if !strings.Contains(stderr, "must not contain '..'") && !strings.Contains(stderr, "must be relative") {
			t.Errorf("reference %q rejected with an unexpected error: %s", ref, stderr)
		}
	}
}

// TestCLIDefaultsToLocalLayout proves the zero-configuration local
// layout: no flags, no environment — customers/ and products/ next to
// the working directory, company.yaml next to the definition, and the
// output next to the definition. This is what `invoice init invoice`
// scaffolds.
func TestCLIDefaultsToLocalLayout(t *testing.T) {
	requireFonts(t)
	dir := t.TempDir()

	for path, content := range map[string]string{
		filepath.Join(dir, "company.yaml"):             "company:\n  name: Test GmbH\nvat:\n  liable: false\n",
		filepath.Join(dir, "customers", "acme.yaml"):   "name: Acme\naddress: Road 1\n",
		filepath.Join(dir, "products", "hosting.yaml"): "description: Hosting\nprice: 10.0\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	def := "customer: acme\ninvoice:\n  number: L-1\n  date: \"2026-03-01\"\nitems:\n  - product: hosting\n    quantity: 1\n"
	if err := os.WriteFile(filepath.Join(dir, "inv.yaml"), []byte(def), 0600); err != nil {
		t.Fatal(err)
	}

	if _, stderr, code := run(t, dir, "-fpdf", "inv.yaml"); code != 0 {
		t.Fatalf("local defaults must resolve references without any flags: %s", stderr)
	}
	snaps, _ := filepath.Glob(filepath.Join(dir, "*Rechnung_L-1.yaml"))
	if len(snaps) != 1 {
		t.Fatalf("expected the snapshot next to the definition, found %v", snaps)
	}
	content, err := os.ReadFile(snaps[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"name: Test GmbH", "name: Acme", "description: Hosting"} {
		if !strings.Contains(string(content), want) {
			t.Errorf("local defaults did not resolve %q:\n%s", want, content)
		}
	}
}

// ============================================================
// Email delivery
// ============================================================

// fakeRelay is a minimal SMTP server for the end-to-end mail tests: it
// speaks enough of the protocol for net/smtp and records every message
// and every envelope recipient.
type fakeRelay struct {
	ln       net.Listener
	mu       sync.Mutex
	payloads []string
	envelope []string
	auth     []string
}

func startFakeRelay(t *testing.T) *fakeRelay {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &fakeRelay{ln: ln}
	go r.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return r
}

func (r *fakeRelay) serve() {
	for {
		conn, err := r.ln.Accept()
		if err != nil {
			return
		}
		go r.handle(conn)
	}
}

func (r *fakeRelay) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReader(conn)
	fmt.Fprintln(conn, "220 fake.local ESMTP")
	inData := false
	var payload strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		trimmed := strings.TrimSpace(line)
		if inData {
			if trimmed == "." {
				r.mu.Lock()
				r.payloads = append(r.payloads, payload.String())
				r.mu.Unlock()
				inData = false
				fmt.Fprintln(conn, "250 OK")
				continue
			}
			payload.WriteString(line)
			continue
		}
		verb := strings.ToUpper(trimmed)
		switch {
		case strings.HasPrefix(verb, "EHLO"), strings.HasPrefix(verb, "HELO"):
			// Advertise AUTH so net/smtp attempts the credentials when a
			// username is configured.
			fmt.Fprintf(conn, "250-fake.local\r\n250-8BITMIME\r\n250 AUTH PLAIN\r\n")
		case strings.HasPrefix(verb, "MAIL FROM:"):
			r.mu.Lock()
			r.envelope = append(r.envelope, trimmed[10:])
			r.mu.Unlock()
			fmt.Fprintln(conn, "250 OK")
		case strings.HasPrefix(verb, "RCPT TO:"):
			r.mu.Lock()
			r.envelope = append(r.envelope, trimmed[8:])
			r.mu.Unlock()
			fmt.Fprintln(conn, "250 OK")
		case verb == "DATA":
			inData = true
			payload.Reset()
			fmt.Fprintln(conn, "354 go ahead")
		case strings.HasPrefix(verb, "AUTH"):
			r.mu.Lock()
			r.auth = append(r.auth, trimmed)
			r.mu.Unlock()
			fmt.Fprintln(conn, "235 authenticated")
		case verb == "QUIT":
			fmt.Fprintln(conn, "221 bye")
			return
		case verb == "":
		default:
			fmt.Fprintln(conn, "250 OK")
		}
	}
}

func (r *fakeRelay) messages() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.payloads...)
}

func (r *fakeRelay) authLines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.auth...)
}

// mailDataDir builds the data volume with the company config (including
// the smtp: relay pointed at the fake relay) and one invoice
// definition. It returns the env wiring INVOICE_DATA_DIR at the volume.
func mailDataDir(t *testing.T, relay *fakeRelay, definition string) (dir, data string, env []string) {
	t.Helper()
	dir = t.TempDir()
	data = filepath.Join(dir, "data")
	for sub := range map[string]struct{}{"customers": {}, "products": {}, "invoices": {}, "out": {}} {
		if err := os.MkdirAll(filepath.Join(data, sub), 0750); err != nil {
			t.Fatal(err)
		}
	}
	host, portStr, _ := net.SplitHostPort(relay.ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	files := map[string]string{
		"company.yaml": fmt.Sprintf(`
company:
  name: "Test GmbH"
  vat_id: DE123456789
  email: "billing@test.example"
language: "en"
smtp:
  host: "%s"
  port: %d
  encryption: none
  from: "Test GmbH <billing@test.example>"
vat:
  liable: false
`, host, port),
		filepath.Join("customers", "acme.yaml"): `
name: Acme Corp
email: jane@client.de
address: Road 1
zip: "12345"
city: Munich
country: DE
`,
		filepath.Join("products", "hosting.yaml"): `
description: Managed Hosting
unit: month
price: 89.0
`,
	}
	for path, content := range files {
		if err := os.WriteFile(filepath.Join(data, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(data, "invoices", "2026-03-acme.yaml"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	return dir, data, []string{"INVOICE_DATA_DIR=" + data}
}

func TestCLIGenerateMailsInvoice(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := `
customer: acme
invoice:
  number: 2026-001
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
mail: true
`
	dir, data, env := mailDataDir(t, relay, definition)

	stdout, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml"))
	if code != 0 {
		t.Fatalf("generate failed: %s", stderr)
	}
	// The audit line names the recipient of the delivery.
	if !strings.Contains(stdout, "Invoice mailed to jane@client.de") {
		t.Errorf("the delivery audit line must name the recipient, got: %s", stdout)
	}

	msgs := relay.messages()
	if len(msgs) != 1 {
		t.Fatalf("the relay received %d messages, want 1", len(msgs))
	}
	msg := msgs[0]
	if !strings.Contains(msg, "To: <jane@client.de>") {
		t.Errorf("mail not addressed to the customer's email:\n%.200s", msg)
	}
	if !strings.Contains(msg, `From: "Test GmbH" <billing@test.example>`) {
		t.Errorf("mail not sent from the configured sender:\n%.200s", msg)
	}
	if !strings.Contains(msg, "Subject: Invoice 2026-001") {
		t.Errorf("subject must name the invoice:\n%.200s", msg)
	}
	pdfs, _ := filepath.Glob(filepath.Join(data, "out", "*2026-001.pdf"))
	if len(pdfs) != 1 {
		t.Fatalf("generated PDF missing: %v", pdfs)
	}
	pdfBytes, err := os.ReadFile(pdfs[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(msg, "Content-Type: application/pdf") {
		t.Errorf("the PDF attachment is missing:\n%.200s", msg)
	}
	enc := base64.StdEncoding.EncodeToString(pdfBytes)
	// The base64 in the message is line-wrapped (76 columns); compare
	// against the unwrapped form so the full payload must match.
	flat := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, msg)
	if !strings.Contains(flat, enc) {
		t.Error("the attachment payload does not match the generated PDF")
	}
	if !strings.Contains(msg, `attachment; filename="Invoice 2026-001.pdf"`) {
		t.Errorf("attachment name must be the localized title + number:\n%.400s", msg)
	}

	// The snapshot records the delivery request — delivery mode is part
	// of the reproducible invoice.
	snaps, _ := filepath.Glob(filepath.Join(data, "out", "*2026-001.yaml"))
	if len(snaps) != 1 {
		t.Fatalf("snapshot missing: %v", snaps)
	}
	snapshot, err := os.ReadFile(snaps[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"mail: true", "email: jane@client.de"} {
		if !strings.Contains(string(snapshot), want) {
			t.Errorf("snapshot lacks %q:\n%s", want, snapshot)
		}
	}
	if strings.Contains(string(snapshot), "smtp:") {
		t.Error("the snapshot must not carry the smtp: relay (it holds the password)")
	}
}

func TestCLIGenerateMailsCarbonCopies(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := `
customer: acme
invoice:
  number: 2026-002
  date: "2026-03-01"
items:
  - product: hosting
    quantity: 1
mail:
  cc:
    - billing@client.de
    - "Accounting <accounting@client.de>"
`
	dir, _, env := mailDataDir(t, relay, definition)

	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
		t.Fatalf("generate failed: %s", stderr)
	}
	if len(relay.messages()) != 1 {
		t.Fatalf("the relay received %d messages, want 1", len(relay.messages()))
	}
	msg := relay.messages()[0]
	for _, want := range []string{"Cc: <billing@client.de>", `"Accounting" <accounting@client.de>`} {
		if !strings.Contains(msg, want) {
			t.Errorf("carbon copy missing (%q):\n%.300s", want, msg)
		}
	}
	// The snapshot keeps the mapping form.
	snaps, _ := filepath.Glob(filepath.Join(dir, "data", "out", "*2026-002.yaml"))
	if len(snaps) != 1 {
		t.Fatalf("snapshot missing: %v", snaps)
	}
	snapshot, _ := os.ReadFile(snaps[0])
	if !strings.Contains(string(snapshot), "cc:") {
		t.Errorf("snapshot must keep the cc list:\n%s", snapshot)
	}
}

func TestCLIMailFlagForcesDelivery(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := `
customer: acme
invoice:
  number: 2026-003
  date: "2026-03-01"
items:
  - product: hosting
    quantity: 1
`
	dir, _, env := mailDataDir(t, relay, definition)

	// The definition has no mail: request — -mail forces the delivery.
	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", "-mail", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
		t.Fatalf("generate failed: %s", stderr)
	}
	if len(relay.messages()) != 1 {
		t.Fatalf("-mail must force delivery, relay saw %d messages", len(relay.messages()))
	}
}

func TestCLIMailFailFast(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)

	// A definition whose customer has no email address fails BEFORE the
	// invoice is generated: an invoice marked for delivery must never
	// silently go undelivered.
	definition := `
customer: acme
invoice:
  number: 2026-004
  date: "2026-03-01"
items:
  - product: hosting
    quantity: 1
mail: true
`
	dir, data, env := mailDataDir(t, relay, definition)
	if err := os.WriteFile(filepath.Join(data, "customers", "acme.yaml"),
		[]byte("name: Acme Corp\naddress: Road 1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml"))
	if code == 0 || !strings.Contains(stderr, "has no email address") {
		t.Fatalf("a marked invoice without a customer email must fail before generation, got code=%d stderr=%s", code, stderr)
	}
	pdfs, _ := filepath.Glob(filepath.Join(data, "out", "*.pdf"))
	if len(pdfs) != 0 {
		t.Errorf("nothing may be generated when delivery cannot work, found %v", pdfs)
	}

	// No relay configured at all: smtp: missing from company.yaml.
	definition2 := strings.Replace(definition, "mail: true", "mail: true", 1)
	_ = definition2
	dir2, data2, _ := mailDataDir(t, relay, definition)
	company, err := os.ReadFile(filepath.Join(data2, "company.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	withoutRelay := strings.Split(string(company), "smtp:")[0] + "vat:\n  liable: false\n"
	if err := os.WriteFile(filepath.Join(data2, "company.yaml"), []byte(withoutRelay), 0600); err != nil {
		t.Fatal(err)
	}
	_, stderr, code = runEnv(t, dir2, []string{"INVOICE_DATA_DIR=" + data2}, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml"))
	if code == 0 || !strings.Contains(stderr, "no SMTP relay is configured") {
		t.Fatalf("mail without a relay must fail with the setup hint, got code=%d stderr=%s", code, stderr)
	}
	pdfs, _ = filepath.Glob(filepath.Join(data2, "out", "*.pdf"))
	if len(pdfs) != 0 {
		t.Errorf("nothing may be generated when delivery cannot work, found %v", pdfs)
	}
}

func TestCLIRunDueMailsIssuedInvoices(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := `
customer: acme
invoice:
  due_days: 14
items:
  - product: hosting
    quantity: 1
mail: true
schedule:
  every: month
  on: 1
  start: "2026-01-01"
  end: "2026-02-01"
`
	dir, data, env := mailDataDir(t, relay, definition)

	stdout, stderr, code := runEnv(t, dir, env, "run-due", "-fpdf")
	if code != 0 {
		t.Fatalf("run-due failed: %s", stderr)
	}
	// The audit line names the recipient for every due period.
	if count := strings.Count(stdout, "Invoice mailed to jane@client.de"); count != 2 {
		t.Errorf("expected the audit line for 2 due periods, got %d in: %s", count, stdout)
	}
	// Two due periods (January and February), both delivered.
	if len(relay.messages()) != 2 {
		t.Fatalf("the relay received %d messages, want 2 (one per due period)", len(relay.messages()))
	}
	pdfs, _ := filepath.Glob(filepath.Join(data, "out", "*Rechnung*.pdf"))
	if len(pdfs) != 2 {
		t.Fatalf("expected 2 generated PDFs, found %v", pdfs)
	}
	for _, msg := range relay.messages() {
		if !strings.Contains(msg, "To: <jane@client.de>") {
			t.Errorf("a run-due invoice was not addressed to the customer:\n%.200s", msg)
		}
	}
}

func TestCLISendRedelivers(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := `
customer: acme
invoice:
  number: 2026-009
  date: "2026-03-01"
items:
  - product: hosting
    quantity: 1
mail: true
`
	dir, data, env := mailDataDir(t, relay, definition)

	// Generate the invoice (delivered once)...
	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
		t.Fatalf("generate failed: %s", stderr)
	}
	if len(relay.messages()) != 1 {
		t.Fatalf("initial delivery missing, relay saw %d", len(relay.messages()))
	}

	// ...then redeliver the exact PDF from its snapshot. The relay being
	// a fresh count, the message count must be 2 with the same
	// attachment payload.
	snaps, _ := filepath.Glob(filepath.Join(data, "out", "*2026-009.yaml"))
	if len(snaps) != 1 {
		t.Fatalf("snapshot missing: %v", snaps)
	}
	if _, stderr, code := runEnv(t, dir, env, "send", snaps[0]); code != 0 {
		t.Fatalf("send failed: %s", stderr)
	}
	if len(relay.messages()) != 2 {
		t.Fatalf("send must redeliver, relay saw %d messages", len(relay.messages()))
	}
	first, second := relay.messages()[0], relay.messages()[1]
	if !strings.Contains(second, "Subject: Invoice 2026-009") || !strings.Contains(second, "Content-Type: application/pdf") {
		t.Errorf("the resent message is not the invoice:\n%.300s", second)
	}
	// The redelivered attachment is byte-identical: both messages carry
	// the same base64 payload block boundaries. Compare the first
	// 200 base64 characters of each application/pdf part.
	partOf := func(msg string) string {
		idx := strings.Index(msg, "Content-Type: application/pdf")
		if idx < 0 {
			return ""
		}
		rest := msg[idx:]
		from := strings.Index(rest, "\r\n\r\n")
		if from < 0 {
			return ""
		}
		return rest[from+4 : min(len(rest), from+4+200)]
	}
	if partOf(first) != partOf(second) || partOf(first) == "" {
		t.Error("the redelivered PDF differs from the original attachment")
	}
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// TestCLISMTPPasswordFromEnv proves the deployment path for the relay
// credential: company.yaml may carry a decoy (or outdated) password,
// but INVOICE_SMTP_PASSWORD — injected from a secret manager, e.g. a
// Kubernetes secretKeyRef — wins and is what the relay authenticates
// with.
func TestCLISMTPPasswordFromEnv(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := `
customer: acme
invoice:
  number: 2026-042
  date: "2026-03-01"
items:
  - product: hosting
    quantity: 1
mail: true
`
	dir, data, env := mailDataDir(t, relay, definition)

	// The company config authenticates as relay-user with a password
	// written in the file — the decoy that must NOT reach the relay.
	host, portStr, _ := net.SplitHostPort(relay.ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	company := fmt.Sprintf(`
company:
  name: "Test GmbH"
  email: "billing@test.example"
language: "en"
smtp:
  host: "%s"
  port: %d
  encryption: none
  username: relay-user
  password: "decoy-from-file"
  from: "billing@test.example"
vat:
  liable: false
`, host, port)
	if err := os.WriteFile(filepath.Join(data, "company.yaml"), []byte(company), 0600); err != nil {
		t.Fatal(err)
	}

	// The credential from the environment — like a secretKeyRef.
	env = append(env, "INVOICE_SMTP_PASSWORD=from-secret-manager")

	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
		t.Fatalf("generate failed: %s", stderr)
	}
	if len(relay.messages()) != 1 {
		t.Fatalf("the relay received %d messages, want 1", len(relay.messages()))
	}

	// The relay saw an AUTH PLAIN with the environment password, not
	// the decoy from the file.
	want := base64.StdEncoding.EncodeToString([]byte("\x00relay-user\x00from-secret-manager"))
	auths := relay.authLines()
	if len(auths) != 1 || !strings.Contains(auths[0], want) {
		t.Errorf("the relay must authenticate with the environment password:\nAUTH seen: %v\nwant: %s", auths, want)
	}
	if strings.Contains(auths[0], base64.StdEncoding.EncodeToString([]byte("decoy-from-file"))) {
		t.Error("the decoy password from company.yaml must not be sent")
	}
}

// writeMailTemplate writes a per-language mail body template into the
// company volume's mail/ directory.
func writeMailTemplate(t *testing.T, companyVolume, language, content string) {
	t.Helper()
	dir := filepath.Join(companyVolume, "mail")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, language+".tmpl"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

// mailTextBody decodes the base64 text/plain part of a recorded message.
func mailTextBody(t *testing.T, msg string) string {
	t.Helper()
	m, err := mail.ReadMessage(strings.NewReader(msg))
	if err != nil {
		t.Fatalf("parsing the recorded message: %v", err)
	}
	_, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil {
		t.Fatalf("parsing the message content type: %v", err)
	}
	mr := multipart.NewReader(m.Body, params["boundary"])
	part, err := mr.NextPart()
	if err != nil {
		t.Fatalf("reading the text part: %v", err)
	}
	decoded, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
	if err != nil {
		t.Fatalf("decoding the text body: %v", err)
	}
	return string(decoded)
}

// TestCLIMailTemplatesPerLanguage: the mail body follows the invoice
// language — mail/<language>.tmpl on the company volume, selected by
// the effective language (the company default or a definition
// override). A language without a template falls back to the built-in
// localized body.
func TestCLIMailTemplatesPerLanguage(t *testing.T) {
	requireFonts(t)
	definition := func(languageLine string) string {
		return languageLine + `
customer: acme
invoice:
  number: 2026-001
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
mail: true
`
	}
	generate := func(t *testing.T, dir string, env []string) {
		t.Helper()
		if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
			t.Fatalf("generate failed: %s", stderr)
		}
	}

	t.Run("definition override selects the language", func(t *testing.T) {
		relay := startFakeRelay(t)
		dir, data, env := mailDataDir(t, relay, definition("language: de"))
		writeMailTemplate(t, data, "de", "DE-TEMPLATE {{ .InvoiceNumber }} {{ .CustomerName }} {{ .Total }}\n")
		writeMailTemplate(t, data, "en", "EN-TEMPLATE {{ .InvoiceNumber }}\n")
		generate(t, dir, env)
		msgs := relay.messages()
		if len(msgs) != 1 {
			t.Fatalf("the relay received %d messages, want 1", len(msgs))
		}
		body := mailTextBody(t, msgs[0])
		if !strings.Contains(body, "DE-TEMPLATE 2026-001 Acme Corp") {
			t.Errorf("the German template must be used, body: %q", body)
		}
		if !strings.Contains(body, "89") {
			t.Errorf("the .Total placeholder must be interpolated, body: %q", body)
		}
	})

	t.Run("company default applies without an override", func(t *testing.T) {
		relay := startFakeRelay(t)
		// mailDataDir's company.yaml sets language: en.
		dir, data, env := mailDataDir(t, relay, definition(""))
		writeMailTemplate(t, data, "de", "DE-TEMPLATE\n")
		writeMailTemplate(t, data, "en", "EN-TEMPLATE {{ .InvoiceNumber }}\n")
		generate(t, dir, env)
		msgs := relay.messages()
		if len(msgs) != 1 {
			t.Fatalf("the relay received %d messages, want 1", len(msgs))
		}
		if body := mailTextBody(t, msgs[0]); !strings.Contains(body, "EN-TEMPLATE 2026-001") {
			t.Errorf("the English template must be used, body: %q", body)
		}
	})

	t.Run("missing template falls back to the built-in body", func(t *testing.T) {
		relay := startFakeRelay(t)
		dir, data, env := mailDataDir(t, relay, definition("language: fr"))
		writeMailTemplate(t, data, "de", "DE-TEMPLATE\n")
		writeMailTemplate(t, data, "en", "EN-TEMPLATE\n")
		generate(t, dir, env)
		msgs := relay.messages()
		if len(msgs) != 1 {
			t.Fatalf("the relay received %d messages, want 1", len(msgs))
		}
		body := mailTextBody(t, msgs[0])
		if strings.Contains(body, "TEMPLATE") {
			t.Errorf("no template exists for French, the built-in body must be used, body: %q", body)
		}
		if !strings.Contains(body, "2026-001") {
			t.Errorf("the built-in body must name the invoice, body: %q", body)
		}
	})
}

// A template that exists but cannot be parsed fails the delivery — the
// invoice is generated and kept, nothing is sent.
func TestCLIMailTemplateErrorsFailDelivery(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := `
language: fr
customer: acme
invoice:
  number: 2026-001
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
mail: true
`
	dir, data, env := mailDataDir(t, relay, definition)
	writeMailTemplate(t, data, "fr", "{{ .InvoiceNumber ")
	_, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml"))
	if code == 0 {
		t.Fatal("a broken mail template must fail the delivery")
	}
	if !strings.Contains(stderr, "parsing the mail template") {
		t.Errorf("the error must name the template problem: %s", stderr)
	}
	if msgs := relay.messages(); len(msgs) != 0 {
		t.Errorf("no mail must be sent with a broken template, got %d", len(msgs))
	}
	if pdfs, _ := filepath.Glob(filepath.Join(data, "out", "*2026-001.pdf")); len(pdfs) != 1 {
		t.Fatalf("the generated invoice must be kept, found %v", pdfs)
	}
}

// TestCLILanguageOverrides: language_overrides in the company config
// supplies the payment terms/method and tax notice for a language, so
// an English invoice carries English texts without repeating them in
// every definition — in the snapshot and in the mail body.
func TestCLILanguageOverrides(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := `
language: en
customer: acme
invoice:
  number: 2026-001
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
mail: true
`
	dir, data, env := mailDataDir(t, relay, definition)
	overrides := `
language_overrides:
  en:
    payment_terms: "Payable within 14 days of the invoice date."
    payment_method: "Bank transfer"
    notice: "According to § 19 UStG, no VAT is charged."
`
	f, err := os.OpenFile(filepath.Join(data, "company.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(overrides); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
		t.Fatalf("generate failed: %s", stderr)
	}

	// The resolved snapshot pins the overridden texts.
	snaps, _ := filepath.Glob(filepath.Join(data, "out", "*2026-001.yaml"))
	if len(snaps) != 1 {
		t.Fatalf("snapshot missing: %v", snaps)
	}
	snapshot, err := os.ReadFile(snaps[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Payable within 14 days of the invoice date.",
		"Bank transfer",
		"According to § 19 UStG, no VAT is charged.",
	} {
		if !strings.Contains(string(snapshot), want) {
			t.Errorf("snapshot lacks the language override %q", want)
		}
	}
	if strings.Contains(string(snapshot), "Zahlbar") {
		t.Error("snapshot contains the German default text")
	}

	// The built-in mail body carries the overridden payment terms.
	msgs := relay.messages()
	if len(msgs) != 1 {
		t.Fatalf("the relay received %d messages, want 1", len(msgs))
	}
	body := mailTextBody(t, msgs[0])
	if !strings.Contains(body, "Payable within 14 days of the invoice date.") {
		t.Errorf("the mail body must carry the overridden payment terms, body: %q", body)
	}
	if strings.Contains(body, "Zahlbar") {
		t.Errorf("the mail body contains the German default text, body: %q", body)
	}
}

// TestCLIRunDueNumberingFloor: numbering.first continues a per-year
// sequence from an earlier system — the first automatic number of the
// year is the configured floor and the sequence increments from there.
func TestCLIRunDueNumberingFloor(t *testing.T) {
	requireFonts(t)
	dir, data := setupDataDir(t)
	f, err := os.OpenFile(filepath.Join(data, "company.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\nnumbering:\n  first:\n    2026: 30\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// Two bounded 2026 periods: deterministic regardless of the run date.
	definition := `
customer: acme
invoice:
  due_days: 14
items:
  - product: hosting
    quantity: 1
schedule:
  every: month
  on: 1
  start: "2026-01-01"
  end: "2026-02-01"
`
	if err := os.WriteFile(filepath.Join(data, "invoices", "2026-recurring.yaml"), []byte(definition), 0600); err != nil {
		t.Fatal(err)
	}
	env := []string{"INVOICE_DATA_DIR=" + data}
	if _, stderr, code := runEnv(t, dir, env, "run-due", "-fpdf"); code != 0 {
		t.Fatalf("run-due failed: %s", stderr)
	}
	snaps, _ := filepath.Glob(filepath.Join(data, "out", "*2026-03*.yaml"))
	if len(snaps) != 2 {
		t.Fatalf("expected two snapshots, found %v", snaps)
	}
	numbers := map[string]bool{}
	for _, path := range snaps {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"2026-030", "2026-031"} {
			if strings.Contains(string(b), "number: "+want) {
				numbers[want] = true
			}
		}
	}
	if !numbers["2026-030"] || !numbers["2026-031"] {
		t.Errorf("expected the floor sequence 2026-030/031, found %v", numbers)
	}
}

// TestCLIManualNumberBelowFloorRejected: a manual YYYY-NNN number below
// numbering.first is rejected; an issued snapshot below the floor stays
// re-renderable.
func TestCLIManualNumberBelowFloorRejected(t *testing.T) {
	requireFonts(t)
	dir, data := setupDataDir(t)
	f, err := os.OpenFile(filepath.Join(data, "company.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\nnumbering:\n  first:\n    2026: 30\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	definition := func(number string) string {
		return `
customer: acme
invoice:
  number: ` + number + `
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
`
	}
	if err := os.WriteFile(filepath.Join(data, "invoices", "2026-03-acme.yaml"), []byte(definition("2026-005")), 0600); err != nil {
		t.Fatal(err)
	}
	env := []string{"INVOICE_DATA_DIR=" + data}
	_, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml"))
	if code == 0 {
		t.Fatal("a number below the configured floor must be rejected")
	}
	if !strings.Contains(stderr, "below the configured floor") {
		t.Errorf("the error must name the floor: %s", stderr)
	}

	// At the floor the generation succeeds.
	if err := os.WriteFile(filepath.Join(data, "invoices", "2026-03-acme.yaml"), []byte(definition("2026-030")), 0600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
		t.Fatalf("generation at the floor failed: %s", stderr)
	}

	// The issued snapshot is exempt: rewrite its number below the floor
	// and re-render — reproduction must not be blocked by the policy.
	snaps, _ := filepath.Glob(filepath.Join(data, "out", "*2026-030.yaml"))
	if len(snaps) != 1 {
		t.Fatalf("snapshot missing: %v", snaps)
	}
	b, err := os.ReadFile(snaps[0])
	if err != nil {
		t.Fatal(err)
	}
	old := string(b)
	rewritten := strings.ReplaceAll(old, "number: 2026-030", "number: 2026-005")
	if rewritten == old {
		t.Fatalf("snapshot does not carry number: 2026-030:\n%s", old)
	}
	if err := os.WriteFile(snaps[0], []byte(rewritten), 0600); err != nil {
		t.Fatal(err)
	}
	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", snaps[0]); code != 0 {
		t.Fatalf("re-rendering an issued snapshot below the floor failed: %s", stderr)
	}
}

// TestCLIZugferdCompanyDefault: zugferd in company.yaml is the default
// for every invoice; a definition opts out with zugferd: false. The
// resolved snapshot records the effective value explicitly, so
// re-rendering an opted-out invoice stays opted out even while the
// company default is true.
func TestCLIZugferdCompanyDefault(t *testing.T) {
	requireFonts(t)
	dir, data := setupDataDir(t)
	f, err := os.OpenFile(filepath.Join(data, "company.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("\nzugferd: true\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	definition := func(number, extra string) string {
		return `
customer: acme
invoice:
  number: ` + number + `
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
` + extra
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(data, "invoices", name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	env := []string{"INVOICE_DATA_DIR=" + data}

	// Company default applies when the definition says nothing.
	write("inherit.yaml", definition("2026-001", ""))
	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "inherit.yaml")); code != 0 {
		t.Fatalf("generate failed: %s", stderr)
	}
	if sidecars, _ := filepath.Glob(filepath.Join(data, "out", "*2026-001_factur-x.xml")); len(sidecars) != 1 {
		t.Fatalf("the company default must produce the e-invoice, sidecars: %v", sidecars)
	}

	// The definition opts out; the snapshot pins that decision.
	write("optout.yaml", definition("2026-002", "zugferd: false\n"))
	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "optout.yaml")); code != 0 {
		t.Fatalf("generate failed: %s", stderr)
	}
	if sidecars, _ := filepath.Glob(filepath.Join(data, "out", "*2026-002_factur-x.xml")); len(sidecars) != 0 {
		t.Fatalf("zugferd: false must suppress the e-invoice, sidecars: %v", sidecars)
	}
	snaps, _ := filepath.Glob(filepath.Join(data, "out", "*2026-002.yaml"))
	if len(snaps) != 1 {
		t.Fatalf("snapshot missing: %v", snaps)
	}
	b, err := os.ReadFile(snaps[0])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "zugferd: false") {
		t.Errorf("the snapshot must record the opt-out explicitly:\n%s", b)
	}

	// Re-rendering the snapshot keeps it opted out despite the company
	// default being true.
	if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", snaps[0]); code != 0 {
		t.Fatalf("re-render failed: %s", stderr)
	}
	if sidecars, _ := filepath.Glob(filepath.Join(data, "out", "*2026-002_factur-x.xml")); len(sidecars) != 0 {
		t.Fatalf("re-render must stay opted out, sidecars: %v", sidecars)
	}
}

// TestCLIMailCompanyDefault: mail in company.yaml emails every invoice
// by default; a definition opts out with mail: false or adds carbon
// copies with mail: {cc: [...]}. The snapshot records an opt-out
// explicitly, so re-rendering it never mails despite the company
// default.
func TestCLIMailCompanyDefault(t *testing.T) {
	requireFonts(t)
	t.Run("company default mails when the definition says nothing", func(t *testing.T) {
		relay := startFakeRelay(t)
		definition := `
customer: acme
invoice:
  number: 2026-001
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
`
		dir, data, env := mailDataDir(t, relay, definition)
		appendCompany(t, data, "\nmail: true\n")
		if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
			t.Fatalf("generate failed: %s", stderr)
		}
		if msgs := relay.messages(); len(msgs) != 1 {
			t.Fatalf("the company default must mail the invoice, relay got %d", len(msgs))
		}
	})

	t.Run("definition opt-out suppresses mailing and survives a re-render", func(t *testing.T) {
		relay := startFakeRelay(t)
		definition := `
customer: acme
invoice:
  number: 2026-002
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
mail: false
`
		dir, data, env := mailDataDir(t, relay, definition)
		appendCompany(t, data, "\nmail: true\n")
		if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
			t.Fatalf("generate failed: %s", stderr)
		}
		if msgs := relay.messages(); len(msgs) != 0 {
			t.Fatalf("mail: false must suppress delivery, relay got %d", len(msgs))
		}
		snaps, _ := filepath.Glob(filepath.Join(data, "out", "*2026-002.yaml"))
		if len(snaps) != 1 {
			t.Fatalf("snapshot missing: %v", snaps)
		}
		b, err := os.ReadFile(snaps[0])
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "mail: false") {
			t.Errorf("the snapshot must record the opt-out explicitly:\n%s", b)
		}
		if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", snaps[0]); code != 0 {
			t.Fatalf("re-render failed: %s", stderr)
		}
		if msgs := relay.messages(); len(msgs) != 0 {
			t.Fatalf("re-rendering the opted-out snapshot must not mail, relay got %d", len(msgs))
		}
	})

	t.Run("definition adds carbon copies to the company default", func(t *testing.T) {
		relay := startFakeRelay(t)
		definition := `
customer: acme
invoice:
  number: 2026-003
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
mail:
  cc: [billing@client.de]
`
		dir, data, env := mailDataDir(t, relay, definition)
		appendCompany(t, data, "\nmail: true\n")
		if _, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml")); code != 0 {
			t.Fatalf("generate failed: %s", stderr)
		}
		msgs := relay.messages()
		if len(msgs) != 1 {
			t.Fatalf("expected one mail, relay got %d", len(msgs))
		}
		if !strings.Contains(msgs[0], "billing@client.de") {
			t.Errorf("the cc from the definition is missing:\n%.300s", msgs[0])
		}
	})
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

// TestCLIReRenderNeverDelivers: re-rendering a snapshot is reproduction,
// not issuance — it never sends mail, even when the snapshot requests
// delivery, and -mail is rejected with a pointer to invoice send.
func TestCLIReRenderNeverDelivers(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := `
customer: acme
invoice:
  number: 2026-001
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
mail: true
`
	dir, data, env := mailDataDir(t, relay, definition)
	stdout, stderr, code := runEnv(t, dir, env, "generate", "-fpdf", filepath.Join("data", "invoices", "2026-03-acme.yaml"))
	if code != 0 {
		t.Fatalf("generate failed: %s", stderr)
	}
	if msgs := relay.messages(); len(msgs) != 1 {
		t.Fatalf("issuing the invoice must deliver it, relay got %d", len(msgs))
	}
	snaps, _ := filepath.Glob(filepath.Join(data, "out", "*2026-001.yaml"))
	if len(snaps) != 1 {
		t.Fatalf("snapshot missing: %v", snaps)
	}

	// The re-render never delivers, and says so.
	stdout, stderr, code = runEnv(t, dir, env, "generate", "-fpdf", snaps[0])
	if code != 0 {
		t.Fatalf("re-render failed: %s", stderr)
	}
	if msgs := relay.messages(); len(msgs) != 1 {
		t.Fatalf("re-rendering must not deliver, relay got %d", len(msgs))
	}
	if !strings.Contains(stdout, "Re-rendered without delivery") {
		t.Errorf("the re-render must state that it did not deliver: %s", stdout)
	}

	// -mail cannot force delivery on a snapshot re-render.
	_, stderr, code = runEnv(t, dir, env, "generate", "-fpdf", "-mail", snaps[0])
	if code == 0 {
		t.Fatal("-mail on a snapshot re-render must be rejected")
	}
	if !strings.Contains(stderr, "invoice send") {
		t.Errorf("the rejection must point at invoice send: %s", stderr)
	}
}
