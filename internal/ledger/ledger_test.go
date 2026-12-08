package ledger

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func openTest(t *testing.T, out string) *Ledger {
	t.Helper()
	l, err := Open(out, Options{Wait: time.Second, Run: "test"})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func TestParseAndFormatNumbers(t *testing.T) {
	cases := []struct {
		in     string
		ok     bool
		prefix string
		year   int
		seq    int
	}{
		{"inv-2026-031", true, "inv", 2026, 31},
		{"OFF-2026-001", true, "OFF", 2026, 1},
		{"2026-029", true, "", 2026, 29},
		{"inv-2026-1000", true, "inv", 2026, 1000},
		{"inv-2026-31", false, "", 0, 0},
		{"toolongprefix-2026-001", false, "", 0, 0},
		{"inv_2026_031", false, "", 0, 0},
		{"inv-26-031", false, "", 0, 0},
	}
	for _, c := range cases {
		n, ok := ParseNumber(c.in)
		if ok != c.ok || (ok && (n.Prefix != c.prefix || n.Year != c.year || n.Seq != c.seq)) {
			t.Errorf("ParseNumber(%q) = %+v, %v", c.in, n, ok)
		}
	}
	for _, c := range []struct {
		prefix    string
		year, seq int
		want      string
	}{
		{"inv", 2026, 31, "inv-2026-031"},
		{"off", 2026, 1, "off-2026-001"},
		{"inv", 2026, 1000, "inv-2026-1000"},
		{"", 2026, 7, "2026-007"},
	} {
		if got := Format(c.prefix, c.year, c.seq); got != c.want {
			t.Errorf("Format(%q, %d, %d) = %q, want %q", c.prefix, c.year, c.seq, got, c.want)
		}
	}
	for _, p := range []string{"", "in-v", "inv1", "abcdefghi"} {
		if ValidatePrefix(p) == nil {
			t.Errorf("prefix %q must be rejected", p)
		}
	}
}

func TestClaimNumbersPerKindAndYear(t *testing.T) {
	l := openTest(t, t.TempDir())

	claim := func(kind Kind, prefix string, floor int, date, def string) string {
		t.Helper()
		e, err := l.Claim(kind, prefix, floor, Claim{Date: date, Definition: def})
		if err != nil {
			t.Fatalf("Claim: %v", err)
		}
		return e.Claim.Number
	}
	if got := claim(KindInvoice, "inv", 30, "2026-12-09", "a"); got != "inv-2026-030" {
		t.Errorf("first claim with floor 30: %s", got)
	}
	if got := claim(KindInvoice, "inv", 30, "2026-12-09", "b"); got != "inv-2026-031" {
		t.Errorf("second claim: %s", got)
	}
	// Offers have their own sequence.
	if got := claim(KindOffer, "off", 0, "2026-12-09", "c"); got != "off-2026-001" {
		t.Errorf("first offer: %s", got)
	}
	// A new year starts again; a prefix change continues the sequence.
	if got := claim(KindInvoice, "inv", 0, "2027-01-02", "d"); got != "inv-2027-001" {
		t.Errorf("new year: %s", got)
	}
	if got := claim(KindInvoice, "re", 0, "2026-12-10", "e"); got != "re-2026-032" {
		t.Errorf("prefix change must continue the sequence: %s", got)
	}
	// The floor never lowers a sequence.
	if got := l.NextNumber(KindInvoice, "inv", 2026, 5); got != "inv-2026-033" {
		t.Errorf("floor below the sequence: %s", got)
	}
	// Lookups ignore case.
	if _, ok := l.Lookup("INV-2026-030"); !ok {
		t.Error("lookup must ignore case")
	}
	// Two kinds with the same prefix would hand out a number twice.
	if _, err := l.Claim(KindOffer, "inv", 0, Claim{Date: "2027-01-02"}); err == nil {
		t.Error("an offer claim colliding with an invoice number must fail")
	}
}

func TestRecordsSurviveReopenAndStates(t *testing.T) {
	out := t.TempDir()
	l := openTest(t, out)
	now := time.Date(2026, 12, 9, 6, 0, 0, 0, time.UTC)

	issued, err := l.Claim(KindInvoice, "inv", 0, Claim{Date: "2026-12-09", Definition: "hosting", Period: "2026-12"})
	if err != nil {
		t.Fatal(err)
	}
	if issued.State() != StateIncomplete {
		t.Errorf("a fresh claim is incomplete, got %s", issued.State())
	}
	if err := l.RecordIssued(issued, Issued{PDF: "x.pdf", PDFSHA256: "abc", Deliver: true}); err != nil {
		t.Fatal(err)
	}
	if !issued.DeliveryPending() {
		t.Error("an issued document with deliver: true is pending delivery")
	}
	if err := l.RecordDelivery(issued, Delivery{To: []string{"a@example.com"}}, now); err != nil {
		t.Fatal(err)
	}
	if err := l.RecordDelivery(issued, Delivery{To: []string{"a@example.com"}}, now); err != nil {
		t.Fatal(err)
	}
	if err := l.RecordDelivery(issued, Delivery{To: []string{"a@example.com"}}, now); err != nil {
		t.Fatalf("a second resend in the same second: %v", err)
	}

	abandoned, err := l.Claim(KindInvoice, "inv", 0, Claim{Date: "2026-12-09", Definition: "broken"})
	if err != nil {
		t.Fatal(err)
	}
	if err := l.RecordVoid(abandoned, Void{}); err == nil {
		t.Error("void without a reason must fail")
	}
	if err := l.RecordVoid(abandoned, Void{Reason: "definition deleted"}); err != nil {
		t.Fatal(err)
	}
	if err := l.RecordVoid(issued, Void{Reason: "x"}); err == nil {
		t.Error("an issued document must not be voidable")
	}
	if err := l.RecordIssued(issued, Issued{PDF: "y.pdf"}); err == nil {
		t.Error("issued twice must fail")
	}
	_ = l.Close()

	re := openTest(t, out)
	e, ok := re.Lookup("inv-2026-001")
	if !ok || e.State() != StateDelivered || len(e.Resent) != 2 || e.Issued.PDFSHA256 != "abc" || e.Claim.Period != "2026-12" {
		t.Fatalf("reloaded entry: %+v", e)
	}
	v, ok := re.Lookup("inv-2026-002")
	if !ok || v.State() != StateVoid || v.Void.Reason != "definition deleted" {
		t.Fatalf("reloaded void entry: %+v", v)
	}
	// A void number is never handed out again.
	if got := re.NextNumber(KindInvoice, "inv", 2026, 0); got != "inv-2026-003" {
		t.Errorf("next number after a void: %s", got)
	}
	if got := re.ForDefinition("hosting"); len(got) != 1 || got[0].Claim.Number != "inv-2026-001" {
		t.Errorf("ForDefinition: %+v", got)
	}
	names, _ := os.ReadDir(filepath.Join(out, ListsDir, "invoices"))
	var list []string
	for _, n := range names {
		list = append(list, n.Name())
	}
	want := "inv-2026-001 inv-2026-001.delivered inv-2026-001.issued inv-2026-001.resent-20261209T060000Z inv-2026-001.resent-20261209T060000Z-2 inv-2026-002 inv-2026-002.void"
	if strings.Join(list, " ") != want {
		t.Errorf("ledger files:\n got %s\nwant %s", strings.Join(list, " "), want)
	}
}

func TestPublishNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	if err := publish(dir, "inv-2026-001", []byte("number: first\n")); err != nil {
		t.Fatal(err)
	}
	err := publish(dir, "inv-2026-001", []byte("number: second\n"))
	if !errors.Is(err, fs.ErrExist) {
		t.Fatalf("second publish must fail with ErrExist, got %v", err)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "inv-2026-001"))
	if string(data) != "number: first\n" {
		t.Errorf("record was overwritten: %q", data)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("temp files left behind: %v", entries)
	}
	info, _ := os.Stat(filepath.Join(dir, "inv-2026-001"))
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("records must be owner-only, got %v", info.Mode().Perm())
	}
}

func TestLoadIsStrict(t *testing.T) {
	cases := map[string]func(t *testing.T, lists string){
		"garbage record": func(t *testing.T, lists string) {
			write(t, filepath.Join(lists, "invoices", "inv-2026-001"), "{{not yaml")
		},
		"empty record": func(t *testing.T, lists string) {
			write(t, filepath.Join(lists, "invoices", "inv-2026-001"), "")
		},
		"unknown key": func(t *testing.T, lists string) {
			write(t, filepath.Join(lists, "invoices", "inv-2026-001"), "number: inv-2026-001\nkind: invoice\ndate: 2026-12-09\nclaimed_at: x\ncolour: red\n")
		},
		"number does not match the file": func(t *testing.T, lists string) {
			write(t, filepath.Join(lists, "invoices", "inv-2026-001"), "number: inv-2026-002\nkind: invoice\ndate: 2026-12-09\nclaimed_at: x\n")
		},
		"state without claim": func(t *testing.T, lists string) {
			write(t, filepath.Join(lists, "invoices", "inv-2026-001.issued"), "pdf: x.pdf\ndeliver: false\nissued_at: x\n")
		},
		"unknown file": func(t *testing.T, lists string) {
			write(t, filepath.Join(lists, "invoices", "README.md"), "hello")
		},
		"issued and void": func(t *testing.T, lists string) {
			write(t, filepath.Join(lists, "invoices", "inv-2026-001"), "number: inv-2026-001\nkind: invoice\ndate: 2026-12-09\nclaimed_at: x\n")
			write(t, filepath.Join(lists, "invoices", "inv-2026-001.issued"), "pdf: x.pdf\ndeliver: false\nissued_at: x\n")
			write(t, filepath.Join(lists, "invoices", "inv-2026-001.void"), "reason: x\nat: x\n")
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			out := t.TempDir()
			l := openTest(t, out)
			_ = l.Close()
			setup(t, filepath.Join(out, ListsDir))
			if _, err := Open(out, Options{Wait: time.Second}); err == nil {
				t.Fatal("Open must fail")
			}
			if _, err := Open(out, Options{ReadOnly: true}); err == nil {
				t.Fatal("a read-only Open must fail too")
			}
		})
	}
}

func TestDotFilesAreIgnored(t *testing.T) {
	out := t.TempDir()
	l := openTest(t, out)
	_ = l.Close()
	write(t, filepath.Join(out, ListsDir, "invoices", ".tmp-inv-2026-001.123"), "half a record")
	openTest(t, out)
}

func TestImport(t *testing.T) {
	l := openTest(t, t.TempDir())
	e, err := l.Import(Claim{Number: "2026-029", Kind: KindInvoice, Date: "2026-11-01"}, Issued{PDF: "a.pdf"})
	if err != nil {
		t.Fatal(err)
	}
	if !e.Claim.Imported || !e.Issued.Imported || e.State() != StateIssued || e.DeliveryPending() {
		t.Errorf("imported entry: %+v / %+v", e.Claim, e.Issued)
	}
	if _, err := l.Import(Claim{Number: "2026-029", Kind: KindInvoice, Date: "2026-11-01"}, Issued{PDF: "b.pdf"}); !errors.Is(err, fs.ErrExist) {
		t.Errorf("importing a number twice must fail with ErrExist, got %v", err)
	}
	if _, err := l.Import(Claim{Number: "RE2026/017", Kind: KindInvoice, Date: "2026-11-01"}, Issued{PDF: "c.pdf"}); err == nil {
		t.Error("a number that cannot be a file name must be rejected")
	}
	// The imported legacy number counts for the prefixed sequence.
	if got := l.NextNumber(KindInvoice, "inv", 2026, 0); got != "inv-2026-030" {
		t.Errorf("next number after a legacy 2026-029: %s", got)
	}
}

func TestApprovals(t *testing.T) {
	out := t.TempDir()
	l := openTest(t, out)
	if l.LatestApproval("hosting") != nil {
		t.Fatal("no approval yet")
	}
	now := time.Date(2026, 12, 8, 10, 15, 0, 0, time.UTC)
	if _, err := l.Approve(Approval{ID: "hosting", Source: "hosting.yaml", DefinitionSHA256: "v1", Definition: "customer: acme\n"}, now); err != nil {
		t.Fatal(err)
	}
	// A second approval in the same second still gets its own file and
	// stays the latest.
	if _, err := l.Approve(Approval{ID: "hosting", Source: "hosting.yaml", DefinitionSHA256: "v2", Definition: "customer: acme\nnotes: x\n"}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Approve(Approval{ID: "../evil"}, now); err == nil {
		t.Error("an id with a path separator must be rejected")
	}
	_ = l.Close()

	re := openTest(t, out)
	latest := re.LatestApproval("hosting")
	if latest == nil || latest.DefinitionSHA256 != "v2" || latest.Definition != "customer: acme\nnotes: x\n" {
		t.Fatalf("latest approval: %+v", latest)
	}
	if first := re.FirstApproval("hosting"); first.DefinitionSHA256 != "v1" {
		t.Errorf("first approval: %+v", first)
	}
	if ids := re.ApprovedIDs(); len(ids) != 1 || ids[0] != "hosting" {
		t.Errorf("approved ids: %v", ids)
	}
}

func TestReadOnlyDoesNotWrite(t *testing.T) {
	out := t.TempDir()
	l, err := Open(out, Options{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, ListsDir)); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a read-only open must not create the ledger")
	}
	if _, err := l.Claim(KindInvoice, "inv", 0, Claim{Date: "2026-12-09"}); err == nil {
		t.Error("a read-only ledger must refuse to claim")
	}
}

// TestLockHelper is the second process of TestLockExcludesSecondProcess:
// it holds the lock until its stdin is closed.
func TestLockHelper(t *testing.T) {
	out := os.Getenv("LEDGER_LOCK_HELPER_DIR")
	if out == "" {
		t.Skip("helper process only")
	}
	l, err := Open(out, Options{Wait: 5 * time.Second, Run: "helper"})
	if err != nil {
		t.Fatalf("helper could not lock: %v", err)
	}
	_, _ = os.Stdout.WriteString("locked\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
	_ = l.Close()
}

func TestLockExcludesSecondProcess(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX locks only")
	}
	out := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHelper$")
	cmd.Env = append(os.Environ(), "LEDGER_LOCK_HELPER_DIR="+out)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = cmd.Wait() })

	scanner := bufio.NewScanner(stdout)
	locked := false
	for scanner.Scan() {
		if scanner.Text() == "locked" {
			locked = true
			break
		}
	}
	if !locked {
		t.Fatal("helper never took the lock")
	}
	go func() { _, _ = io.Copy(io.Discard, stdout) }()

	_, err = Open(out, Options{Wait: 300 * time.Millisecond})
	if !errors.Is(err, ErrBusy) {
		t.Fatalf("a second process must not get the lock, got %v", err)
	}
	if !strings.Contains(err.Error(), "held by helper") {
		t.Errorf("the error should name the holder: %v", err)
	}

	_ = stdin.Close()
	l, err := Open(out, Options{Wait: 5 * time.Second})
	if err != nil {
		t.Fatalf("the lock must be free once the holder exits: %v", err)
	}
	_ = l.Close()
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
