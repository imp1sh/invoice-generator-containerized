package ledger

import (
	"bytes"
	"fmt"

	"go.yaml.in/yaml/v3"
)

// Claim is the first record of a number: it assigns the number and the
// issue date to a definition. It is written before anything is rendered.
type Claim struct {
	Number string `yaml:"number"`
	Kind   Kind   `yaml:"kind"`
	// Definition is the id of the definition the document is issued
	// from (empty for imported documents whose definition is unknown).
	Definition string `yaml:"definition,omitempty"`
	// Period is the billing period of a recurring invoice (2026-12).
	Period string `yaml:"period,omitempty"`
	// Offer is the offer an invoice was converted from.
	Offer string `yaml:"offer,omitempty"`
	// Supersedes is the earlier offer a revised offer replaces.
	Supersedes string `yaml:"supersedes,omitempty"`
	// Date is the issue date (YYYY-MM-DD), fixed together with the
	// number.
	Date string `yaml:"date"`
	// ClaimedAt is the time the number was claimed (RFC 3339).
	ClaimedAt string `yaml:"claimed_at"`
	// Run identifies the process that claimed the number (pod name or
	// host and pid), for diagnosing incomplete claims.
	Run string `yaml:"run,omitempty"`
	// Imported marks a document taken over from the snapshot archive.
	Imported bool `yaml:"imported,omitempty"`
}

// Issued records that the document exists: the PDF and its sidecars are
// complete, with their hashes. From here on the document never changes.
type Issued struct {
	PDF            string `yaml:"pdf"`
	PDFSHA256      string `yaml:"pdf_sha256,omitempty"`
	Snapshot       string `yaml:"snapshot,omitempty"`
	SnapshotSHA256 string `yaml:"snapshot_sha256,omitempty"`
	XML            string `yaml:"xml,omitempty"`
	XMLSHA256      string `yaml:"xml_sha256,omitempty"`
	// DefinitionSHA256 identifies the definition version the document
	// was issued from (definition file plus .local override).
	DefinitionSHA256 string `yaml:"definition_sha256,omitempty"`
	// Deliver is the delivery request at issue time: the daily run
	// retries delivery while it is true and no delivery is recorded.
	Deliver  bool   `yaml:"deliver"`
	IssuedAt string `yaml:"issued_at"`
	Tool     string `yaml:"tool,omitempty"`
	Imported bool   `yaml:"imported,omitempty"`
}

// Delivery records one successful delivery, or a delivery made another
// way and recorded by hand (Manual).
type Delivery struct {
	At        string   `yaml:"at"`
	MessageID string   `yaml:"message_id,omitempty"`
	To        []string `yaml:"to,omitempty"`
	CC        []string `yaml:"cc,omitempty"`
	BCC       []string `yaml:"bcc,omitempty"`
	Manual    bool     `yaml:"manual,omitempty"`
	Note      string   `yaml:"note,omitempty"`
}

// Void records why a claimed number never became a document.
type Void struct {
	Reason string `yaml:"reason"`
	At     string `yaml:"at"`
}

// Approval is an approved version of a recurring definition: the exact
// bytes of the definition file and its .local override at approval
// time. The daily run bills from the latest approval, not from the live
// file.
type Approval struct {
	ID               string `yaml:"id"`
	ApprovedAt       string `yaml:"approved_at"`
	Source           string `yaml:"source"`
	DefinitionSHA256 string `yaml:"definition_sha256"`
	Definition       string `yaml:"definition"`
	Local            string `yaml:"local,omitempty"`

	// file is the approval's file name in the recurring directory.
	file string
}

// File is the approval's file name.
func (a *Approval) File() string { return a.file }

// marshalRecord renders a record as YAML.
func marshalRecord(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// decodeRecord decodes a record strictly: unknown keys and empty files
// are errors, because a ledger record that does not say what it should
// must stop the command instead of being skipped.
func decodeRecord(data []byte, v any) error {
	if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("empty record")
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	return dec.Decode(v)
}
