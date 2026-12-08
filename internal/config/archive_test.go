package config

import (
	"os"
	"path/filepath"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestNextNumber(t *testing.T) {
	entries := []ArchiveEntry{
		{Number: "2026-001"},
		{Number: "2026-002"},
		{Number: "2026-010"},
		{Number: "2025-099"},
		{Number: "A-custom-number"}, // not YYYY-NNN: ignored for numbering
	}
	if got := NextNumber(entries, 2026, 0); got != "2026-011" {
		t.Errorf("NextNumber(2026) = %s, want 2026-011", got)
	}
	if got := NextNumber(entries, 2025, 0); got != "2025-100" {
		t.Errorf("NextNumber(2025) = %s, want 2025-100", got)
	}
	if got := NextNumber(entries, 2027, 0); got != "2027-001" {
		t.Errorf("NextNumber(2027) = %s, want 2027-001", got)
	}
	// Numbers with more than three digits keep counting up.
	entries = append(entries, ArchiveEntry{Number: "2026-999"})
	if got := NextNumber(entries, 2026, 0); got != "2026-1000" {
		t.Errorf("NextNumber(2026) = %s, want 2026-1000", got)
	}
}

func TestNumberYear(t *testing.T) {
	if y, ok := NumberYear("2026-014"); !ok || y != 2026 {
		t.Errorf("NumberYear(2026-014) = %d, %v", y, ok)
	}
	if _, ok := NumberYear("2026-14"); ok {
		t.Error(`NumberYear("2026-14") must not match (needs 3+ digits)`)
	}
	if _, ok := NumberYear("A-1"); ok {
		t.Error(`NumberYear("A-1") must not match`)
	}
}

func TestScanArchive(t *testing.T) {
	dir := t.TempDir()
	snapshot := `
invoice:
  number: 2026-007
  date: "2026-03-01"
recurring:
  definition: acme-hosting
  period: "2026-03"
items:
  - description: Hosting
    quantity: 1
    price: 89.0
`
	if err := os.WriteFile(filepath.Join(dir, "20260301; X; Rechnung 2026-007.yaml"), []byte(snapshot), 0600); err != nil {
		t.Fatal(err)
	}
	// Not a snapshot: no invoice.number → skipped.
	if err := os.WriteFile(filepath.Join(dir, "README.yaml"), []byte("note: not an invoice\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Broken YAML: skipped, not fatal.
	if err := os.WriteFile(filepath.Join(dir, "broken.yaml"), []byte("not: [valid"), 0600); err != nil {
		t.Fatal(err)
	}

	entries, err := ScanArchive(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("entries = %+v, want only the snapshot", entries)
	}
	e := entries[0]
	if e.Number != "2026-007" || e.Recurring == nil || e.Recurring.Definition != "acme-hosting" || e.Recurring.Period != "2026-03" {
		t.Errorf("entry = %+v", e)
	}
}

func TestScanArchiveOfResolvedSidecars(t *testing.T) {
	// The snapshots written by MarshalSnapshot must scan back cleanly:
	// number, recurring provenance and all.
	dir := t.TempDir()
	var cfg Config
	src := `
customer:
  name: Acme
invoice:
  number: 2026-003
  date: "2026-03-01"
items:
  - description: Hosting
    quantity: 1
    price: 89.0
recurring:
  definition: acme-hosting
  period: "2026-03"
`
	if err := yaml.Unmarshal([]byte(src), &cfg); err != nil {
		t.Fatal(err)
	}
	data, err := MarshalSnapshot(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "snapshot.yaml"), data, 0600); err != nil {
		t.Fatal(err)
	}

	entries, err := ScanArchive(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Number != "2026-003" {
		t.Fatalf("entries = %+v", entries)
	}
	if entries[0].Recurring == nil || entries[0].Recurring.Definition != "acme-hosting" || entries[0].Recurring.Period != "2026-03" {
		t.Errorf("recurring provenance lost: %+v", entries[0].Recurring)
	}
}

func TestNextNumberFloor(t *testing.T) {
	// numbering.first raises a fresh year's start and never lowers a
	// sequence that is already above it.
	if got := NextNumber(nil, 2026, 30); got != "2026-030" {
		t.Errorf("empty archive with floor 30 = %s, want 2026-030", got)
	}
	if got := NextNumber(nil, 2026, 0); got != "2026-001" {
		t.Errorf("empty archive without floor = %s, want 2026-001", got)
	}
	entries := []ArchiveEntry{{Number: "2026-005"}, {Number: "2026-040"}}
	if got := NextNumber(entries, 2026, 30); got != "2026-041" {
		t.Errorf("archive above the floor = %s, want 2026-041", got)
	}
	low := []ArchiveEntry{{Number: "2026-005"}}
	if got := NextNumber(low, 2026, 30); got != "2026-030" {
		t.Errorf("archive below the floor = %s, want 2026-030", got)
	}
}

func TestNumberParts(t *testing.T) {
	if y, n, ok := NumberParts("2026-030"); !ok || y != 2026 || n != 30 {
		t.Errorf("NumberParts(2026-030) = %d, %d, %v", y, n, ok)
	}
	if _, _, ok := NumberParts("2026-TEST"); ok {
		t.Error("NumberParts must reject non-scheme numbers")
	}
}
