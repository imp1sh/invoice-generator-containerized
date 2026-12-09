// The daily run: it never issues anything new on its own. It finishes
// interrupted issues, bills approved recurring definitions, retries
// failed deliveries and reports what needs attention.

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/imp1sh/invoice-generator-containerized/internal/ledger"
)

func handleRun(args []string) {
	fs, fl := newCommandFlags("run")
	positional := parseInterspersed(fs, args)
	if len(positional) != 0 {
		fmt.Fprintf(os.Stderr, "Error: run takes no arguments (got %d) — to issue a definition, use invoice issue <definition>\n", len(positional))
		os.Exit(1)
	}
	s, err := openSession(fl, "", false)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		os.Exit(1)
	}
	s.run()
	s.finish()
}

func (s *session) run() {
	defs, problems := definitionIndex(s.dirs.Invoices)
	for _, p := range problems {
		if s.fail(p) {
			return
		}
	}

	// 1. The ledger's files must still be there.
	s.checkFiles()

	// 2. Finish interrupted issues.
	for _, e := range s.led.Entries() {
		if e.State() != ledger.StateIncomplete {
			continue
		}
		if err := s.resume(e, defs); err != nil && s.fail(err) {
			return
		}
	}

	// 3. Bill the approved recurring definitions.
	for _, id := range s.led.ApprovedIDs() {
		latest := s.led.LatestApproval(id)
		if live, ok := defs[id]; !ok {
			fmt.Fprintf(os.Stderr, "Note: %s: the definition file %s is gone — billing continues from the version approved %s (to stop, set schedule.end and run invoice issue)\n", id, latest.Source, latest.ApprovedAt)
		} else if live.Sum != latest.DefinitionSHA256 {
			fmt.Fprintf(os.Stderr, "Note: %s has unapproved changes — billing continues from the version approved %s; run invoice issue %s to approve them\n", id, latest.ApprovedAt, id)
		}
		firstApproved := s.now
		if t, err := time.Parse(time.RFC3339, s.led.FirstApproval(id).ApprovedAt); err == nil {
			firstApproved = t.In(time.Local)
		}
		if _, err := s.billRecurring(id, approvedSource(latest, s.dirs.Invoices), firstApproved); err != nil && s.fail(err) {
			return
		}
	}

	// 4. Retry deliveries that failed.
	for _, e := range s.led.Entries() {
		if !e.DeliveryPending() {
			continue
		}
		if s.dryRun() {
			fmt.Printf("Would retry the delivery of %s\n", e.Claim.Number)
			continue
		}
		fmt.Printf("Retrying the delivery of %s\n", e.Claim.Number)
		if err := s.redeliver(e); err != nil && s.fail(fmt.Errorf("%s is still not delivered: %w", e.Claim.Number, err)) {
			return
		}
	}

	// 5. Report definitions that were never issued.
	var pending []string
	for id := range defs {
		if len(s.led.ForDefinition(id)) == 0 && s.led.LatestApproval(id) == nil {
			pending = append(pending, id)
		}
	}
	sort.Strings(pending)
	for _, id := range pending {
		fmt.Printf("Not issued yet: %s (issue it with invoice issue %s)\n", id, id)
	}
	if s.failures == 0 {
		fmt.Println("Run complete.")
	}
}

// resume completes an incomplete claim with its number and date.
func (s *session) resume(e *ledger.Entry, defs map[string]*definitionSource) error {
	id := e.Claim.Definition
	if e.Claim.Period != "" {
		a := s.led.LatestApproval(id)
		if a == nil {
			return fmt.Errorf("%s is incomplete, but %q has no approved version — void it", e.Claim.Number, id)
		}
		src := approvedSource(a, s.dirs.Invoices)
		cfg, _, err := layer(src, s.dirs)
		if err != nil {
			return err
		}
		if cfg.Schedule == nil {
			return fmt.Errorf("%s is incomplete, but the approved version of %q has no schedule — void it", e.Claim.Number, id)
		}
		d, err := parsePeriodKey(e.Claim.Period)
		if err != nil {
			return fmt.Errorf("%s: %w", e.Claim.Number, err)
		}
		period := cfg.Schedule.PeriodOf(d)
		return s.issueDocument(src, e.Claim.Kind, e.Claim, &period, nil, e)
	}
	src, ok := defs[id]
	if !ok {
		return fmt.Errorf("%s is incomplete, but its definition %q is gone — void it with invoice void %s --reason \"…\"", e.Claim.Number, id, e.Claim.Number)
	}
	return s.issueDocument(src, e.Claim.Kind, e.Claim, nil, s.offerEntry(e.Claim.Offer), e)
}

// checkFiles reports issued documents whose files are gone and PDFs in
// the out directory that no ledger record knows. Hashes are checked
// before each delivery and by invoice ledger verify.
func (s *session) checkFiles() {
	known := map[string]bool{}
	for _, e := range s.led.Entries() {
		if e.Issued == nil {
			continue
		}
		for _, name := range []string{e.Issued.PDF, e.Issued.Snapshot, e.Issued.XML} {
			if name == "" {
				continue
			}
			known[name] = true
			if _, err := os.Stat(filepath.Join(s.dirs.Out, name)); err != nil {
				s.fail(fmt.Errorf("%s: %s is missing from %s", e.Claim.Number, name, s.dirs.Out))
			}
		}
	}
	pdfs, _ := filepath.Glob(filepath.Join(s.dirs.Out, "*.pdf"))
	var unknown []string
	for _, p := range pdfs {
		if !known[filepath.Base(p)] {
			unknown = append(unknown, filepath.Base(p))
		}
	}
	if len(unknown) > 0 {
		fmt.Fprintf(os.Stderr, "Note: %d PDF(s) in %s have no ledger record (run invoice ledger import once, or move them out): %s\n", len(unknown), s.dirs.Out, strings.Join(unknown, ", "))
	}
}

// parsePeriodKey turns a period key back into a date inside that
// period. The keys are generated by Schedule.PeriodOf.
func parsePeriodKey(key string) (time.Time, error) {
	// YYYY-MM-DD, YYYY-MM and YYYY (month and day default to 1)
	for _, layout := range []string{"2006-01-02", "2006-01", "2006"} {
		if t, err := time.ParseInLocation(layout, key, time.Local); err == nil {
			return t, nil
		}
	}
	// YYYY-Qn: the quarter's first month
	if len(key) == 7 && key[4] == '-' && key[5] == 'Q' && key[6] >= '1' && key[6] <= '4' {
		if y, err := time.Parse("2006", key[:4]); err == nil {
			q := int(key[6]-'0') - 1
			return time.Date(y.Year(), time.Month(q*3+1), 1, 0, 0, 0, 0, time.Local), nil
		}
	}
	// YYYY-Wnn: the ISO week's Monday (January 4 is always in week 1)
	if len(key) == 8 && key[4] == '-' && key[5] == 'W' {
		if y, err := time.Parse("2006", key[:4]); err == nil {
			if w := int(key[6]-'0')*10 + int(key[7]-'0'); w >= 1 && w <= 53 {
				jan4 := time.Date(y.Year(), time.January, 4, 0, 0, 0, 0, time.Local)
				monWeek1 := jan4.AddDate(0, 0, -((int(jan4.Weekday()) + 6) % 7))
				return monWeek1.AddDate(0, 0, (w-1)*7), nil
			}
		}
	}
	return time.Time{}, fmt.Errorf("unknown period key %q", key)
}

// lineDiff shows the line changes between two definition versions.
func lineDiff(a, b string) string {
	x, y := splitLines(a), splitLines(b)
	n, m := len(x), len(y)
	if n*m > 4_000_000 {
		return "  (the definition changed; too large to show the lines)\n"
	}
	// lcs[i][j] is the longest common subsequence of x[i:] and y[j:].
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if x[i] == y[j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out strings.Builder
	i, j := 0, 0
	for i < n && j < m {
		switch {
		case x[i] == y[j]:
			i++
			j++
		case lcs[i+1][j] >= lcs[i][j+1]:
			fmt.Fprintf(&out, "  - %s\n", x[i])
			i++
		default:
			fmt.Fprintf(&out, "  + %s\n", y[j])
			j++
		}
	}
	for ; i < n; i++ {
		fmt.Fprintf(&out, "  - %s\n", x[i])
	}
	for ; j < m; j++ {
		fmt.Fprintf(&out, "  + %s\n", y[j])
	}
	if out.Len() == 0 {
		return "  (no line changes)\n"
	}
	return out.String()
}

func splitLines(s string) []string {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}
