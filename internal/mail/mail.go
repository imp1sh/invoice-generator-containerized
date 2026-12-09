// Package mail sends the generated invoice PDF to the customer via the
// SMTP relay configured in company.yaml (smtp: block). Delivery is part
// of issuing an invoice marked mail: true — the only traffic besides
// the optional Paperless upload this tool ever generates.

package mail

import (
	"bytes"
	"crypto/rand"
	"crypto/tls"
	"encoding/base64"
	"fmt"
	"mime"
	"mime/multipart"
	"net"
	netmail "net/mail"
	netsmtp "net/smtp"
	"net/textproto"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
)

// Validate checks the relay settings of an SMTP config that is about to
// be used. Port and encryption default to 587/starttls; host and a
// sender address are mandatory — an invoice must never silently go
// undelivered because of a half-configured relay. It normalizes the
// encryption value in place.
func Validate(cfg *config.SMTPConfig, fallbackFrom string) error {
	if cfg.Host == "" {
		return fmt.Errorf("smtp.host is required to send mail (configure the relay in company.yaml)")
	}
	if cfg.Port <= 0 {
		cfg.Port = 587
	}
	switch strings.ToLower(strings.TrimSpace(cfg.Encryption)) {
	case "", "starttls":
		cfg.Encryption = "starttls"
	case "tls", "none":
		cfg.Encryption = strings.ToLower(strings.TrimSpace(cfg.Encryption))
	default:
		return fmt.Errorf("smtp.encryption must be starttls (default), tls or none, got %q", cfg.Encryption)
	}
	if cfg.Encryption == "none" && cfg.Username != "" && !isLocalhost(cfg.Host) {
		// net/smtp refuses to send credentials over an unencrypted
		// connection to a non-local host — surface that as a config
		// error before generating an invoice that cannot be delivered.
		return fmt.Errorf("smtp.encryption \"none\" with a username: credentials are only ever sent over TLS or to localhost — use starttls or tls")
	}
	if strings.TrimSpace(cfg.From) == "" && strings.TrimSpace(fallbackFrom) == "" {
		return fmt.Errorf("a sender address is required to send mail: set smtp.from (or company.email)")
	}
	return nil
}

func isLocalhost(host string) bool {
	return host == "localhost" || host == "127.0.0.1" || host == "::1"
}

// Address is one parsed recipient or sender: the display name is kept
// separately from the bare address used in the SMTP envelope.
type Address struct {
	Name    string
	Address string
}

// recipients carries the parsed addresses. envelope lists every
// address that gets the mail (to, cc and bcc alike — the headers
// control what each recipient sees; bcc gets no header).
type recipients struct {
	to, cc, bcc []Address
	envelope    []string
}

// Result describes an accepted message: its Message-ID and the bare
// recipient addresses, for the ledger's delivery record.
type Result struct {
	MessageID string
	To        []string
	CC        []string
	BCC       []string
}

// Timeouts of one SMTP session. A relay that accepts the connection but
// never answers must not hold the ledger lock until the job deadline.
var (
	dialTimeout    = 30 * time.Second
	sessionTimeout = 2 * time.Minute
)

// Send delivers the invoice PDF via the configured relay: to the
// customer's address, carbon-copying cc (additional receivers from the
// invoice definition) and bcc (audit copies from company.yaml). The
// message carries a plain-text body and the base64-encoded PDF
// attachment with the given filename. from is the fallback sender
// address when the relay configures none (company.email).
func Send(cfg *config.SMTPConfig, from, subject, body, filename string, attachment []byte, to, cc, bcc []string) (Result, error) {
	if err := Validate(cfg, from); err != nil {
		return Result{}, err
	}
	sender, err := senderAddress(cfg.From, from)
	if err != nil {
		return Result{}, err
	}
	r, err := prepareRecipients(to, cc, bcc)
	if err != nil {
		return Result{}, err
	}
	msgID, err := messageID(sender.Address)
	if err != nil {
		return Result{}, err
	}
	msg, err := buildMessage(sender, subject, body, filename, attachment, r, msgID)
	if err != nil {
		return Result{}, err
	}
	if err := deliver(cfg, sender.Address, r.envelope, msg); err != nil {
		return Result{}, err
	}
	return Result{MessageID: msgID, To: bare(r.to), CC: bare(r.cc), BCC: bare(r.bcc)}, nil
}

// CheckRecipients parses every address the way Send does, so a typo in
// a customer or cc address is found before a number is assigned, not
// when the invoice is already issued.
func CheckRecipients(to, cc, bcc []string) error {
	_, err := prepareRecipients(to, cc, bcc)
	return err
}

func bare(addrs []Address) []string {
	out := make([]string, len(addrs))
	for i, a := range addrs {
		out[i] = a.Address
	}
	return out
}

// deliver runs one SMTP session with timeouts. With encryption
// "starttls" the relay must offer STARTTLS: the invoice carries personal
// data and bank details and is never sent in the clear because a relay
// (or someone in between) left the extension out.
func deliver(cfg *config.SMTPConfig, from string, envelope []string, msg []byte) error {
	addr := net.JoinHostPort(cfg.Host, strconv.Itoa(cfg.Port))
	dialer := &net.Dialer{Timeout: dialTimeout}
	tlsConfig := &tls.Config{ServerName: cfg.Host, MinVersion: tls.VersionTLS12}
	var (
		conn net.Conn
		err  error
	)
	if cfg.Encryption == "tls" {
		conn, err = tls.DialWithDialer(dialer, "tcp", addr, tlsConfig)
	} else {
		conn, err = dialer.Dial("tcp", addr)
	}
	if err != nil {
		return fmt.Errorf("could not reach the SMTP relay %s: %v", addr, err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(sessionTimeout)); err != nil {
		return err
	}
	c, err := netsmtp.NewClient(conn, cfg.Host)
	if err != nil {
		return fmt.Errorf("SMTP relay %s: %v", addr, err)
	}
	defer func() { _ = c.Close() }()
	if err := c.Hello(heloName(from)); err != nil {
		return fmt.Errorf("SMTP relay %s: %v", addr, err)
	}
	if cfg.Encryption == "starttls" {
		if ok, _ := c.Extension("STARTTLS"); !ok {
			return fmt.Errorf("the SMTP relay %s does not offer STARTTLS — refusing to send the invoice unencrypted (use encryption: tls, or none only for a trusted local relay)", addr)
		}
		if err := c.StartTLS(tlsConfig); err != nil {
			return fmt.Errorf("STARTTLS with %s: %v", addr, err)
		}
	}
	if cfg.Username != "" {
		if err := c.Auth(netsmtp.PlainAuth("", cfg.Username, cfg.Password, cfg.Host)); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	for _, rcpt := range envelope {
		if err := c.Rcpt(rcpt); err != nil {
			return err
		}
	}
	data, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := data.Write(msg); err != nil {
		return err
	}
	if err := data.Close(); err != nil {
		return err
	}
	_ = c.Quit() // the message is accepted; a failed QUIT changes nothing
	return nil
}

// heloName is the name the client greets the relay with: the sender's
// domain rather than net/smtp's "localhost", which some relays reject.
func heloName(from string) string {
	if at := strings.LastIndex(from, "@"); at >= 0 && at+1 < len(from) {
		return from[at+1:]
	}
	return "localhost"
}

// senderAddress resolves the sender: smtp.from wins, falling back to
// the company email. "Name <address>" is accepted for both.
func senderAddress(fromCfg, fallback string) (Address, error) {
	s := strings.TrimSpace(fromCfg)
	if s == "" {
		s = strings.TrimSpace(fallback)
	}
	a, err := netmail.ParseAddress(s)
	if err != nil {
		return Address{}, fmt.Errorf("sender address %q: %v", s, err)
	}
	return Address{Name: a.Name, Address: a.Address}, nil
}

func prepareRecipients(to, cc, bcc []string) (recipients, error) {
	var r recipients
	for _, list := range []struct {
		src  []string
		dst  *[]Address
		what string
	}{{to, &r.to, "customer email"}, {cc, &r.cc, "cc"}, {bcc, &r.bcc, "bcc"}} {
		for _, addr := range list.src {
			a, err := netmail.ParseAddress(strings.TrimSpace(addr))
			if err != nil {
				return recipients{}, fmt.Errorf("%s address %q: %v", list.what, addr, err)
			}
			*list.dst = append(*list.dst, Address{Name: a.Name, Address: a.Address})
			r.envelope = append(r.envelope, a.Address)
		}
	}
	if len(r.to) == 0 {
		return recipients{}, fmt.Errorf("no recipient address to send the invoice to")
	}
	return r, nil
}

// buildMessage assembles the RFC 5322 message: the headers, the
// plain-text body part and the base64-encoded PDF attachment. Headers
// use RFC 2047 encoding where non-ASCII appears (company names with
// umlauts, for instance).
func buildMessage(sender Address, subject, body, filename string, attachment []byte, r recipients, msgID string) ([]byte, error) {
	buf := &bytes.Buffer{}

	fmt.Fprintf(buf, "From: %s\r\n", formatAddress(sender))
	if len(r.to) > 0 {
		fmt.Fprintf(buf, "To: %s\r\n", joinAddresses(r.to))
	}
	if len(r.cc) > 0 {
		fmt.Fprintf(buf, "Cc: %s\r\n", joinAddresses(r.cc))
	}
	// bcc addresses deliberately get no header: they receive the mail
	// without appearing in it.
	fmt.Fprintf(buf, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", subject))
	fmt.Fprintf(buf, "Date: %s\r\n", time.Now().Format(time.RFC1123Z))
	fmt.Fprintf(buf, "Message-ID: %s\r\n", msgID)
	buf.WriteString("MIME-Version: 1.0\r\n")
	fmt.Fprintf(buf, "Content-Type: %s\r\n\r\n", multipartContentType())

	mp := multipart.NewWriter(buf)
	if err := mp.SetBoundary(boundary()); err != nil {
		return nil, err
	}

	textPart, err := mp.CreatePart(textproto.MIMEHeader{
		"Content-Type":              {"text/plain; charset=utf-8"},
		"Content-Transfer-Encoding": {"base64"},
	})
	if err != nil {
		return nil, err
	}
	if err := writeBase64(textPart, []byte(body)); err != nil {
		return nil, err
	}

	pdfPart, err := mp.CreatePart(textproto.MIMEHeader{
		"Content-Type":              {"application/pdf"},
		"Content-Transfer-Encoding": {"base64"},
		"Content-Disposition":       {contentDisposition(filename)},
	})
	if err != nil {
		return nil, err
	}
	if err := writeBase64(pdfPart, attachment); err != nil {
		return nil, err
	}
	if err := mp.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// boundary returns one random multipart boundary, computed once per
// process and formatted into the Content-Type header by
// multipartContentType.
var (
	once          sync.Once
	boundaryValue string
)

func boundary() string {
	once.Do(setBoundary)
	return boundaryValue
}

func setBoundary() {
	var b [15]byte
	if _, err := rand.Read(b[:]); err != nil {
		boundaryValue = strconv.FormatInt(time.Now().UnixNano(), 36)
	} else {
		boundaryValue = fmt.Sprintf("%x", b)
	}
}

func multipartContentType() string {
	return fmt.Sprintf("multipart/mixed;\r\n\tboundary=%q", boundary())
}

func joinAddresses(addrs []Address) string {
	parts := make([]string, len(addrs))
	for i, a := range addrs {
		parts[i] = formatAddress(a)
	}
	return strings.Join(parts, ", ")
}

// formatAddress renders "Name <a@b>" with the display name RFC 2047
// encoded when it contains non-ASCII characters.
func formatAddress(a Address) string {
	return (&netmail.Address{Name: a.Name, Address: a.Address}).String()
}

// writeBase64 writes data base64-encoded with RFC 4648 line wrapping
// (76 columns, CRLF line endings as the SMTP transport requires).
func writeBase64(w interface{ Write([]byte) (int, error) }, data []byte) error {
	raw := base64.StdEncoding.EncodeToString(data)
	const cols = 76
	var err error
	for len(raw) > 0 {
		line := raw
		if len(line) > cols {
			line, raw = line[:cols], raw[cols:]
		} else {
			raw = ""
		}
		_, err = fmt.Fprintf(w, "%s\r\n", line)
		if err != nil {
			return err
		}
	}
	return nil
}

// contentDisposition is the Content-Disposition value of the attachment.
// A plain name is a filename parameter, quoted when it has to be; any
// other — a cedilla in "Orçamento", an umlaut — takes the RFC 2231 form
// that the mail clients decode:
//
//	attachment; filename*=utf-8''Or%C3%A7amento.pdf
//
// An RFC 2047 encoded word does not belong into a parameter (RFC 2047
// section 5): only clients that happen to forgive it showed the name.
// Control characters are percent-encoded too, so a name can never add a
// header line.
func contentDisposition(filename string) string {
	return mime.FormatMediaType("attachment", map[string]string{"filename": filename})
}

// messageID builds "<random@domain-of-from>" — a Message-ID is
// required header material for many spam filters.
func messageID(from string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	domain := "localhost"
	if at := strings.LastIndex(from, "@"); at >= 0 && at+1 < len(from) {
		domain = from[at+1:]
	}
	return fmt.Sprintf("<%x@%s>", b, domain), nil
}
