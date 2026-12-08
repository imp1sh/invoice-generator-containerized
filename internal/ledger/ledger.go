package ledger

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// ListsDir is the ledger directory below the out directory.
	ListsDir     = "lists"
	recurringDir = "recurring"
	lockName     = ".lock"
	// approvalTimeLayout is the timestamp in approval and resend file
	// names.
	approvalTimeLayout = "20060102T150405Z"
)

// ErrBusy is returned when another process holds the run lock for
// longer than the caller was willing to wait.
var ErrBusy = errors.New("another invoice command holds the ledger lock")

// State is the state of one number.
type State string

const (
	// StateIncomplete: claimed, but the document was never recorded as
	// issued. The next run resumes it with the same number and date.
	StateIncomplete State = "incomplete"
	// StateIssued: the document exists; delivery is pending or not
	// requested.
	StateIssued State = "issued"
	// StateDelivered: the document was delivered at least once.
	StateDelivered State = "delivered"
	// StateVoid: the claim was abandoned; the number has no document.
	StateVoid State = "void"
)

// Entry is everything the ledger knows about one number.
type Entry struct {
	Claim     Claim
	Issued    *Issued
	Delivered *Delivery
	// Resent lists later explicit deliveries, oldest first.
	Resent []Delivery
	Void   *Void
}

// State derives the number's state from its records.
func (e *Entry) State() State {
	switch {
	case e.Void != nil:
		return StateVoid
	case e.Issued == nil:
		return StateIncomplete
	case e.Delivered != nil:
		return StateDelivered
	default:
		return StateIssued
	}
}

// DeliveryPending reports whether the document was meant to be delivered
// on issue and no delivery is recorded yet.
func (e *Entry) DeliveryPending() bool {
	return e.Issued != nil && e.Issued.Deliver && e.Delivered == nil && e.Void == nil
}

// Options control how the ledger is opened.
type Options struct {
	// Wait is how long Open waits for the run lock.
	Wait time.Duration
	// ReadOnly opens the ledger without the lock and never writes.
	ReadOnly bool
	// Run identifies this process in the lock file and in claims.
	Run string
}

// Ledger is an opened ledger. A writable ledger holds the run lock until
// Close.
type Ledger struct {
	root     string
	readOnly bool
	run      string
	lock     *os.File

	entries   map[string]*Entry // by lookupKey(number)
	approvals map[string][]*Approval

	// Warning is set when the ledger's storage is usable but risky (a
	// soft NFS mount).
	Warning string
}

// Open opens the ledger below outDir. A writable ledger creates its
// directories, checks the mount, takes the run lock (waiting up to
// opt.Wait) and loads every record. Any record that cannot be read
// makes Open fail.
func Open(outDir string, opt Options) (*Ledger, error) {
	l := &Ledger{
		root:     filepath.Join(outDir, ListsDir),
		readOnly: opt.ReadOnly,
		run:      opt.Run,
	}
	if !opt.ReadOnly {
		for _, d := range []string{l.root, l.dir(KindInvoice), l.dir(KindOffer), filepath.Join(l.root, recurringDir)} {
			if err := os.MkdirAll(d, 0o750); err != nil {
				return nil, fmt.Errorf("creating the ledger: %w", err)
			}
		}
		warning, err := checkMount(l.root)
		if err != nil {
			return nil, err
		}
		l.Warning = warning
		if err := l.acquire(opt.Wait); err != nil {
			return nil, err
		}
	}
	if err := l.load(); err != nil {
		_ = l.Close()
		return nil, err
	}
	return l, nil
}

// Close releases the run lock.
func (l *Ledger) Close() error {
	if l.lock == nil {
		return nil
	}
	err := l.lock.Close() // closing the descriptor releases the lock
	l.lock = nil
	return err
}

// Root is the ledger directory.
func (l *Ledger) Root() string { return l.root }

func (l *Ledger) dir(k Kind) string { return filepath.Join(l.root, k.Dir()) }

func (l *Ledger) acquire(wait time.Duration) error {
	path := filepath.Join(l.root, lockName)
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("opening the ledger lock: %w", err)
	}
	deadline := time.Now().Add(wait)
	for {
		ok, err := tryLock(f)
		if err != nil {
			_ = f.Close()
			return fmt.Errorf("locking the ledger: %w", err)
		}
		if ok {
			break
		}
		if time.Now().After(deadline) {
			_ = f.Close()
			holder, _ := os.ReadFile(path)
			if h := strings.TrimSpace(string(holder)); h != "" {
				return fmt.Errorf("%w (%s)", ErrBusy, h)
			}
			return ErrBusy
		}
		time.Sleep(200 * time.Millisecond)
	}
	// Tell a waiting process who holds the lock. Best effort: the lock
	// itself is what matters.
	info := fmt.Sprintf("held by %s since %s\n", l.run, time.Now().UTC().Format(time.RFC3339))
	if err := f.Truncate(0); err == nil {
		_, _ = f.WriteAt([]byte(info), 0)
	}
	l.lock = f
	return nil
}

// load reads every record. It is strict: an unreadable or unparseable
// record, a state file without its claim or an unknown file stops it.
func (l *Ledger) load() error {
	l.entries = map[string]*Entry{}
	l.approvals = map[string][]*Approval{}
	for _, kind := range Kinds {
		if err := l.loadKind(kind); err != nil {
			return err
		}
	}
	return l.loadApprovals()
}

func (l *Ledger) loadKind(kind Kind) error {
	dir := l.dir(kind)
	names, err := readDirNames(dir)
	if err != nil {
		return err
	}
	type stateFile struct{ base, suffix, name string }
	var states []stateFile
	for _, name := range names {
		if strings.HasPrefix(name, ".") {
			continue // temp files of an interrupted write
		}
		base, suffix, isState := strings.Cut(name, ".")
		if isState {
			states = append(states, stateFile{base, suffix, name})
			continue
		}
		var c Claim
		if err := readRecord(filepath.Join(dir, name), &c); err != nil {
			return err
		}
		if c.Number != name || c.Kind != kind {
			return fmt.Errorf("ledger record %s: it claims number %q of kind %q", filepath.Join(dir, name), c.Number, c.Kind)
		}
		key := lookupKey(name)
		if other, dup := l.entries[key]; dup {
			return fmt.Errorf("ledger: number %s is claimed twice (%s and %s)", name, other.Claim.Number, name)
		}
		l.entries[key] = &Entry{Claim: c}
	}
	for _, s := range states {
		e := l.entries[lookupKey(s.base)]
		path := filepath.Join(dir, s.name)
		if e == nil || e.Claim.Number != s.base || e.Claim.Kind != kind {
			return fmt.Errorf("ledger record %s has no claim %s", path, filepath.Join(dir, s.base))
		}
		switch {
		case s.suffix == "issued":
			e.Issued = &Issued{}
			if err := readRecord(path, e.Issued); err != nil {
				return err
			}
		case s.suffix == "delivered":
			e.Delivered = &Delivery{}
			if err := readRecord(path, e.Delivered); err != nil {
				return err
			}
		case s.suffix == "void":
			e.Void = &Void{}
			if err := readRecord(path, e.Void); err != nil {
				return err
			}
		case strings.HasPrefix(s.suffix, "resent-"):
			var d Delivery
			if err := readRecord(path, &d); err != nil {
				return err
			}
			e.Resent = append(e.Resent, d) // names sort chronologically
		default:
			return fmt.Errorf("unexpected file in the ledger: %s", path)
		}
	}
	for _, e := range l.entries {
		if e.Void != nil && e.Issued != nil {
			return fmt.Errorf("ledger: %s is recorded both as issued and as void", e.Claim.Number)
		}
	}
	return nil
}

func (l *Ledger) loadApprovals() error {
	dir := filepath.Join(l.root, recurringDir)
	names, err := readDirNames(dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		if strings.HasPrefix(name, ".") {
			continue
		}
		id, ok := approvalID(name)
		if !ok {
			return fmt.Errorf("unexpected file in the ledger: %s", filepath.Join(dir, name))
		}
		a := &Approval{file: name}
		if err := readRecord(filepath.Join(dir, name), a); err != nil {
			return err
		}
		if a.ID != id {
			return fmt.Errorf("ledger record %s approves %q, not %q", filepath.Join(dir, name), a.ID, id)
		}
		l.approvals[id] = append(l.approvals[id], a) // names sort chronologically
	}
	return nil
}

// approvalID extracts the definition id from "<id>.<timestamp>.yaml".
func approvalID(name string) (string, bool) {
	stem, ok := strings.CutSuffix(name, ".yaml")
	if !ok {
		return "", false
	}
	dot := strings.LastIndex(stem, ".")
	if dot <= 0 {
		return "", false
	}
	if _, err := time.Parse(approvalTimeLayout, stem[dot+1:]); err != nil {
		return "", false
	}
	return stem[:dot], true
}

func readDirNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading the ledger: %w", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names, nil
}

func readRecord(path string, v any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading ledger record: %w", err)
	}
	if err := decodeRecord(data, v); err != nil {
		return fmt.Errorf("ledger record %s: %w", path, err)
	}
	return nil
}

// ============================================================
// Queries
// ============================================================

// Lookup finds a number, ignoring case.
func (l *Ledger) Lookup(number string) (*Entry, bool) {
	e, ok := l.entries[lookupKey(number)]
	return e, ok
}

// Entries returns every entry: invoices before offers, then by year,
// sequence and number.
func (l *Ledger) Entries() []*Entry {
	out := make([]*Entry, 0, len(l.entries))
	for _, e := range l.entries {
		out = append(out, e)
	}
	sortEntries(out)
	return out
}

// ForDefinition returns the entries of one definition in claim order.
func (l *Ledger) ForDefinition(id string) []*Entry {
	var out []*Entry
	for _, e := range l.entries {
		if e.Claim.Definition == id {
			out = append(out, e)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Claim.ClaimedAt != out[j].Claim.ClaimedAt {
			return out[i].Claim.ClaimedAt < out[j].Claim.ClaimedAt
		}
		return lessNumber(out[i].Claim.Number, out[j].Claim.Number)
	})
	return out
}

func sortEntries(es []*Entry) {
	kindOrder := map[Kind]int{KindInvoice: 0, KindOffer: 1}
	sort.SliceStable(es, func(i, j int) bool {
		a, b := es[i].Claim, es[j].Claim
		if a.Kind != b.Kind {
			return kindOrder[a.Kind] < kindOrder[b.Kind]
		}
		return lessNumber(a.Number, b.Number)
	})
}

// lessNumber orders numbers by year and sequence; numbers outside the
// scheme sort after them by text.
func lessNumber(a, b string) bool {
	na, okA := ParseNumber(a)
	nb, okB := ParseNumber(b)
	switch {
	case okA && okB:
		if na.Year != nb.Year {
			return na.Year < nb.Year
		}
		if na.Seq != nb.Seq {
			return na.Seq < nb.Seq
		}
		return a < b
	case okA != okB:
		return okA
	default:
		return a < b
	}
}

// NextNumber is the number the next claim of the kind would get in the
// year: the highest sequence of that kind and year plus one, never below
// floor. Every record counts — voided and incomplete claims and numbers
// with another prefix or none — so a number is never reused and a prefix
// change never restarts the sequence.
func (l *Ledger) NextNumber(kind Kind, prefix string, year, floor int) string {
	highest := 0
	if floor > 1 {
		highest = floor - 1
	}
	for _, e := range l.entries {
		if e.Claim.Kind != kind {
			continue
		}
		if n, ok := ParseNumber(e.Claim.Number); ok && n.Year == year && n.Seq > highest {
			highest = n.Seq
		}
	}
	return Format(prefix, year, highest+1)
}

// ============================================================
// Writing
// ============================================================

func (l *Ledger) writable() error {
	if l.readOnly || l.lock == nil {
		return errors.New("the ledger was opened read-only")
	}
	return nil
}

// Claim assigns the next number of the kind in the year of c.Date and
// records the claim. Number, Kind, ClaimedAt and Run are filled in.
func (l *Ledger) Claim(kind Kind, prefix string, floor int, c Claim) (*Entry, error) {
	if err := l.writable(); err != nil {
		return nil, err
	}
	if !kind.valid() {
		return nil, fmt.Errorf("unknown document kind %q", kind)
	}
	if err := ValidatePrefix(prefix); err != nil {
		return nil, err
	}
	date, err := time.Parse("2006-01-02", c.Date)
	if err != nil {
		return nil, fmt.Errorf("claim date %q: %w", c.Date, err)
	}
	c.Kind = kind
	if c.ClaimedAt == "" {
		c.ClaimedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if c.Run == "" {
		c.Run = l.run
	}
	for attempt := 0; attempt < 100; attempt++ {
		c.Number = l.NextNumber(kind, prefix, date.Year(), floor)
		if _, taken := l.entries[lookupKey(c.Number)]; taken {
			// Another kind uses the same prefix: never hand out a
			// number twice.
			return nil, fmt.Errorf("number %s is already used by another document kind — give every kind its own prefix", c.Number)
		}
		e, err := l.putClaim(c)
		if errors.Is(err, fs.ErrExist) {
			// Someone wrote the ledger without holding the lock.
			// Re-read it and take the next number.
			if err := l.load(); err != nil {
				return nil, err
			}
			continue
		}
		return e, err
	}
	return nil, fmt.Errorf("could not claim a %s number: the ledger keeps changing", kind)
}

// Import records a document taken over from the snapshot archive under
// its existing number.
func (l *Ledger) Import(c Claim, is Issued) (*Entry, error) {
	if err := l.writable(); err != nil {
		return nil, err
	}
	if !c.Kind.valid() {
		return nil, fmt.Errorf("unknown document kind %q", c.Kind)
	}
	if !ValidRecordName(c.Number) {
		return nil, fmt.Errorf("number %q cannot be stored in the ledger (letters, digits, '-' and '_' only)", c.Number)
	}
	if _, taken := l.entries[lookupKey(c.Number)]; taken {
		return nil, fmt.Errorf("number %s is already in the ledger: %w", c.Number, fs.ErrExist)
	}
	c.Imported = true
	is.Imported = true
	e, err := l.putClaim(c)
	if err != nil {
		return nil, err
	}
	if err := l.RecordIssued(e, is); err != nil {
		return nil, err
	}
	return e, nil
}

func (l *Ledger) putClaim(c Claim) (*Entry, error) {
	data, err := marshalRecord(c)
	if err != nil {
		return nil, err
	}
	if err := publish(l.dir(c.Kind), c.Number, data); err != nil {
		return nil, err
	}
	e := &Entry{Claim: c}
	l.entries[lookupKey(c.Number)] = e
	return e, nil
}

// RecordIssued records that the entry's document is complete.
func (l *Ledger) RecordIssued(e *Entry, is Issued) error {
	if err := l.writable(); err != nil {
		return err
	}
	if e.Issued != nil {
		return fmt.Errorf("%s is already recorded as issued", e.Claim.Number)
	}
	if e.Void != nil {
		return fmt.Errorf("%s is void", e.Claim.Number)
	}
	if is.IssuedAt == "" {
		is.IssuedAt = time.Now().UTC().Format(time.RFC3339)
	}
	if err := l.putState(e, "issued", is); err != nil {
		return err
	}
	e.Issued = &is
	return nil
}

// RecordDelivery records a delivery: the first one as .delivered, later
// ones as .resent-<time>.
func (l *Ledger) RecordDelivery(e *Entry, d Delivery, now time.Time) error {
	if err := l.writable(); err != nil {
		return err
	}
	if e.Issued == nil {
		return fmt.Errorf("%s is not issued", e.Claim.Number)
	}
	if d.At == "" {
		d.At = now.UTC().Format(time.RFC3339)
	}
	if e.Delivered == nil {
		if err := l.putState(e, "delivered", d); err != nil {
			return err
		}
		e.Delivered = &d
		return nil
	}
	suffix := "resent-" + now.UTC().Format(approvalTimeLayout)
	for i := 2; ; i++ {
		err := l.putState(e, suffix, d)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrExist) || i > 99 {
			return err
		}
		suffix = fmt.Sprintf("resent-%s-%d", now.UTC().Format(approvalTimeLayout), i)
	}
	e.Resent = append(e.Resent, d)
	return nil
}

// RecordVoid abandons an incomplete claim.
func (l *Ledger) RecordVoid(e *Entry, v Void) error {
	if err := l.writable(); err != nil {
		return err
	}
	switch e.State() {
	case StateVoid:
		return fmt.Errorf("%s is already void", e.Claim.Number)
	case StateIssued, StateDelivered:
		return fmt.Errorf("%s is issued and cannot be voided — an issued document can only be corrected by a new document", e.Claim.Number)
	}
	if strings.TrimSpace(v.Reason) == "" {
		return errors.New("a reason is required to void a number")
	}
	if v.At == "" {
		v.At = time.Now().UTC().Format(time.RFC3339)
	}
	if err := l.putState(e, "void", v); err != nil {
		return err
	}
	e.Void = &v
	return nil
}

func (l *Ledger) putState(e *Entry, suffix string, v any) error {
	data, err := marshalRecord(v)
	if err != nil {
		return err
	}
	return publish(l.dir(e.Claim.Kind), e.Claim.Number+"."+suffix, data)
}

// ============================================================
// Approvals of recurring definitions
// ============================================================

// LatestApproval is the version of a recurring definition the daily run
// bills from, or nil when the definition was never approved.
func (l *Ledger) LatestApproval(id string) *Approval {
	as := l.approvals[id]
	if len(as) == 0 {
		return nil
	}
	return as[len(as)-1]
}

// FirstApproval is the oldest approval of a recurring definition.
func (l *Ledger) FirstApproval(id string) *Approval {
	as := l.approvals[id]
	if len(as) == 0 {
		return nil
	}
	return as[0]
}

// ApprovedIDs lists every recurring definition with an approval.
func (l *Ledger) ApprovedIDs() []string {
	ids := make([]string, 0, len(l.approvals))
	for id := range l.approvals {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// Approve records a new approved version of a recurring definition.
func (l *Ledger) Approve(a Approval, now time.Time) (*Approval, error) {
	if err := l.writable(); err != nil {
		return nil, err
	}
	if a.ID == "" || strings.ContainsAny(a.ID, `/\`) || strings.HasPrefix(a.ID, ".") {
		return nil, fmt.Errorf("invalid definition id %q", a.ID)
	}
	a.ApprovedAt = now.UTC().Format(time.RFC3339)
	data, err := marshalRecord(&a)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(l.root, recurringDir)
	stamp := now.UTC()
	for attempt := 0; ; attempt++ {
		name := a.ID + "." + stamp.Format(approvalTimeLayout) + ".yaml"
		err := publish(dir, name, data)
		if err == nil {
			a.file = name
			break
		}
		if !errors.Is(err, fs.ErrExist) || attempt > 10 {
			return nil, err
		}
		// Two approvals in the same second: the later one gets the
		// next second, so the order of the names stays the order of
		// the approvals.
		stamp = stamp.Add(time.Second)
	}
	l.approvals[a.ID] = append(l.approvals[a.ID], &a)
	return &a, nil
}
