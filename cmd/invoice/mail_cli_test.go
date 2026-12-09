package main

// End-to-end tests of the deliveries: mail on issue, retries by the
// daily run, explicit resends — and the Paperless upload.

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/ledger"
)

// fakeRelay is a minimal SMTP server: it speaks enough of the protocol
// for net/smtp and records every message and every AUTH line.
type fakeRelay struct {
	ln       net.Listener
	mu       sync.Mutex
	payloads []string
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
	fmt.Fprint(conn, "220 fake.local ESMTP\r\n")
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
				fmt.Fprint(conn, "250 OK\r\n")
				continue
			}
			payload.WriteString(line)
			continue
		}
		verb := strings.ToUpper(trimmed)
		switch {
		case strings.HasPrefix(verb, "EHLO"), strings.HasPrefix(verb, "HELO"):
			// Advertise AUTH so the credentials are used when a username
			// is configured.
			fmt.Fprint(conn, "250-fake.local\r\n250-8BITMIME\r\n250 AUTH PLAIN\r\n")
		case verb == "DATA":
			inData = true
			payload.Reset()
			fmt.Fprint(conn, "354 go ahead\r\n")
		case strings.HasPrefix(verb, "AUTH"):
			r.mu.Lock()
			r.auth = append(r.auth, trimmed)
			r.mu.Unlock()
			fmt.Fprint(conn, "235 authenticated\r\n")
		case verb == "QUIT":
			fmt.Fprint(conn, "221 bye\r\n")
			return
		case verb == "":
		default:
			fmt.Fprint(conn, "250 OK\r\n")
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

func relayCompany(addr string, extra string) string {
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)
	return fmt.Sprintf(`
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
%s
vat:
  liable: false
payment_terms: "Payable within 14 days."
`, host, port, extra)
}

// mailDataDir builds the data volume with the smtp: relay pointed at
// the fake relay and one definition, invoices/acme-invoice.yaml.
func mailDataDir(t *testing.T, relayAddr, definition string) (dir, data string, env []string) {
	t.Helper()
	dir, data, env = setupDataDir(t)
	files := map[string]string{
		"company.yaml": relayCompany(relayAddr, ""),
		filepath.Join("customers", "acme.yaml"): `
name: Acme Corp
email: jane@client.de
address: Road 1
zip: "12345"
city: Munich
country: DE
`,
	}
	for path, content := range files {
		if err := os.WriteFile(filepath.Join(data, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeDefinition(t, data, "acme-invoice", definition)
	return dir, data, env
}

const mailedInvoice = `
customer: acme
invoice:
  due_days: 14
items:
  - product: hosting
    quantity: 1
mail: true
`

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
	part, err := multipart.NewReader(m.Body, params["boundary"]).NextPart()
	if err != nil {
		t.Fatalf("reading the text part: %v", err)
	}
	decoded, err := io.ReadAll(base64.NewDecoder(base64.StdEncoding, part))
	if err != nil {
		t.Fatalf("decoding the text body: %v", err)
	}
	return string(decoded)
}

// attachmentOf returns the first base64 lines of the PDF part.
func attachmentOf(msg string) string {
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

func flatten(msg string) string {
	return strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' {
			return -1
		}
		return r
	}, msg)
}

func TestCLIIssueMailsInvoice(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	dir, data, env := mailDataDir(t, relay.ln.Addr().String(), mailedInvoice)

	stdout := mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	number := num("inv", 1)
	if !strings.Contains(stdout, "Mailed "+number+" (1 recipient(s))") {
		t.Errorf("the delivery line: %s", stdout)
	}
	msgs := relay.messages()
	if len(msgs) != 1 {
		t.Fatalf("the relay received %d messages, want 1", len(msgs))
	}
	msg := msgs[0]
	for _, want := range []string{"To: <jane@client.de>", `From: "Test GmbH" <billing@test.example>`, "Subject: Invoice " + number,
		"Content-Type: application/pdf", `attachment; filename="Invoice ` + number + `.pdf"`} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q:\n%.400s", want, msg)
		}
	}
	pdf := outFile(t, data, "*"+number+".pdf")
	if !strings.Contains(flatten(msg), base64.StdEncoding.EncodeToString([]byte(readFile(t, pdf)))) {
		t.Error("the attachment does not match the issued PDF")
	}
	snapshot := readFile(t, outFile(t, data, "*"+number+".yaml"))
	if !strings.Contains(snapshot, "mail: true") || !strings.Contains(snapshot, "email: jane@client.de") || strings.Contains(snapshot, "smtp:") {
		t.Errorf("snapshot:\n%s", snapshot)
	}

	// The ledger records the delivery with its Message-ID.
	e := mustEntry(t, data, number)
	if e.State() != ledger.StateDelivered || e.Delivered.MessageID == "" || !strings.Contains(msg, "Message-ID: "+e.Delivered.MessageID) ||
		len(e.Delivered.To) != 1 || e.Delivered.To[0] != "jane@client.de" {
		t.Errorf("delivery record: %+v", e.Delivered)
	}

	// Issuing again and running never mail a document twice.
	mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	mustRun(t, dir, env, "run", "-fpdf")
	if n := len(relay.messages()); n != 1 {
		t.Errorf("a delivered document was mailed again (%d messages)", n)
	}
}

func TestCLIIssueMailsCarbonCopies(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := strings.Replace(mailedInvoice, "mail: true", "mail:\n  cc:\n    - billing@client.de\n    - \"Accounting <accounting@client.de>\"", 1)
	dir, data, env := mailDataDir(t, relay.ln.Addr().String(), definition)
	mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	msgs := relay.messages()
	if len(msgs) != 1 {
		t.Fatalf("the relay received %d messages, want 1", len(msgs))
	}
	for _, want := range []string{"Cc: <billing@client.de>", `"Accounting" <accounting@client.de>`} {
		if !strings.Contains(msgs[0], want) {
			t.Errorf("carbon copy missing (%q):\n%.300s", want, msgs[0])
		}
	}
	if e := mustEntry(t, data, num("inv", 1)); len(e.Delivered.CC) != 2 {
		t.Errorf("the delivery record lists the carbon copies: %+v", e.Delivered)
	}
}

// Everything a delivery needs is checked before a number is claimed.
func TestCLIMailFailsBeforeTheClaim(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)

	t.Run("customer without email", func(t *testing.T) {
		dir, data, env := mailDataDir(t, relay.ln.Addr().String(), mailedInvoice)
		if err := os.WriteFile(filepath.Join(data, "customers", "acme.yaml"), []byte("name: Acme Corp\naddress: Road 1\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "acme-invoice"); !strings.Contains(stderr, "has no email address") {
			t.Errorf("stderr: %s", stderr)
		}
		if countOut(t, data, "*.pdf") != 0 || len(readLedger(t, data).Entries()) != 0 {
			t.Error("nothing may be claimed or rendered")
		}
	})
	t.Run("broken cc address", func(t *testing.T) {
		definition := strings.Replace(mailedInvoice, "mail: true", "mail:\n  cc: [billing.client.de]", 1)
		dir, data, env := mailDataDir(t, relay.ln.Addr().String(), definition)
		if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "acme-invoice"); !strings.Contains(stderr, "cc address") {
			t.Errorf("stderr: %s", stderr)
		}
		if len(readLedger(t, data).Entries()) != 0 {
			t.Error("nothing may be claimed")
		}
	})
	t.Run("no relay", func(t *testing.T) {
		dir, data, env := mailDataDir(t, relay.ln.Addr().String(), mailedInvoice)
		if err := os.WriteFile(filepath.Join(data, "company.yaml"), []byte("company:\n  name: Test GmbH\n  email: billing@test.example\nvat:\n  liable: false\n"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, stderr := mustFail(t, dir, env, "issue", "-fpdf", "acme-invoice"); !strings.Contains(stderr, "no SMTP relay is configured") {
			t.Errorf("stderr: %s", stderr)
		}
		if len(readLedger(t, data).Entries()) != 0 {
			t.Error("nothing may be claimed")
		}
	})
	if n := len(relay.messages()); n != 0 {
		t.Errorf("nothing may be sent, relay got %d", n)
	}
}

// A failed delivery leaves the document issued; every run retries it
// until it succeeds, and records it.
func TestCLIDeliveryFailureIsRetriedByRun(t *testing.T) {
	requireFonts(t)
	// A port nobody listens on.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := ln.Addr().String()
	_ = ln.Close()
	dir, data, env := mailDataDir(t, deadAddr, mailedInvoice)

	_, stderr := mustFail(t, dir, env, "issue", "-fpdf", "acme-invoice")
	number := num("inv", 1)
	if !strings.Contains(stderr, "is issued but not delivered — the next run retries") {
		t.Errorf("stderr: %s", stderr)
	}
	if e := mustEntry(t, data, number); e.State() != ledger.StateIssued || !e.DeliveryPending() {
		t.Fatalf("the document must be issued with the delivery pending: %+v", e)
	}
	// Still down: the run fails and keeps it pending.
	mustFail(t, dir, env, "run", "-fpdf")

	relay := startFakeRelay(t)
	if err := os.WriteFile(filepath.Join(data, "company.yaml"), []byte(relayCompany(relay.ln.Addr().String(), "")), 0600); err != nil {
		t.Fatal(err)
	}
	stdout := mustRun(t, dir, env, "run", "-fpdf")
	if !strings.Contains(stdout, "Retrying the delivery of "+number) || len(relay.messages()) != 1 {
		t.Fatalf("the run must deliver it (%d messages): %s", len(relay.messages()), stdout)
	}
	if e := mustEntry(t, data, number); e.State() != ledger.StateDelivered {
		t.Errorf("after the retry: %+v", e)
	}
	mustRun(t, dir, env, "run", "-fpdf")
	if n := len(relay.messages()); n != 1 {
		t.Errorf("a delivered document was mailed again (%d)", n)
	}
}

func TestCLIRecurringMailsEachPeriodOnce(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	definition := recurringDefinition(monthStart(-1), monthStart(0), 1) + "mail: true\n"
	dir, _, env := mailDataDir(t, relay.ln.Addr().String(), definition)
	mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	if n := len(relay.messages()); n != 2 {
		t.Fatalf("two periods, two mails — got %d", n)
	}
	mustRun(t, dir, env, "run", "-fpdf")
	if n := len(relay.messages()); n != 2 {
		t.Errorf("the run must not mail again, got %d", n)
	}
	for _, msg := range relay.messages() {
		if !strings.Contains(msg, "To: <jane@client.de>") {
			t.Errorf("a recurring invoice was not addressed to the customer:\n%.200s", msg)
		}
	}
}

func TestCLISendRedelivers(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	dir, data, env := mailDataDir(t, relay.ln.Addr().String(), mailedInvoice)
	mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	number := num("inv", 1)

	// By number (any case), and by the PDF's file name.
	mustRun(t, dir, env, "send", strings.ToUpper(number))
	mustRun(t, dir, env, "send", filepath.Base(outFile(t, data, "*"+number+".pdf")))
	msgs := relay.messages()
	if len(msgs) != 3 {
		t.Fatalf("send must deliver again, relay saw %d messages", len(msgs))
	}
	if attachmentOf(msgs[0]) == "" || attachmentOf(msgs[0]) != attachmentOf(msgs[2]) {
		t.Error("a resend must carry the identical PDF")
	}
	if e := mustEntry(t, data, number); len(e.Resent) != 2 {
		t.Errorf("both resends are recorded: %+v", e.Resent)
	}

	// A PDF that changed since it was issued is never sent.
	pdf := outFile(t, data, "*"+number+".pdf")
	if err := os.WriteFile(pdf, []byte("%PDF tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, stderr := mustFail(t, dir, env, "send", number); !strings.Contains(stderr, "changed since it was issued") {
		t.Errorf("a changed PDF: %s", stderr)
	}
	if n := len(relay.messages()); n != 3 {
		t.Errorf("nothing may be sent, relay saw %d", n)
	}
}

// A document issued without mail can still be sent explicitly — or a
// delivery made another way is recorded by hand.
func TestCLISendWithoutMailRequest(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	dir, data, env := mailDataDir(t, relay.ln.Addr().String(), strings.Replace(mailedInvoice, "mail: true", "mail: false", 1))
	mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	if len(relay.messages()) != 0 {
		t.Fatal("mail: false must not mail")
	}
	number := num("inv", 1)
	if _, stderr := mustFail(t, dir, env, "send", number, "--record-only"); !strings.Contains(stderr, "needs a --note") {
		t.Errorf("record-only without a note: %s", stderr)
	}
	mustRun(t, dir, env, "send", number, "--record-only", "--note", "handed over in person")
	if e := mustEntry(t, data, number); e.Delivered == nil || !e.Delivered.Manual || e.Delivered.Note != "handed over in person" {
		t.Errorf("manual delivery: %+v", e.Delivered)
	}
	if _, stderr := mustFail(t, dir, env, "send", number, "--record-only", "--note", "again"); !strings.Contains(stderr, "already recorded as delivered") {
		t.Errorf("a second manual record: %s", stderr)
	}
	mustRun(t, dir, env, "send", number)
	if n := len(relay.messages()); n != 1 {
		t.Errorf("an explicit send mails it, relay saw %d", n)
	}
}

// INVOICE_SMTP_PASSWORD wins over the password in company.yaml.
func TestCLISMTPPasswordFromEnv(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	dir, data, env := mailDataDir(t, relay.ln.Addr().String(), mailedInvoice)
	if err := os.WriteFile(filepath.Join(data, "company.yaml"),
		[]byte(relayCompany(relay.ln.Addr().String(), "  username: relay-user\n  password: \"decoy-from-file\"")), 0600); err != nil {
		t.Fatal(err)
	}
	env = append(env, "INVOICE_SMTP_PASSWORD=from-secret-manager")
	mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	want := base64.StdEncoding.EncodeToString([]byte("\x00relay-user\x00from-secret-manager"))
	auths := relay.authLines()
	if len(auths) != 1 || !strings.Contains(auths[0], want) {
		t.Errorf("the relay must authenticate with the environment password: %v", auths)
	}
}

func TestCLIMailTemplatesPerLanguage(t *testing.T) {
	requireFonts(t)
	issue := func(t *testing.T, languageLine string, templates map[string]string) string {
		t.Helper()
		relay := startFakeRelay(t)
		dir, data, env := mailDataDir(t, relay.ln.Addr().String(), languageLine+mailedInvoice)
		for lang, content := range templates {
			writeMailTemplate(t, data, lang, content)
		}
		mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
		msgs := relay.messages()
		if len(msgs) != 1 {
			t.Fatalf("the relay received %d messages, want 1", len(msgs))
		}
		return mailTextBody(t, msgs[0])
	}
	number := num("inv", 1)

	t.Run("the definition's language selects the template", func(t *testing.T) {
		body := issue(t, "language: de\n", map[string]string{
			"de": "DE-TEMPLATE {{ .InvoiceNumber }} {{ .CustomerName }} {{ .Total }}\n",
			"en": "EN-TEMPLATE {{ .InvoiceNumber }}\n",
		})
		if !strings.Contains(body, "DE-TEMPLATE "+number+" Acme Corp") || !strings.Contains(body, "89") {
			t.Errorf("body: %q", body)
		}
	})
	t.Run("the company language applies without one", func(t *testing.T) {
		body := issue(t, "", map[string]string{"de": "DE\n", "en": "EN-TEMPLATE {{ .InvoiceNumber }}\n"})
		if !strings.Contains(body, "EN-TEMPLATE "+number) {
			t.Errorf("body: %q", body)
		}
	})
	t.Run("without a template the built-in body is used", func(t *testing.T) {
		body := issue(t, "language: fr\n", map[string]string{"de": "DE-TEMPLATE\n"})
		if strings.Contains(body, "TEMPLATE") || !strings.Contains(body, number) {
			t.Errorf("body: %q", body)
		}
	})
}

// A broken template fails the delivery, not the issue: the document is
// issued, and the run delivers it once the template is fixed.
func TestCLIMailTemplateErrorsFailDelivery(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	dir, data, env := mailDataDir(t, relay.ln.Addr().String(), "language: fr\n"+mailedInvoice)
	writeMailTemplate(t, data, "fr", "{{ .InvoiceNumber ")
	_, stderr := mustFail(t, dir, env, "issue", "-fpdf", "acme-invoice")
	if !strings.Contains(stderr, "parsing the mail template") {
		t.Errorf("the error must name the template problem: %s", stderr)
	}
	if len(relay.messages()) != 0 {
		t.Error("no mail may be sent with a broken template")
	}
	number := num("inv", 1)
	if e := mustEntry(t, data, number); !e.DeliveryPending() {
		t.Fatalf("the document must be issued and pending: %+v", e)
	}
	writeMailTemplate(t, data, "fr", "Facture {{ .InvoiceNumber }}\n")
	mustRun(t, dir, env, "run", "-fpdf")
	if msgs := relay.messages(); len(msgs) != 1 || !strings.Contains(mailTextBody(t, msgs[0]), "Facture "+number) {
		t.Errorf("the run must deliver with the fixed template: %d messages", len(msgs))
	}
}

// language_overrides supplies the texts for the document's language —
// in the snapshot and in the mail body.
func TestCLILanguageOverrides(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	dir, data, env := mailDataDir(t, relay.ln.Addr().String(), mailedInvoice)
	appendCompany(t, data, `
language_overrides:
  en:
    payment_terms: "Payable within 14 days of the invoice date."
    payment_method: "Bank transfer"
    notice: "According to § 19 UStG, no VAT is charged."
`)
	if err := os.WriteFile(filepath.Join(data, "company.yaml"),
		[]byte(strings.Replace(readFile(t, filepath.Join(data, "company.yaml")), `payment_terms: "Payable within 14 days."`, `payment_terms: "Zahlbar innerhalb von 14 Tagen."`, 1)), 0600); err != nil {
		t.Fatal(err)
	}
	mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	snapshot := readFile(t, outFile(t, data, "*.yaml"))
	for _, want := range []string{"Payable within 14 days of the invoice date.", "Bank transfer", "According to § 19 UStG, no VAT is charged."} {
		if !strings.Contains(snapshot, want) {
			t.Errorf("snapshot lacks the override %q", want)
		}
	}
	if strings.Contains(snapshot, "Zahlbar") {
		t.Error("the snapshot carries the German default")
	}
	body := mailTextBody(t, relay.messages()[0])
	if !strings.Contains(body, "Payable within 14 days of the invoice date.") || strings.Contains(body, "Zahlbar") {
		t.Errorf("mail body: %q", body)
	}
}

// en_US, EN and en-GB all make an English PDF, so they all get the
// English sender texts and the English mail template (B10) — and a
// template written for the region itself still comes first.
func TestCLILanguageFormsShareTheEnglishTexts(t *testing.T) {
	requireFonts(t)
	const override = "Payable within 14 days of the invoice date."
	issue := func(t *testing.T, language string, templates map[string]string) (paymentTerms, body string) {
		t.Helper()
		relay := startFakeRelay(t)
		dir, data, env := mailDataDir(t, relay.ln.Addr().String(), "language: \""+language+"\"\n"+mailedInvoice)
		appendCompany(t, data, "\nlanguage_overrides:\n  en:\n    payment_terms: \""+override+"\"\n")
		for lang, content := range templates {
			writeMailTemplate(t, data, lang, content)
		}
		mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
		msgs := relay.messages()
		if len(msgs) != 1 {
			t.Fatalf("the relay received %d messages, want 1", len(msgs))
		}
		// The snapshot repeats the whole language_overrides block, so its
		// text says nothing: what counts is the effective payment_terms.
		var snapshot config.Config
		if err := config.DecodeYAML([]byte(readFile(t, outFile(t, data, "*.yaml"))), &snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot.PayTerms, mailTextBody(t, msgs[0])
	}

	for _, language := range []string{"en_US", "EN", "en-GB"} {
		t.Run(language, func(t *testing.T) {
			terms, body := issue(t, language, map[string]string{
				"en": "EN-TEMPLATE {{ .InvoiceNumber }} [{{ .Language }}] {{ .PaymentTerms }}\n",
			})
			if terms != override {
				t.Errorf("the English override did not apply: payment_terms = %q", terms)
			}
			if want := "EN-TEMPLATE " + num("inv", 1) + " [en] " + override; !strings.Contains(body, want) {
				t.Errorf("mail/en.tmpl was not used with the English texts: %q", body)
			}
		})
	}
	t.Run("a regional template comes first", func(t *testing.T) {
		_, body := issue(t, "en_US", map[string]string{"en_US": "US-TEMPLATE\n", "en": "EN-TEMPLATE\n"})
		if !strings.Contains(body, "US-TEMPLATE") || strings.Contains(body, "EN-TEMPLATE") {
			t.Errorf("body: %q", body)
		}
	})
}

// format.currency_symbol belongs to its document. Two documents issued
// by one process each print their own symbol — in the mail body and in a
// later resend, which renders nothing (B12).
func TestCLICurrencySymbolStaysWithItsDocument(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	// "acme-invoice" sorts first and sets the symbol; "other-invoice"
	// does not and must not inherit it.
	dir, data, env := mailDataDir(t, relay.ln.Addr().String(), "format:\n  currency_symbol: \"Euro \"\n"+mailedInvoice)
	writeDefinition(t, data, "other-invoice", mailedInvoice)
	mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice", "other-invoice")
	custom, plain := num("inv", 1), num("inv", 2)

	totalOf := func(t *testing.T, msg string) string {
		t.Helper()
		for _, line := range strings.Split(mailTextBody(t, msg), "\n") {
			if strings.HasPrefix(line, "Total: ") {
				return strings.TrimSpace(strings.TrimPrefix(line, "Total: "))
			}
		}
		t.Fatalf("the mail has no total:\n%s", mailTextBody(t, msg))
		return ""
	}
	issued := relay.messages()
	if len(issued) != 2 {
		t.Fatalf("the relay received %d messages, want 2", len(issued))
	}
	if got := totalOf(t, issued[0]); got != "Euro 89.00" {
		t.Errorf("%s: total %q, want its own symbol", custom, got)
	}
	if got := totalOf(t, issued[1]); got != "€89.00" {
		t.Errorf("%s: total %q, want the standard symbol (the other document's symbol leaked)", plain, got)
	}

	mustRun(t, dir, env, "send", custom)
	mustRun(t, dir, env, "send", plain)
	resent := relay.messages()
	if len(resent) != 4 {
		t.Fatalf("the relay received %d messages, want 4", len(resent))
	}
	if got := totalOf(t, resent[2]); got != "Euro 89.00" {
		t.Errorf("%s resent: total %q, want the symbol it was issued with", custom, got)
	}
	if got := totalOf(t, resent[3]); got != "€89.00" {
		t.Errorf("%s resent: total %q, want the standard symbol", plain, got)
	}
}

// mail: in company.yaml is the default; a definition opts out or adds
// carbon copies.
func TestCLIMailCompanyDefault(t *testing.T) {
	requireFonts(t)
	withDefault := func(t *testing.T, relay *fakeRelay, definition string) (string, string, []string) {
		dir, data, env := mailDataDir(t, relay.ln.Addr().String(), definition)
		appendCompany(t, data, "\nmail: true\n")
		return dir, data, env
	}
	plain := strings.Replace(mailedInvoice, "mail: true\n", "", 1)

	t.Run("the default mails", func(t *testing.T) {
		relay := startFakeRelay(t)
		dir, _, env := withDefault(t, relay, plain)
		mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
		if n := len(relay.messages()); n != 1 {
			t.Fatalf("relay got %d", n)
		}
	})
	t.Run("an opt-out is recorded and never mailed", func(t *testing.T) {
		relay := startFakeRelay(t)
		dir, data, env := withDefault(t, relay, plain+"mail: false\n")
		mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
		mustRun(t, dir, env, "run", "-fpdf")
		if n := len(relay.messages()); n != 0 {
			t.Fatalf("mail: false must not mail, relay got %d", n)
		}
		if !strings.Contains(readFile(t, outFile(t, data, "*.yaml")), "mail: false") {
			t.Error("the snapshot records the opt-out")
		}
		if e := mustEntry(t, data, num("inv", 1)); e.Issued.Deliver {
			t.Error("the ledger records no delivery request")
		}
	})
	t.Run("carbon copies on top of the default", func(t *testing.T) {
		relay := startFakeRelay(t)
		dir, _, env := withDefault(t, relay, plain+"mail:\n  cc: [billing@client.de]\n")
		mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
		if msgs := relay.messages(); len(msgs) != 1 || !strings.Contains(msgs[0], "billing@client.de") {
			t.Errorf("relay got %d messages", len(msgs))
		}
	})
}

// A TOML definition asks for delivery like a YAML one: mail = true, or a
// [mail] table that adds carbon copies (B13).
func TestCLIMailInTOMLDefinitions(t *testing.T) {
	requireFonts(t)
	// The customer is inline: a TOML definition cannot reference a
	// customer file yet (TODO N8).
	const body = `
[customer]
name = "Acme Corp"
email = "jane@client.de"
address = "Road 1"
zip = "12345"
city = "Munich"
country = "DE"

[invoice]
due_days = 14

[[items]]
product = "hosting"
quantity = 1
`
	issue := func(t *testing.T, mailKey string) (*fakeRelay, string) {
		t.Helper()
		relay := startFakeRelay(t)
		dir, data, env := mailDataDir(t, relay.ln.Addr().String(), mailedInvoice)
		if err := os.Remove(filepath.Join(data, "invoices", "acme-invoice.yaml")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "invoices", "acme-invoice.toml"), []byte(mailKey+body), 0600); err != nil {
			t.Fatal(err)
		}
		return relay, mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	}

	t.Run("mail = true", func(t *testing.T) {
		relay, stdout := issue(t, "mail = true\n")
		if msgs := relay.messages(); len(msgs) != 1 || !strings.Contains(msgs[0], "To: <jane@client.de>") {
			t.Fatalf("relay got %d messages; output:\n%s", len(msgs), stdout)
		}
	})
	t.Run("a [mail] table with cc mails the customer and the copy", func(t *testing.T) {
		relay, stdout := issue(t, "[mail]\ncc = [\"billing@client.de\"]\n")
		msgs := relay.messages()
		if len(msgs) != 1 || !strings.Contains(msgs[0], "billing@client.de") {
			t.Fatalf("relay got %d messages; output:\n%s", len(msgs), stdout)
		}
	})
	t.Run("mail = false mails nothing", func(t *testing.T) {
		relay, _ := issue(t, "mail = false\n")
		if n := len(relay.messages()); n != 0 {
			t.Errorf("relay got %d messages", n)
		}
	})
}

// An offer is mailed with its own title, its own terms instead of the
// payment terms, and its own template from mail/offer/.
func TestCLIOfferMail(t *testing.T) {
	requireFonts(t)
	t.Run("built-in body", func(t *testing.T) {
		relay := startFakeRelay(t)
		dir, data, env := mailDataDir(t, relay.ln.Addr().String(), "kind: offer\n"+mailedInvoice)
		appendCompany(t, data, "offer_terms: \"Reply to accept.\"\n")
		writeMailTemplate(t, data, "en", "INVOICE-TEMPLATE {{ .InvoiceNumber }}\n")
		mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
		msgs := relay.messages()
		if len(msgs) != 1 {
			t.Fatalf("relay got %d", len(msgs))
		}
		if !strings.Contains(msgs[0], "Subject: Quote "+num("off", 1)) {
			t.Errorf("subject:\n%.300s", msgs[0])
		}
		body := mailTextBody(t, msgs[0])
		if strings.Contains(body, "Payable") || strings.Contains(body, "INVOICE-TEMPLATE") || !strings.Contains(body, "Reply to accept.") {
			t.Errorf("an offer's mail has the offer terms and never the invoice template: %q", body)
		}
	})
	t.Run("offer template", func(t *testing.T) {
		relay := startFakeRelay(t)
		dir, data, env := mailDataDir(t, relay.ln.Addr().String(), "kind: offer\n"+mailedInvoice)
		appendCompany(t, data, "offer_terms: \"Reply to accept.\"\n")
		if err := os.MkdirAll(filepath.Join(data, "mail", "offer"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(data, "mail", "offer", "en.tmpl"), []byte("OFFER {{ .InvoiceNumber }} {{ .OfferTerms }} [{{ .PaymentTerms }}]\n"), 0600); err != nil {
			t.Fatal(err)
		}
		mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
		if body := mailTextBody(t, relay.messages()[0]); !strings.Contains(body, "OFFER "+num("off", 1)+" Reply to accept. []") {
			t.Errorf("offer template body: %q", body)
		}
	})
}

// The Portuguese offer title has a cedilla: the attachment name must
// reach the mail client as a parameter a standard parser can read (B16).
func TestCLIAttachmentNameWithCedilla(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	dir, _, env := mailDataDir(t, relay.ln.Addr().String(), "kind: offer\nlanguage: pt\n"+mailedInvoice)
	mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	msgs := relay.messages()
	if len(msgs) != 1 {
		t.Fatalf("the relay received %d messages, want 1", len(msgs))
	}
	m, err := mail.ReadMessage(strings.NewReader(msgs[0]))
	if err != nil {
		t.Fatal(err)
	}
	_, params, err := mime.ParseMediaType(m.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	parts := multipart.NewReader(m.Body, params["boundary"])
	if _, err := parts.NextPart(); err != nil { // the text part
		t.Fatal(err)
	}
	attachment, err := parts.NextPart()
	if err != nil {
		t.Fatal(err)
	}
	disposition := attachment.Header.Get("Content-Disposition")
	_, dispositionParams, err := mime.ParseMediaType(disposition)
	if want := "Orçamento " + num("off", 1) + ".pdf"; err != nil || dispositionParams["filename"] != want {
		t.Errorf("Content-Disposition %q reads as %q (%v), want %q", disposition, dispositionParams["filename"], err, want)
	}
	if !strings.Contains(disposition, "filename*=utf-8''Or%C3%A7amento%20off-") {
		t.Errorf("the name is not an RFC 2231 parameter: %q", disposition)
	}
}

// A language is only used in a template path when it looks like a
// language code.
func TestCLIMailLanguageNeverBecomesAPath(t *testing.T) {
	requireFonts(t)
	relay := startFakeRelay(t)
	dir, data, env := mailDataDir(t, relay.ln.Addr().String(), "language: \"../evil\"\n"+mailedInvoice)
	if err := os.WriteFile(filepath.Join(data, "evil.tmpl"), []byte("EVIL TEMPLATE\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mustRun(t, dir, env, "issue", "-fpdf", "acme-invoice")
	if body := mailTextBody(t, relay.messages()[0]); strings.Contains(body, "EVIL") {
		t.Errorf("a template outside mail/ was read: %q", body)
	}
}

func TestCLIPaperlessUpload(t *testing.T) {
	requireFonts(t)
	dir, data, env := setupDataDir(t)
	writeDefinition(t, data, "hosting", hostingInvoice)

	var mu sync.Mutex
	uploaded := false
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
		mu.Lock()
		uploaded = true
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	paperlessYAML := "url: \"" + server.URL + "\"\napi_key: \"test-key\"\ntags:\n  - \"Invoices\"\n"
	if err := os.WriteFile(filepath.Join(data, "paperless.yaml"), []byte(paperlessYAML), 0600); err != nil {
		t.Fatal(err)
	}
	stdout := mustRun(t, dir, env, "issue", "-fpdf", "-paperless", "hosting")
	mu.Lock()
	defer mu.Unlock()
	if !uploaded || !strings.Contains(stdout, "Uploaded to Paperless") {
		t.Errorf("the issued PDF must be uploaded: %s", stdout)
	}
}
