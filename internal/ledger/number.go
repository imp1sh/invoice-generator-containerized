// Package ledger is the append-only record of every issued document:
// one file per number and state change under <out>/lists/. It assigns
// document numbers, records what was issued and delivered, and keeps
// the approved versions of recurring definitions. Every file is written
// once and never modified; the package never deletes a ledger file.
//
// See docs/design/issuing.md for the design.
package ledger

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Kind is a document kind. Each kind has its own number sequence and
// its own ledger directory.
type Kind string

const (
	// KindInvoice is an invoice (Rechnung).
	KindInvoice Kind = "invoice"
	// KindOffer is an offer (Angebot).
	KindOffer Kind = "offer"
)

// Kinds lists every kind in a stable order.
var Kinds = []Kind{KindInvoice, KindOffer}

// Dir is the ledger subdirectory that holds the kind's records.
func (k Kind) Dir() string {
	switch k {
	case KindInvoice:
		return "invoices"
	case KindOffer:
		return "offers"
	}
	return ""
}

// DefaultPrefix is the number prefix of the kind when company.yaml
// configures none.
func (k Kind) DefaultPrefix() string {
	switch k {
	case KindInvoice:
		return "inv"
	case KindOffer:
		return "off"
	}
	return ""
}

func (k Kind) valid() bool { return k.Dir() != "" }

var prefixPattern = regexp.MustCompile(`^[A-Za-z]{1,8}$`)

// ValidatePrefix checks a configured number prefix: 1-8 ASCII letters,
// so the number stays valid in file names and in the SEPA character set
// of a bank transfer reference.
func ValidatePrefix(prefix string) error {
	if !prefixPattern.MatchString(prefix) {
		return fmt.Errorf("number prefix %q must be 1-8 ASCII letters", prefix)
	}
	return nil
}

// numberPattern is the number scheme: an optional prefix, the four-digit
// year and a sequence of at least three digits. Legacy numbers without a
// prefix (2026-029) match too, so they keep counting after a migration.
var numberPattern = regexp.MustCompile(`^(?:([A-Za-z]{1,8})-)?(\d{4})-(\d{3,9})$`)

// Number is a parsed document number.
type Number struct {
	Prefix string
	Year   int
	Seq    int
}

// ParseNumber parses "inv-2026-031" and the legacy form "2026-031".
func ParseNumber(s string) (Number, bool) {
	m := numberPattern.FindStringSubmatch(s)
	if m == nil {
		return Number{}, false
	}
	year, err := strconv.Atoi(m[2])
	if err != nil {
		return Number{}, false
	}
	seq, err := strconv.Atoi(m[3])
	if err != nil {
		return Number{}, false
	}
	return Number{Prefix: m[1], Year: year, Seq: seq}, true
}

// Format builds a number: prefix-year-seq with the sequence zero-padded
// to at least three digits (inv-2026-031, inv-2026-1000).
func Format(prefix string, year, seq int) string {
	if prefix == "" {
		return fmt.Sprintf("%04d-%03d", year, seq)
	}
	return fmt.Sprintf("%s-%04d-%03d", prefix, year, seq)
}

// lookupKey makes number lookups case-insensitive: INV-2026-031 finds
// inv-2026-031.
func lookupKey(number string) string { return strings.ToLower(number) }

// recordNamePattern is what a number must look like to be a ledger file
// name: no dots (they separate the state suffix), no path separators.
// Legacy numbers outside the scheme are accepted if they fit.
var recordNamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// ValidRecordName reports whether number can be stored in the ledger.
func ValidRecordName(number string) bool { return recordNamePattern.MatchString(number) }
