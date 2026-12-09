// The ledger commands that work on numbers: send, void and ledger
// (list, verify, import).

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/ledger"
)

// ============================================================
// invoice send
// ============================================================

// handleSend delivers an issued document (again): the exact PDF that
// was issued, to the recipients from its snapshot. --record-only records
// a delivery made another way instead, which stops the daily retries.
func handleSend(args []string) {
	fs, fl := newCommandFlags("send")
	recordOnly := fs.Bool("record-only", false, "Record a delivery made another way instead of mailing")
	note := fs.String("note", "", "Note for --record-only (how the document was delivered)")
	positional := parseInterspersed(fs, args)
	if len(positional) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: invoice send <number> [--record-only --note \"…\"]")
		os.Exit(1)
	}
	s, err := openSession(fl, "", false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if err := s.send(positional[0], *recordOnly, *note); err != nil {
		s.fail(err)
	}
	s.finish()
}

func (s *session) send(arg string, recordOnly bool, note string) error {
	e, err := s.lookupArg(arg)
	if err != nil {
		return err
	}
	if e.Issued == nil {
		return fmt.Errorf("%s is %s, not issued — nothing to send", e.Claim.Number, e.State())
	}
	if recordOnly {
		if e.Delivered != nil {
			return fmt.Errorf("%s is already recorded as delivered (%s)", e.Claim.Number, e.Delivered.At)
		}
		if strings.TrimSpace(note) == "" {
			return errors.New("--record-only needs a --note saying how the document was delivered")
		}
		if err := s.led.RecordDelivery(e, ledger.Delivery{Manual: true, Note: note}, time.Now()); err != nil {
			return fatalf("recording the delivery of %s: %w", e.Claim.Number, err)
		}
		fmt.Printf("Recorded the delivery of %s: %s\n", e.Claim.Number, note)
		return nil
	}
	return s.redeliver(e)
}

// lookupArg finds a ledger entry by number, or by the name of its PDF
// or snapshot (the form the old send command took).
func (s *session) lookupArg(arg string) (*ledger.Entry, error) {
	if e, ok := s.led.Lookup(arg); ok {
		return e, nil
	}
	base := filepath.Base(arg)
	for _, e := range s.led.Entries() {
		if e.Issued != nil && (e.Issued.PDF == base || e.Issued.Snapshot == base) {
			return e, nil
		}
	}
	return nil, fmt.Errorf("%s is not in the ledger (see invoice ledger)", arg)
}

// ============================================================
// invoice void
// ============================================================

func handleVoid(args []string) {
	fs, fl := newCommandFlags("void")
	reason := fs.String("reason", "", "Why the number never became a document")
	positional := parseInterspersed(fs, args)
	if len(positional) != 1 {
		fmt.Fprintln(os.Stderr, "Usage: invoice void <number> --reason \"…\" — abandon an incomplete claim")
		os.Exit(1)
	}
	s, err := openSession(fl, "", false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	if err := s.void(positional[0], *reason); err != nil {
		s.fail(err)
	}
	s.finish()
}

func (s *session) void(number, reason string) error {
	e, ok := s.led.Lookup(number)
	if !ok {
		return fmt.Errorf("%s is not in the ledger", number)
	}
	if s.dryRun() {
		fmt.Printf("Would void %s\n", e.Claim.Number)
		return nil
	}
	if err := s.led.RecordVoid(e, ledger.Void{Reason: reason}); err != nil {
		return err
	}
	fmt.Printf("Voided %s: %s\n", e.Claim.Number, reason)
	return nil
}

// ============================================================
// invoice ledger
// ============================================================

func handleLedger(args []string) {
	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, args = args[0], args[1:]
	}
	fs, fl := newCommandFlags("ledger " + sub)
	kindFilter := fs.String("kind", "", "list: only invoice or offer")
	yearFilter := fs.Int("year", 0, "list: only this year")
	positional := parseInterspersed(fs, args)
	if len(positional) != 0 {
		fmt.Fprintln(os.Stderr, "Usage: invoice ledger [list|verify|import] [flags]")
		os.Exit(1)
	}
	switch sub {
	case "list", "verify":
		s, err := openSession(fl, "", true)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if sub == "list" {
			s.listLedger(*kindFilter, *yearFilter)
		} else {
			s.verifyLedger()
		}
		s.finish()
	case "import":
		s, err := openSession(fl, "", false)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error: %v\n", err)
			os.Exit(1)
		}
		if err := s.importArchive(); err != nil {
			s.fail(err)
		}
		s.finish()
	default:
		fmt.Fprintf(os.Stderr, "Unknown ledger command %q (expected list, verify or import)\n", sub)
		os.Exit(1)
	}
}

func (s *session) listLedger(kind string, year int) {
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(w, "NUMBER\tKIND\tDATE\tSTATE\tDEFINITION\tPERIOD")
	for _, e := range s.led.Entries() {
		if kind != "" && string(e.Claim.Kind) != kind {
			continue
		}
		if n, ok := ledger.ParseNumber(e.Claim.Number); year != 0 && (!ok || n.Year != year) {
			continue
		}
		_, _ = fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", e.Claim.Number, e.Claim.Kind, e.Claim.Date, e.State(), dash(e.Claim.Definition), dash(e.Claim.Period))
	}
	_ = w.Flush()
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// verifyLedger checks every recorded file against its hash and reports
// PDFs that no record knows and claims that never completed.
func (s *session) verifyLedger() {
	known := map[string]bool{}
	checked := 0
	for _, e := range s.led.Entries() {
		if e.State() == ledger.StateIncomplete {
			s.fail(fmt.Errorf("%s is incomplete (claimed %s) — the next run resumes it, or void it", e.Claim.Number, e.Claim.ClaimedAt))
			continue
		}
		if e.Issued == nil {
			continue
		}
		for _, f := range []struct{ name, sum string }{
			{e.Issued.PDF, e.Issued.PDFSHA256},
			{e.Issued.Snapshot, e.Issued.SnapshotSHA256},
			{e.Issued.XML, e.Issued.XMLSHA256},
		} {
			if f.name == "" {
				continue
			}
			known[f.name] = true
			sum, err := hashFile(filepath.Join(s.dirs.Out, f.name))
			switch {
			case err != nil:
				s.fail(fmt.Errorf("%s: %s: %v", e.Claim.Number, f.name, err))
			case f.sum != "" && sum != f.sum:
				s.fail(fmt.Errorf("%s: %s changed since it was issued", e.Claim.Number, f.name))
			default:
				checked++
			}
		}
	}
	pdfs, _ := filepath.Glob(filepath.Join(s.dirs.Out, "*.pdf"))
	for _, p := range pdfs {
		if !known[filepath.Base(p)] {
			s.fail(fmt.Errorf("%s has no ledger record", filepath.Base(p)))
		}
	}
	fmt.Printf("Verified %d file(s)\n", checked)
}

// legacySnapshot is what the import reads from an old snapshot.
type legacySnapshot struct {
	Invoice struct {
		Number config.DocNumber `yaml:"number"`
		Date   string           `yaml:"date"`
	} `yaml:"invoice"`
	Recurring *config.Recurring `yaml:"recurring"`
	Document  config.DocType    `yaml:"document"`
}

// importArchive takes the documents of the snapshot archive into the
// ledger under their existing numbers, once. Nothing is mailed again:
// the imported records say deliver: false. Recurring definitions with
// imported periods are approved as they are, because they are already
// billing.
func (s *session) importArchive() error {
	var snapshots []string
	for _, pattern := range []string{"*.yaml", "*.yml"} {
		matches, err := filepath.Glob(filepath.Join(s.dirs.Out, pattern))
		if err != nil {
			return err
		}
		snapshots = append(snapshots, matches...)
	}
	sort.Strings(snapshots)

	type item struct {
		path string
		snap legacySnapshot
	}
	var items []item
	byNumber := map[string][]string{}
	var problems []error
	for _, path := range snapshots {
		data, err := os.ReadFile(path)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		var snap legacySnapshot
		if err := yaml.Unmarshal(data, &snap); err != nil {
			problems = append(problems, fmt.Errorf("%s is not readable YAML (%v) — repair it or move it out of %s", filepath.Base(path), err, s.dirs.Out))
			continue
		}
		number := strings.TrimSpace(string(snap.Invoice.Number))
		if number == "" {
			fmt.Printf("Skipping %s: not a snapshot (no number)\n", filepath.Base(path))
			continue
		}
		if !ledger.ValidRecordName(number) {
			problems = append(problems, fmt.Errorf("%s: number %q cannot be a ledger record (letters, digits, '-' and '_' only)", filepath.Base(path), number))
			continue
		}
		key := strings.ToLower(number)
		byNumber[key] = append(byNumber[key], filepath.Base(path))
		items = append(items, item{path, snap})
	}
	for _, files := range byNumber {
		if len(files) > 1 {
			problems = append(problems, fmt.Errorf("the same number is in %d snapshots: %s — keep one, move the others out of %s", len(files), strings.Join(files, ", "), s.dirs.Out))
		}
	}
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintf(os.Stderr, "Error: %v\n", p)
		}
		return errors.New("nothing was imported")
	}

	// One-off definitions carried their number by hand: link them.
	defs, _ := definitionIndex(s.dirs.Invoices)
	byOwnNumber := map[string]string{}
	for id, src := range defs {
		if def, err := definitionOnly(src); err == nil && def.Invoice.Number != "" {
			byOwnNumber[strings.ToLower(string(def.Invoice.Number))] = id
		}
	}

	imported := 0
	recurring := map[string]bool{}
	for _, it := range items {
		number := strings.TrimSpace(string(it.snap.Invoice.Number))
		if _, exists := s.led.Lookup(number); exists {
			continue // already in the ledger (a repeated import)
		}
		kind := ledger.KindInvoice
		if it.snap.Document == config.DocQuote {
			kind = ledger.KindOffer
		}
		c := ledger.Claim{
			Number:    number,
			Kind:      kind,
			Date:      it.snap.Invoice.Date,
			ClaimedAt: time.Now().UTC().Format(time.RFC3339),
		}
		if r := it.snap.Recurring; r != nil {
			c.Definition, c.Period = r.Definition, r.Period
			recurring[r.Definition] = true
		} else {
			c.Definition = byOwnNumber[strings.ToLower(number)]
		}
		stem := strings.TrimSuffix(it.path, filepath.Ext(it.path))
		out := rendered{Snapshot: it.path}
		if _, err := os.Stat(stem + ".pdf"); err == nil {
			out.PDF = stem + ".pdf"
		} else {
			fmt.Fprintf(os.Stderr, "Note: %s has no PDF next to its snapshot\n", number)
		}
		if _, err := os.Stat(stem + "_factur-x.xml"); err == nil {
			out.XML = stem + "_factur-x.xml"
		}
		is, err := issuedRecord(out, "", false)
		if err != nil {
			return fatalf("importing %s: %w", number, err)
		}
		if s.dryRun() {
			fmt.Printf("Would import %s %s (%s)\n", kind, number, dash(c.Definition))
			continue
		}
		if _, err := s.led.Import(c, is); err != nil {
			if errors.Is(err, fs.ErrExist) {
				continue
			}
			return fatalf("importing %s: %w", number, err)
		}
		fmt.Printf("Imported %s %s (%s)\n", kind, number, dash(c.Definition))
		imported++
	}

	ids := make([]string, 0, len(recurring))
	for id := range recurring {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		if id == "" || s.led.LatestApproval(id) != nil {
			continue
		}
		src, ok := defs[id]
		if !ok {
			fmt.Fprintf(os.Stderr, "Note: %s has imported periods but no definition file — it is not billed until a definition with that id is issued\n", id)
			continue
		}
		if s.dryRun() {
			fmt.Printf("Would approve %s as it is\n", id)
			continue
		}
		if _, err := s.led.Approve(ledger.Approval{
			ID:               id,
			Source:           src.Name,
			DefinitionSHA256: src.Sum,
			Definition:       string(src.Raw),
			Local:            string(src.Local),
		}, s.now); err != nil {
			return fatalf("approving %s: %w", id, err)
		}
		fmt.Printf("Approved %s as it is (it is already billing)\n", id)
	}
	fmt.Printf("Imported %d document(s)\n", imported)
	return nil
}
