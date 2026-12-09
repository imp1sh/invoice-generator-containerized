// Issuing: claim a number in the ledger, render the document, record
// it as issued, then deliver it — the steps of docs/design/issuing.md.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/ledger"
	"github.com/imp1sh/invoice-generator-containerized/internal/locale"
	"github.com/imp1sh/invoice-generator-containerized/internal/paperless"
)

// commandFlags are the flags shared by the ledger commands.
type commandFlags struct {
	companyPath     *string
	customersDir    *string
	productsDir     *string
	invoicesDir     *string
	outDir          *string
	htmlOut         *bool
	tmplPath        *string
	useFpdf         *bool
	paperless       *bool
	paperlessConfig *string
	dryRun          *bool
}

func newCommandFlags(name string) (*flag.FlagSet, *commandFlags) {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	fl := &commandFlags{
		companyPath:     fs.String("company", "", "Company config file"),
		customersDir:    fs.String("customers-dir", "", "Customer files directory"),
		productsDir:     fs.String("products-dir", "", "Product files directory"),
		invoicesDir:     fs.String("invoices-dir", "", "Definition directory"),
		outDir:          fs.String("out-dir", "", "Output directory (holds the ledger in lists/)"),
		htmlOut:         fs.Bool("html", false, "Also save the rendered HTML file"),
		tmplPath:        fs.String("t", "", "Custom HTML template path"),
		useFpdf:         fs.Bool("fpdf", false, "Use the built-in renderer (no Chrome)"),
		paperless:       fs.Bool("paperless", false, "Upload issued PDFs to Paperless-ngx"),
		paperlessConfig: fs.String("paperless-config", "", "Paperless config file (default: paperless.yaml next to the company config)"),
		dryRun:          fs.Bool("dry-run", false, "Only print what would happen"),
	}
	return fs, fl
}

// fatalError marks a ledger failure: the command stops, because the
// ledger's state is no longer certain.
type fatalError struct{ err error }

func (f *fatalError) Error() string { return f.err.Error() }
func (f *fatalError) Unwrap() error { return f.err }

func fatalf(format string, args ...any) error { return &fatalError{fmt.Errorf(format, args...)} }

func isFatal(err error) bool {
	var f *fatalError
	return errors.As(err, &f)
}

// session is one ledger command: the data directories, the opened
// ledger and the number settings from company.yaml.
type session struct {
	dirs      DataDirs
	fl        *commandFlags
	led       *ledger.Ledger
	numbering config.NumberingConfig
	now       time.Time
	today     time.Time
	failures  int
	// dryNext counts the numbers a dry run has handed out, so several
	// due periods show distinct numbers.
	dryNext map[string]int
}

// lockWait is how long a command waits for another one to release the
// ledger (INVOICE_LOCK_WAIT overrides it, e.g. "30s").
func lockWait() time.Duration {
	if v := os.Getenv("INVOICE_LOCK_WAIT"); v != "" {
		if d, err := time.ParseDuration(v); err == nil {
			return d
		}
	}
	return 10 * time.Minute
}

func runIdentity() string {
	host, _ := os.Hostname()
	return fmt.Sprintf("%s pid %d", host, os.Getpid())
}

// openSession resolves the directories (configPath, when given, is a
// definition: a company.yaml next to it is the local default), checks
// the number settings and opens the ledger.
func openSession(fl *commandFlags, configPath string, readOnly bool) (*session, error) {
	dirs := resolveDirs(*fl.companyPath, *fl.customersDir, *fl.productsDir, *fl.invoicesDir, *fl.outDir, configPath)
	if dirs.Out == "" {
		dirs.Out = "out"
	}
	company := &config.Config{}
	if _, err := loadCompany(company, dirs); err != nil {
		return nil, err
	}
	invPrefix, _ := company.Numbering.Sequence(config.KindInvoice)
	offPrefix, _ := company.Numbering.Sequence(config.KindOffer)
	for _, p := range []string{invPrefix, offPrefix} {
		if err := ledger.ValidatePrefix(p); err != nil {
			return nil, fmt.Errorf("company.yaml numbering: %w", err)
		}
	}
	if strings.EqualFold(invPrefix, offPrefix) {
		return nil, fmt.Errorf("company.yaml numbering: invoices and offers need different prefixes (both are %q)", invPrefix)
	}
	if !readOnly {
		if err := os.MkdirAll(dirs.Out, 0o750); err != nil {
			return nil, fmt.Errorf("cannot create the output directory %s: %w", dirs.Out, err)
		}
	}
	led, err := ledger.Open(dirs.Out, ledger.Options{Wait: lockWait(), ReadOnly: readOnly, Run: runIdentity()})
	if err != nil {
		return nil, err
	}
	if led.Warning != "" {
		fmt.Fprintf(os.Stderr, "Warning: %s\n", led.Warning)
	}
	now := time.Now()
	return &session{
		dirs:      dirs,
		fl:        fl,
		led:       led,
		numbering: company.Numbering,
		now:       now,
		today:     time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location()),
		dryNext:   map[string]int{},
	}, nil
}

// fail reports an error and counts it. It reports whether the command
// must stop.
func (s *session) fail(err error) bool {
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	s.failures++
	return isFatal(err)
}

// finish releases the ledger and exits non-zero after any failure.
func (s *session) finish() {
	_ = s.led.Close()
	if s.failures > 0 {
		fmt.Fprintf(os.Stderr, "%d problem(s) — see the errors above\n", s.failures)
		os.Exit(1)
	}
}

func (s *session) dryRun() bool { return s.fl.dryRun != nil && *s.fl.dryRun }

func (s *session) dryRunNumber(kind ledger.Kind, prefix string, year, floor int) string {
	next := s.led.NextNumber(kind, prefix, year, floor)
	n, _ := ledger.ParseNumber(next)
	key := fmt.Sprintf("%s/%d", kind, year)
	number := ledger.Format(prefix, year, n.Seq+s.dryNext[key])
	s.dryNext[key]++
	return number
}

// ============================================================
// invoice issue
// ============================================================

func handleIssue(args []string) {
	fs, fl := newCommandFlags("issue")
	allowSame := fs.Bool("allow-same-content", false, "Issue even if this exact content was already issued under another id")
	pending := fs.Bool("pending", false, "Issue every definition that was never issued (what invoice run lists as not issued)")
	positional := parseInterspersed(fs, args)
	switch {
	case *pending && len(positional) > 0:
		fmt.Fprintln(os.Stderr, "Error: --pending takes no definitions — it issues every definition that was never issued")
		os.Exit(1)
	case !*pending && len(positional) == 0:
		fmt.Fprintln(os.Stderr, "Usage: invoice issue <definition>... | --pending — issue offers and one-off invoices, approve recurring definitions")
		os.Exit(1)
	}

	invoicesDir := resolveDirs(*fl.companyPath, *fl.customersDir, *fl.productsDir, *fl.invoicesDir, *fl.outDir, "").Invoices
	var paths []string
	if !*pending {
		for _, arg := range positional {
			path, err := resolveDefinitionArg(arg, invoicesDir)
			if err != nil {
				fmt.Fprintf(os.Stderr, "Error: %v\n", err)
				os.Exit(1)
			}
			paths = append(paths, path)
		}
	}
	configPath := ""
	if len(paths) > 0 {
		configPath = paths[0]
	}
	s, err := openSession(fl, configPath, false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if *pending {
		s.issuePending(*allowSame)
		s.finish()
	}
	for _, path := range paths {
		src, err := readDefinition(path)
		if err == nil {
			err = s.issueDefinition(src, *allowSame)
		}
		if err != nil && s.fail(err) {
			break
		}
	}
	s.finish()
}

// issuePending issues every definition that was never issued: no records
// in the ledger and no approval. These are exactly the definitions
// `invoice run` lists as "Not issued yet".
func (s *session) issuePending(allowSame bool) {
	defs, problems := definitionIndex(s.dirs.Invoices)
	for _, p := range problems {
		if s.fail(p) {
			return
		}
	}
	ids := make([]string, 0, len(defs))
	for id := range defs {
		if len(s.led.ForDefinition(id)) == 0 && s.led.LatestApproval(id) == nil {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	if len(ids) == 0 {
		fmt.Println("Nothing to issue: every definition has been issued or approved")
		return
	}
	for _, id := range ids {
		if err := s.issueDefinition(defs[id], allowSame); err != nil && s.fail(err) {
			return
		}
	}
}

// issueDefinition issues what a definition asks for and the ledger does
// not have yet.
func (s *session) issueDefinition(src *definitionSource, allowSame bool) error {
	cfg, _, err := layer(src, s.dirs)
	if err != nil {
		return err
	}
	id, err := definitionID(cfg, src.Name)
	if err != nil {
		return fmt.Errorf("%s: %w", src.Name, err)
	}
	kind, err := definitionKind(cfg)
	if err != nil {
		return fmt.Errorf("%s: %w", src.Name, err)
	}
	if !allowSame {
		if err := s.checkRenamed(src, id); err != nil {
			return err
		}
	}
	if cfg.Schedule != nil {
		if kind == ledger.KindOffer {
			return fmt.Errorf("%s: schedule is only valid on invoices, not offers", src.Name)
		}
		return s.approveRecurring(src, id)
	}

	var invoices, offers []*ledger.Entry
	for _, e := range s.led.ForDefinition(id) {
		if e.State() == ledger.StateVoid {
			continue
		}
		if e.Claim.Period != "" {
			return fmt.Errorf("%s: %s was issued for %q as a recurring invoice — a one-off definition needs its own id", src.Name, e.Claim.Number, id)
		}
		if e.Claim.Kind == ledger.KindOffer {
			offers = append(offers, e)
		} else {
			invoices = append(invoices, e)
		}
	}

	if kind == ledger.KindOffer {
		if len(invoices) > 0 {
			return fmt.Errorf("%s: already invoiced as %s — an invoiced definition cannot become an offer again", src.Name, invoices[len(invoices)-1].Claim.Number)
		}
		claim := ledger.Claim{Definition: id}
		if len(offers) > 0 {
			latest := offers[len(offers)-1]
			switch {
			case latest.State() == ledger.StateIncomplete:
				return s.issueDocument(src, kind, latest.Claim, nil, nil, latest)
			case latest.Issued.Imported || latest.Issued.DefinitionSHA256 == src.Sum:
				fmt.Printf("%s is already issued for %s: nothing to do\n", latest.Claim.Number, id)
				return nil
			}
			// The offer changed since it was issued: a revision with
			// its own number.
			claim.Supersedes = latest.Claim.Number
		}
		return s.issueDocument(src, kind, claim, nil, nil, nil)
	}

	if len(invoices) > 0 {
		latest := invoices[len(invoices)-1]
		switch {
		case latest.State() == ledger.StateIncomplete:
			return s.issueDocument(src, kind, latest.Claim, nil, s.offerEntry(latest.Claim.Offer), latest)
		case latest.Issued.Imported || latest.Issued.DefinitionSHA256 == src.Sum:
			fmt.Printf("%s is already issued for %s: nothing to do\n", latest.Claim.Number, id)
			return nil
		}
		return fmt.Errorf("%s: %s is issued and the definition changed since — an issued invoice cannot be changed; correct it with a new document", src.Name, latest.Claim.Number)
	}
	claim := ledger.Claim{Definition: id}
	offer := lastIssued(offers)
	if offer != nil {
		claim.Offer = offer.Claim.Number
	}
	return s.issueDocument(src, kind, claim, nil, offer, nil)
}

func lastIssued(entries []*ledger.Entry) *ledger.Entry {
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Issued != nil {
			return entries[i]
		}
	}
	return nil
}

func (s *session) offerEntry(number string) *ledger.Entry {
	if number == "" {
		return nil
	}
	e, _ := s.led.Lookup(number)
	return e
}

// checkRenamed refuses a definition that is new to the ledger while its
// exact content was already issued under another id: most likely a
// renamed file, which would otherwise be issued a second time.
func (s *session) checkRenamed(src *definitionSource, id string) error {
	if len(s.led.ForDefinition(id)) > 0 || s.led.LatestApproval(id) != nil {
		return nil
	}
	for _, e := range s.led.Entries() {
		if e.Issued != nil && e.Issued.DefinitionSHA256 == src.Sum && e.Claim.Definition != id {
			return fmt.Errorf("%s: this exact content was already issued as %s for %q — a renamed file? Set id: %s to keep its identity, or pass --allow-same-content", src.Name, e.Claim.Number, e.Claim.Definition, e.Claim.Definition)
		}
	}
	for _, other := range s.led.ApprovedIDs() {
		if a := s.led.LatestApproval(other); other != id && a.DefinitionSHA256 == src.Sum {
			return fmt.Errorf("%s: this exact content is approved as the recurring definition %q — a renamed file? Set id: %s to keep its identity, or pass --allow-same-content", src.Name, other, other)
		}
	}
	return nil
}

// ============================================================
// Recurring definitions
// ============================================================

// approveRecurring approves the definition's current version (when it
// differs from the latest approval) and bills its due periods.
func (s *session) approveRecurring(src *definitionSource, id string) error {
	latest := s.led.LatestApproval(id)
	billFrom := src
	firstApproved := s.now
	if first := s.led.FirstApproval(id); first != nil {
		if t, err := time.Parse(time.RFC3339, first.ApprovedAt); err == nil {
			firstApproved = t.In(time.Local)
		}
	}
	if latest == nil || latest.DefinitionSHA256 != src.Sum {
		// Only a billable version is approved: validate it for the
		// current period first.
		cfg, _, err := layer(src, s.dirs)
		if err != nil {
			return err
		}
		if err := cfg.Schedule.Validate(); err != nil {
			return fmt.Errorf("%s: %w", src.Name, err)
		}
		period := cfg.Schedule.PeriodOf(s.now)
		if _, err := buildDocument(src, s.dirs, issueParams{number: pendingNumber, date: s.today, period: &period}); err != nil {
			return err
		}
		if latest != nil {
			fmt.Printf("Changes to the approved version of %s:\n%s", id, lineDiff(latest.Definition+latest.Local, string(src.Raw)+string(src.Local)))
		}
		if s.dryRun() {
			fmt.Printf("Would approve %s\n", id)
		} else {
			a, err := s.led.Approve(ledger.Approval{
				ID:               id,
				Source:           src.Name,
				DefinitionSHA256: src.Sum,
				Definition:       string(src.Raw),
				Local:            string(src.Local),
			}, s.now)
			if err != nil {
				return fatalf("approving %s: %w", id, err)
			}
			fmt.Printf("Approved %s: the daily run bills it from this version\n", id)
			billFrom = approvedSource(a, s.dirs.Invoices)
		}
	} else {
		fmt.Printf("%s is approved as it is\n", id)
		billFrom = approvedSource(latest, s.dirs.Invoices)
	}
	n, err := s.billRecurring(id, billFrom, firstApproved)
	if err == nil && n == 0 {
		fmt.Printf("Nothing due for %s yet\n", id)
	}
	return err
}

// billRecurring issues every due period of a recurring definition from
// the given (approved) version, oldest first. It returns how many
// periods were due.
func (s *session) billRecurring(id string, src *definitionSource, firstApproved time.Time) (int, error) {
	cfg, _, err := layer(src, s.dirs)
	if err != nil {
		return 0, err
	}
	if cfg.Schedule == nil {
		return 0, fmt.Errorf("%s: the approved version has no schedule", id)
	}
	if err := cfg.Schedule.Validate(); err != nil {
		return 0, fmt.Errorf("%s: %w", id, err)
	}
	// Without start, billing begins with the period in which the
	// definition was first approved.
	anchor := firstApproved
	if start, _, _ := cfg.Schedule.Bounds(); !start.IsZero() {
		anchor = start
	}
	billed := map[string]bool{}
	for _, e := range s.led.ForDefinition(id) {
		if e.Claim.Period != "" && e.State() != ledger.StateVoid {
			billed[e.Claim.Period] = true
		}
	}
	due := cfg.Schedule.DuePeriods(anchor, s.now, billed)
	for i := range due {
		p := due[i]
		if err := s.issueDocument(src, ledger.KindInvoice, ledger.Claim{Definition: id, Period: p.Key}, &p, nil, nil); err != nil {
			// Later periods wait: they would be numbered out of order.
			return len(due), err
		}
	}
	return len(due), nil
}

// ============================================================
// The issue steps
// ============================================================

// issueDocument runs the issue steps for one document: build and
// validate, claim the number (or resume an incomplete claim), render,
// record it as issued, upload and deliver.
func (s *session) issueDocument(src *definitionSource, kind ledger.Kind, claim ledger.Claim, period *config.Period, offer, resume *ledger.Entry) error {
	date, number := s.today, pendingNumber
	if resume != nil {
		d, err := time.ParseInLocation("2006-01-02", resume.Claim.Date, time.Local)
		if err != nil {
			return fmt.Errorf("%s: the claim has no valid date %q — void it", resume.Claim.Number, resume.Claim.Date)
		}
		date, number = d, resume.Claim.Number
	}
	doc, err := buildDocument(src, s.dirs, issueParams{number: number, date: date, period: period, offer: offer})
	if err != nil {
		if resume != nil {
			return fmt.Errorf("%w (%s stays incomplete: fix the definition, or void the number)", err, resume.Claim.Number)
		}
		return err
	}
	if doc.kind != kind {
		return fmt.Errorf("%s: %s was claimed as %s, but the definition is now %s — void it with invoice void %s --reason \"…\"", src.Name, number, articleKind(kind), articleKind(doc.kind), number)
	}
	reportOfferDifferences(doc)
	prefix, first := s.numbering.Sequence(string(kind))
	if s.dryRun() {
		if resume == nil {
			number = s.dryRunNumber(kind, prefix, date.Year(), first[date.Year()])
		}
		fmt.Printf("Would issue %s %s for %s%s\n", kind, number, doc.id, periodNote(period))
		return nil
	}

	entry := resume
	if entry == nil {
		claim.Date = date.Format("2006-01-02")
		entry, err = s.led.Claim(kind, prefix, first[date.Year()], claim)
		if err != nil {
			return fatalf("claiming a number for %s: %w", doc.id, err)
		}
	} else {
		fmt.Printf("Resuming %s (claimed %s)\n", entry.Claim.Number, entry.Claim.ClaimedAt)
	}
	number = entry.Claim.Number
	doc.cfg.Invoice.Number = config.DocNumber(number)

	out, err := renderDocument(doc.cfg, doc.docType, doc.loc, s.renderOptions(doc, ""))
	if err != nil {
		return fmt.Errorf("%s: rendering %s failed — the number stays claimed and the next run resumes it: %w", doc.id, number, err)
	}
	is, err := issuedRecord(out, src.Sum, doc.deliver)
	if err != nil {
		return fmt.Errorf("%s: %w (%s is resumed by the next run)", doc.id, err, number)
	}
	if err := s.led.RecordIssued(entry, is); err != nil {
		return fatalf("recording %s as issued: %w", number, err)
	}
	fmt.Printf("Issued %s %s (%s%s): %s\n", kind, number, doc.id, periodNote(period), out.PDF)

	if *s.fl.paperless {
		uploadPaperless(out.PDF, *s.fl.paperlessConfig, doc.companyDir)
	}
	if doc.deliver {
		if err := s.deliverEntry(entry, doc.cfg, doc.docType, doc.loc, out.PDF, doc.companyDir); err != nil {
			if isFatal(err) {
				return err
			}
			return fmt.Errorf("%s: %s is issued but not delivered — the next run retries: %w", doc.id, number, err)
		}
	}
	return nil
}

func articleKind(k ledger.Kind) string {
	if k == ledger.KindOffer {
		return "an offer"
	}
	return "an invoice"
}

func periodNote(p *config.Period) string {
	if p == nil {
		return ""
	}
	return ", period " + p.Key
}

func (s *session) renderOptions(doc *document, output string) renderOptions {
	return renderOptions{
		Output:    output,
		OutDir:    s.dirs.Out,
		ConfigDir: doc.definitionDir,
		HTML:      *s.fl.htmlOut,
		Template:  *s.fl.tmplPath,
		FPDF:      *s.fl.useFpdf,
		Zugferd:   doc.cfg.Zugferd && doc.docType == config.DocInvoice,
	}
}

// issuedRecord hashes the rendered files for the ledger.
func issuedRecord(out rendered, definitionSum string, deliver bool) (ledger.Issued, error) {
	is := ledger.Issued{DefinitionSHA256: definitionSum, Deliver: deliver, Tool: buildVersion()}
	files := []struct {
		path       string
		name, hash *string
	}{
		{out.PDF, &is.PDF, &is.PDFSHA256},
		{out.Snapshot, &is.Snapshot, &is.SnapshotSHA256},
		{out.XML, &is.XML, &is.XMLSHA256},
	}
	for _, f := range files {
		if f.path == "" {
			continue
		}
		sum, err := hashFile(f.path)
		if err != nil {
			return is, err
		}
		*f.name, *f.hash = filepath.Base(f.path), sum
	}
	return is, nil
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// deliverEntry mails an issued document, after checking that its PDF is
// still the one that was issued, and records the delivery.
func (s *session) deliverEntry(e *ledger.Entry, cfg *config.Config, docType config.DocType, loc *locale.Locale, pdfPath, companyDir string) error {
	if e.Issued.PDFSHA256 == "" {
		return fmt.Errorf("%s has no recorded PDF hash — not sending an unverified file", e.Claim.Number)
	}
	sum, err := hashFile(pdfPath)
	if err != nil {
		return fmt.Errorf("reading the PDF of %s: %w", e.Claim.Number, err)
	}
	if sum != e.Issued.PDFSHA256 {
		return fmt.Errorf("the PDF of %s changed since it was issued — not sending it (check it with invoice ledger verify)", e.Claim.Number)
	}
	res, err := mailInvoice(cfg, docType, loc, pdfPath, companyDir)
	if err != nil {
		return err
	}
	d := ledger.Delivery{MessageID: res.MessageID, To: res.To, CC: res.CC, BCC: res.BCC}
	if err := s.led.RecordDelivery(e, d, time.Now()); err != nil {
		return fatalf("%s was mailed, but the delivery could not be recorded (the next run would mail it again): %w", e.Claim.Number, err)
	}
	fmt.Printf("Mailed %s (%s)\n", e.Claim.Number, recipientSummary(res.To, res.CC, res.BCC))
	return nil
}

func recipientSummary(to, cc, bcc []string) string {
	parts := []string{fmt.Sprintf("%d recipient(s)", len(to))}
	if len(cc) > 0 {
		parts = append(parts, fmt.Sprintf("%d cc", len(cc)))
	}
	if len(bcc) > 0 {
		parts = append(parts, fmt.Sprintf("%d bcc", len(bcc)))
	}
	return strings.Join(parts, ", ")
}

// redeliver mails an issued document from its snapshot: the recipients
// and texts are the ones it was issued with. The snapshot's hash is
// checked first, so a changed snapshot cannot redirect the invoice.
func (s *session) redeliver(e *ledger.Entry) error {
	if e.Issued == nil || e.Issued.Snapshot == "" {
		return fmt.Errorf("%s has no recorded snapshot to deliver from", e.Claim.Number)
	}
	snapPath := filepath.Join(s.dirs.Out, e.Issued.Snapshot)
	data, err := os.ReadFile(snapPath)
	if err != nil {
		return fmt.Errorf("reading the snapshot of %s: %w", e.Claim.Number, err)
	}
	if e.Issued.SnapshotSHA256 != "" {
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != e.Issued.SnapshotSHA256 {
			return fmt.Errorf("the snapshot of %s changed since it was issued — not sending (check it with invoice ledger verify)", e.Claim.Number)
		}
	}
	cfg := &config.Config{}
	companyPath, err := loadCompany(cfg, s.dirs) // the smtp: relay
	if err != nil {
		return err
	}
	if err := config.DecodeLayer(cfg, data, snapPath, s.dirs.Out); err != nil {
		return fmt.Errorf("snapshot of %s: %w", e.Claim.Number, err)
	}
	applySMTPEnv(cfg)
	if err := validateMailDelivery(cfg); err != nil {
		return err
	}
	loc := locale.Resolve(cfg.Language, locale.Formatting{
		DateFmt:        cfg.Formatting.DateFmt,
		DecimalSep:     cfg.Formatting.DecimalSep,
		ThousandSep:    cfg.Formatting.ThousandSep,
		CurrencySymbol: cfg.Formatting.CurrencySymbol,
		CurrencyBefore: cfg.Formatting.CurrencyBefore,
		CurrencySpace:  cfg.Formatting.CurrencySpace,
	})
	companyDir := ""
	if companyPath != "" {
		companyDir = filepath.Dir(companyPath)
	}
	docType := cfg.Document
	if docType == "" {
		docType = config.DocInvoice
	}
	return s.deliverEntry(e, cfg, docType, loc, filepath.Join(s.dirs.Out, e.Issued.PDF), companyDir)
}

// uploadPaperless uploads an issued PDF. A failure is only a warning:
// the document is issued either way.
func uploadPaperless(pdfPath, configPath, searchDir string) {
	plPath := configPath
	if plPath == "" {
		plPath = filepath.Join(searchDir, "paperless.yaml")
	} else if abs, err := filepath.Abs(plPath); err == nil {
		plPath = abs
	}
	plCfg, _, err := paperless.LoadWithLocalOverride(plPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Warning: could not load paperless config (%s): %v\n", plPath, err)
		return
	}
	title := strings.TrimSuffix(filepath.Base(pdfPath), filepath.Ext(pdfPath))
	if err := paperless.Upload(plCfg, pdfPath, title); err != nil {
		fmt.Fprintf(os.Stderr, "Warning: paperless upload failed: %v\n", err)
		return
	}
	fmt.Println("Uploaded to Paperless.")
}

// ============================================================
// invoice preview
// ============================================================

// handlePreview renders what issue would produce now, without a number:
// nothing is claimed, recorded, mailed or uploaded.
func handlePreview(args []string) {
	fs, fl := newCommandFlags("preview")
	positional := parseInterspersed(fs, args)
	if len(positional) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: invoice preview <definition> — render without issuing")
		os.Exit(1)
	}
	invoicesDir := resolveDirs(*fl.companyPath, *fl.customersDir, *fl.productsDir, *fl.invoicesDir, *fl.outDir, "").Invoices
	path, err := resolveDefinitionArg(positional[0], invoicesDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	s, err := openSession(fl, path, true)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if err := s.preview(path); err != nil {
		s.fail(err)
	}
	s.finish()
}

func (s *session) preview(path string) error {
	src, err := readDefinition(path)
	if err != nil {
		return err
	}
	cfg, _, err := layer(src, s.dirs)
	if err != nil {
		return err
	}
	id, err := definitionID(cfg, src.Name)
	if err != nil {
		return fmt.Errorf("%s: %w", src.Name, err)
	}
	p := issueParams{number: pendingNumber, date: s.today}
	if cfg.Schedule != nil {
		if err := cfg.Schedule.Validate(); err != nil {
			return fmt.Errorf("%s: %w", src.Name, err)
		}
		period := cfg.Schedule.PeriodOf(s.now)
		p.period = &period
	}
	if kind, err := definitionKind(cfg); err == nil && kind == ledger.KindInvoice && cfg.Schedule == nil {
		var offers []*ledger.Entry
		for _, e := range s.led.ForDefinition(id) {
			if e.Claim.Kind == ledger.KindOffer {
				offers = append(offers, e)
			}
		}
		p.offer = lastIssued(offers)
	}
	doc, err := buildDocument(src, s.dirs, p)
	if err != nil {
		return err
	}
	// The number field says PREVIEW: a preview that reaches a customer
	// can never carry a number that later belongs to another document.
	doc.cfg.Invoice.Number = config.DocNumber(doc.loc.Labels.Preview)
	dir := filepath.Join(s.dirs.Out, "preview")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	ro := s.renderOptions(doc, filepath.Join(dir, id+".pdf"))
	ro.Preview = true
	out, err := renderDocument(doc.cfg, doc.docType, doc.loc, ro)
	if err != nil {
		return err
	}
	fmt.Printf("Preview of %s (%s): %s\n", id, doc.kind, out.PDF)
	reportOfferDifferences(doc)
	if out.XML != "" {
		fmt.Printf("E-invoice XML for validation (not embedded): %s\n", out.XML)
	}
	return nil
}
