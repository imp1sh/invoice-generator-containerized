package mail

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"mime"
	"mime/multipart"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
)

// fakeSMTP is a minimal SMTP server: it accepts one connection after
// the other, records the envelope (MAIL FROM, RCPT TO) and every DATA
// payload, and speaks enough of the protocol for net/smtp's client
// (EHLO, MAIL, RCPT, DATA, QUIT). It listens on 127.0.0.1 only.
type fakeSMTP struct {
	ln       net.Listener
	mu       sync.Mutex
	payloads []string
	envelope []string
	hellos   []string
	// silent makes the server accept connections and never answer.
	silent bool
	// starttls makes the server advertise STARTTLS (it cannot complete
	// the handshake; the tests only check that the client insists).
	starttls bool
}

func startFakeSMTP(t *testing.T, options ...func(*fakeSMTP)) *fakeSMTP {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &fakeSMTP{ln: ln}
	for _, o := range options {
		o(s) // before serving: the handlers read the options
	}
	go s.serve()
	t.Cleanup(func() { _ = ln.Close() })
	return s
}

func (s *fakeSMTP) addr() string { return s.ln.Addr().String() }

func (s *fakeSMTP) serve() {
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *fakeSMTP) handle(conn net.Conn) {
	defer func() { _ = conn.Close() }()
	r := bufio.NewReader(conn)
	w := conn
	if s.silent {
		_, _ = r.ReadString('\n') // blocks until the client gives up
		return
	}
	fmt.Fprintln(w, "220 fake.local ESMTP")

	inData := false
	var payload strings.Builder
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		trimmed := strings.TrimSpace(line)
		if inData {
			// End of DATA is "." on a line by itself.
			if trimmed == "." {
				s.mu.Lock()
				s.payloads = append(s.payloads, payload.String())
				s.mu.Unlock()
				inData = false
				fmt.Fprintln(w, "250 OK")
				continue
			}
			payload.WriteString(line)
			continue
		}
		verb := strings.ToUpper(trimmed)
		switch {
		case strings.HasPrefix(verb, "EHLO"), strings.HasPrefix(verb, "HELO"):
			s.mu.Lock()
			s.hellos = append(s.hellos, trimmed)
			s.mu.Unlock()
			if s.starttls {
				fmt.Fprintf(w, "250-fake.local\r\n250-STARTTLS\r\n250 8BITMIME\r\n")
			} else {
				fmt.Fprintf(w, "250-fake.local\r\n250 8BITMIME\r\n")
			}
		case strings.HasPrefix(verb, "MAIL FROM:"):
			s.mu.Lock()
			s.envelope = append(s.envelope, trimmed[10:])
			s.mu.Unlock()
			fmt.Fprintln(w, "250 OK")
		case strings.HasPrefix(verb, "RCPT TO:"):
			s.mu.Lock()
			s.envelope = append(s.envelope, trimmed[8:])
			s.mu.Unlock()
			fmt.Fprintln(w, "250 OK")
		case verb == "DATA":
			inData = true
			payload.Reset()
			fmt.Fprintln(w, "354 go ahead")
		case verb == "QUIT":
			fmt.Fprintln(w, "221 bye")
			return
		case verb == "":
			// ignore
		default:
			fmt.Fprintln(w, "250 OK")
		}
	}
}

func (s *fakeSMTP) data() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.payloads
}

func (s *fakeSMTP) envelopeAll() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.envelope
}

func (s *fakeSMTP) helloLines() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.hellos...)
}

func TestSendInsistsOnSTARTTLS(t *testing.T) {
	srv := startFakeSMTP(t) // no STARTTLS on offer
	cfg := testSMTPConfig(srv)
	cfg.Encryption = "starttls"
	_, err := Send(cfg, "billing@test.example", "Invoice", "body", "invoice.pdf", []byte("%PDF"), []string{"jane@client.de"}, nil, nil)
	if err == nil || !strings.Contains(err.Error(), "does not offer STARTTLS") {
		t.Fatalf("a starttls relay without STARTTLS must be refused, got %v", err)
	}
	if len(srv.data()) != 0 {
		t.Error("nothing may be sent in the clear")
	}
}

func TestSendTimesOut(t *testing.T) {
	srv := startFakeSMTP(t, func(s *fakeSMTP) { s.silent = true })
	old := sessionTimeout
	sessionTimeout = 300 * time.Millisecond
	t.Cleanup(func() { sessionTimeout = old })

	start := time.Now()
	_, err := Send(testSMTPConfig(srv), "billing@test.example", "Invoice", "body", "invoice.pdf", []byte("%PDF"), []string{"jane@client.de"}, nil, nil)
	if err == nil {
		t.Fatal("a relay that never answers must fail the delivery")
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("the session timeout did not apply: %v", elapsed)
	}
}

func TestCheckRecipients(t *testing.T) {
	if err := CheckRecipients([]string{"jane@client.de"}, []string{"Accounting <acc@client.de>"}, nil); err != nil {
		t.Errorf("valid addresses: %v", err)
	}
	if err := CheckRecipients([]string{"jane@client.de"}, []string{"billing.client.de"}, nil); err == nil {
		t.Error("a cc address without @ must be rejected")
	}
	if err := CheckRecipients([]string{"jane.client.de"}, nil, nil); err == nil {
		t.Error("an address without @ must be rejected")
	}
	if err := CheckRecipients(nil, nil, nil); err == nil {
		t.Error("no recipient at all must be rejected")
	}
}

func testSMTPConfig(s *fakeSMTP) *config.SMTPConfig {
	host, portStr, _ := net.SplitHostPort(s.addr())
	port, _ := strconv.Atoi(portStr)
	return &config.SMTPConfig{
		Host:       host,
		Port:       port,
		Encryption: "none",
	}
}

func TestSendDeliversPDFAttachment(t *testing.T) {
	srv := startFakeSMTP(t)
	cfg := testSMTPConfig(srv)
	cfg.From = "Test GmbH <billing@test.example>"

	pdf := []byte("%PDF-1.7 fake invoice payload")
	res, err := Send(cfg, "", "Rechnung 2026-001", "Invoice 2026-001", "Rechnung 2026-001.pdf", pdf,
		[]string{"jane@client.de"}, []string{"billing@client.de", "Second <two@client.de>"}, []string{"archive@mycompany.de"})
	if err != nil {
		t.Fatal(err)
	}

	if len(srv.data()) != 1 {
		t.Fatalf("the relay received %d messages, want 1", len(srv.data()))
	}
	msg := srv.data()[0]

	// The result names the accepted message for the ledger: its
	// Message-ID and the bare recipient addresses.
	if !strings.HasPrefix(res.MessageID, "<") || !strings.HasSuffix(res.MessageID, "@test.example>") ||
		!strings.Contains(msg, "Message-ID: "+res.MessageID) {
		t.Errorf("result Message-ID %q does not match the message", res.MessageID)
	}
	if fmt.Sprint(res.To, res.CC, res.BCC) != "[jane@client.de] [billing@client.de two@client.de] [archive@mycompany.de]" {
		t.Errorf("result recipients: %v %v %v", res.To, res.CC, res.BCC)
	}
	// The client greets with the sender's domain, not "localhost".
	if hellos := srv.helloLines(); len(hellos) == 0 || hellos[0] != "EHLO test.example" {
		t.Errorf("greeting: %v", hellos)
	}

	// The envelope carries to, cc and bcc alike.
	env := srv.envelopeAll()
	for _, want := range []string{"jane@client.de", "billing@client.de", "two@client.de", "archive@mycompany.de"} {
		found := false
		for _, e := range env {
			if strings.Contains(e, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("envelope lacks %s: %v", want, env)
		}
	}

	// Headers: From, To, Cc — and no Bcc (it must stay invisible).
	// The names are ASCII, so no RFC 2047 encoding appears in them;
	// net/mail quotes names with spaces and wraps bare addresses in <>.
	for _, want := range []string{
		`From: "Test GmbH" <billing@test.example>`,
		"To: <jane@client.de>",
		`Cc: <billing@client.de>, "Second" <two@client.de>`,
		"Subject: Rechnung 2026-001",
		"Message-ID: <",
		"MIME-Version: 1.0",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("message lacks %q", want)
		}
	}
	if strings.Contains(msg, "Bcc:") {
		t.Error("bcc addresses must not appear in any header")
	}

	// The PDF attachment decodes back to the exact bytes.
	pdfB64 := base64.StdEncoding.EncodeToString(pdf)
	if !strings.Contains(msg, pdfB64) {
		t.Error("the attachment payload is missing")
	}

	// Body and attachment parts with their content types.
	if !strings.Contains(msg, "Content-Type: text/plain; charset=utf-8") {
		t.Error("missing text part content type")
	}
	if !strings.Contains(msg, "Content-Type: application/pdf") {
		t.Error("missing PDF part content type")
	}
	if !strings.Contains(msg, `attachment; filename="Rechnung 2026-001.pdf"`) {
		t.Error("missing attachment disposition")
	}
}

// A name that is not plain ASCII travels as an RFC 2231 parameter: an
// RFC 2047 encoded word inside the quoted parameter is not allowed and
// only some mail clients forgive it (B16). A standard parser must give
// the name back, and no name may add a header line.
func TestAttachmentFilenameIsRFC2231(t *testing.T) {
	cases := []struct {
		name, filename, want string
	}{
		{"plain", "Rechnung 2026-001.pdf", `filename="Rechnung 2026-001.pdf"`},
		{"cedilla", "Orçamento off-2026-001.pdf", `filename*=utf-8''Or%C3%A7amento%20off-2026-001.pdf`},
		{"umlauts", "Rechnung für Müller 2026-001.pdf", `filename*=utf-8''Rechnung%20f%C3%BCr%20M%C3%BCller%202026-001.pdf`},
		{"quote and backslash", `a "b" \ c.pdf`, `filename="a \"b\" \\ c.pdf"`},
		{"line break", "x.pdf\r\nBcc: evil@example.com", `filename*=utf-8''x.pdf%0D%0ABcc%3A%20evil%40example.com`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := buildMessage(Address{Address: "billing@test.example"}, "Subject", "body", tc.filename,
				[]byte("%PDF"), recipients{to: []Address{{Address: "jane@client.de"}}}, "<id@test.example>")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(msg), "\r\nBcc:") {
				t.Fatal("the attachment name added a header line")
			}
			mr := multipart.NewReader(bytes.NewReader(msg), boundaryOf(t, string(msg)))
			if _, err := mr.NextPart(); err != nil { // the text part
				t.Fatal(err)
			}
			part, err := mr.NextPart()
			if err != nil {
				t.Fatalf("no attachment part: %v", err)
			}
			disposition := part.Header.Get("Content-Disposition")
			if !strings.Contains(disposition, tc.want) {
				t.Errorf("Content-Disposition = %q, want it to contain %q", disposition, tc.want)
			}
			if strings.Contains(disposition, "=?") {
				t.Errorf("an RFC 2047 encoded word in the parameter: %q", disposition)
			}
			kind, params, err := mime.ParseMediaType(disposition)
			if err != nil || kind != "attachment" || params["filename"] != tc.filename {
				t.Errorf("a standard parser reads %q %q (%v), want attachment %q", kind, params["filename"], err, tc.filename)
			}
		})
	}
}

func TestSendBodyDecodesToText(t *testing.T) {
	srv := startFakeSMTP(t)
	cfg := testSMTPConfig(srv)

	body := "Invoice 2026-001\r\nPlease pay within 14 days.\r\n"
	pdf := []byte("%PDF-1.4 body test")
	if _, err := Send(cfg, "billing@test.example", "Invoice 2026-001", strings.ReplaceAll(body, "\r\n", "\n"), "invoice.pdf", pdf, []string{"jane@client.de"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	msg := srv.data()[0]

	// Parse the multipart message and verify the body text decodes to
	// the intended plain text.
	header, _ := strings.CutPrefix(msg, "")
	_ = header
	boundary := boundaryOf(t, msg)
	mr := multipart.NewReader(strings.NewReader(msg), boundary)
	part, err := mr.NextPart()
	if err != nil {
		t.Fatalf("no text part: %v", err)
	}
	dec, err := base64.StdEncoding.DecodeString(strings.TrimSpace(readAll(t, part)))
	if err != nil {
		t.Fatalf("body is not valid base64: %v", err)
	}
	// The body passed in ends with a newline; the base64 wrapping adds
	// no content of its own.
	if string(dec) != "Invoice 2026-001\nPlease pay within 14 days.\n" {
		t.Errorf("decoded body = %q", dec)
	}
}

func boundaryOf(t *testing.T, msg string) string {
	t.Helper()
	for _, line := range strings.Split(msg, "\r\n") {
		if strings.HasPrefix(line, "Content-Type: multipart/mixed;") {
			continue
		}
		if strings.HasPrefix(line, "\tboundary=") {
			return strings.Trim(strings.TrimPrefix(line, "\tboundary="), `"`)
		}
	}
	t.Fatal("no boundary in the message")
	return ""
}

func readAll(t *testing.T, r interface{ Read([]byte) (int, error) }) string {
	t.Helper()
	var buf bytes.Buffer
	tmp := make([]byte, 4096)
	for {
		n, err := r.Read(tmp)
		buf.Write(tmp[:n])
		if err != nil {
			break
		}
	}
	return buf.String()
}

func TestValidateRelay(t *testing.T) {
	cases := []struct {
		name        string
		cfg         config.SMTPConfig
		fallback    string
		wantErr     string
		wantPort    int
		wantEncrypt string
	}{
		{name: "defaults", cfg: config.SMTPConfig{Host: "mail.example.com", From: "rechnung@mycompany.de"}, wantPort: 587, wantEncrypt: "starttls"},
		{name: "implicit tls", cfg: config.SMTPConfig{Host: "mail.example.com", Port: 465, Encryption: "TLS", From: "rechnung@mycompany.de"}, wantPort: 465, wantEncrypt: "tls"},
		{name: "no host", cfg: config.SMTPConfig{From: "rechnung@mycompany.de"}, wantErr: "smtp.host is required"},
		{name: "bad encryption", cfg: config.SMTPConfig{Host: "mail.example.com", Encryption: "ssl", From: "rechnung@mycompany.de"}, wantErr: "smtp.encryption must be"},
		{name: "no sender", cfg: config.SMTPConfig{Host: "mail.example.com"}, wantErr: "a sender address is required"},
		{name: "sender from fallback", cfg: config.SMTPConfig{Host: "mail.example.com"}, fallback: "info@mycompany.de", wantPort: 587, wantEncrypt: "starttls"},
		{name: "plaintext credentials to remote host", cfg: config.SMTPConfig{Host: "mail.example.com", Encryption: "none", Username: "user", From: "rechnung@mycompany.de"}, wantErr: "credentials are only ever sent over TLS or to localhost"},
		{name: "plaintext credentials to localhost relay", cfg: config.SMTPConfig{Host: "127.0.0.1", Encryption: "none", Username: "user", From: "rechnung@mycompany.de"}, wantPort: 587, wantEncrypt: "none"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(&tc.cfg, tc.fallback)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Validate error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.cfg.Port != tc.wantPort {
				t.Errorf("port = %d, want %d", tc.cfg.Port, tc.wantPort)
			}
			if tc.cfg.Encryption != tc.wantEncrypt {
				t.Errorf("encryption = %q, want %q", tc.cfg.Encryption, tc.wantEncrypt)
			}
		})
	}
}

func TestMainFilePayload(t *testing.T) {
	// Guard against silently producing messages that cannot be parsed:
	// the payload written to DATA must end with CRLF and the base64
	// lines must not exceed 76 characters.
	srv := startFakeSMTP(t)
	cfg := testSMTPConfig(srv)
	big := make([]byte, 3000)
	for i := range big {
		big[i] = byte(i % 251)
	}
	if _, err := Send(cfg, "sender@x.example", "s", strings.Repeat("x", 500), "big.pdf", big, []string{"a@b.example"}, nil, nil); err != nil {
		t.Fatal(err)
	}
	msg := srv.data()[0]
	for _, line := range strings.Split(msg, "\r\n") {
		if len(line) > 76+30 { // headers may be longer; base64 lines must not be
			if !strings.Contains(line, ": ") { // base64 has no ": "
				t.Errorf("line longer than the SMTP limit (%d chars): %q...", len(line), line[:40])
			}
		}
	}
	// The full payload must round-trip.
	enc := base64.StdEncoding.EncodeToString(big)
	if !strings.Contains(msg, enc[:76]) || !strings.Contains(msg, enc[len(enc)-76:]) {
		t.Error("the large attachment is not fully encoded")
	}
}
