// Definitions: the invoice and offer files in the invoices directory,
// and the approved copies of recurring definitions kept in the ledger.
// Both decode the same way — company.yaml first, then the definition
// and its .local override, key by key.

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/imp1sh/invoice-generator-containerized/internal/config"
	"github.com/imp1sh/invoice-generator-containerized/internal/ledger"
)

// definitionSource is one version of a definition: the live file, or an
// approved copy from the ledger.
type definitionSource struct {
	// Path is the definition file. For an approved copy the file may no
	// longer exist.
	Path string
	// Name is the file name; its extension selects the parser.
	Name string
	// Dir resolves relative logo, font and template paths.
	Dir string
	// Raw and Local are the bytes of the definition and of its .local
	// override (nil without one).
	Raw   []byte
	Local []byte
	// Sum identifies this version (definition plus override).
	Sum string
	// Approval is set when the source is an approved copy.
	Approval *ledger.Approval
}

// readDefinition reads a definition file and its .local override.
func readDefinition(path string) (*definitionSource, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("definition not found: %s", path)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("%s is a directory, not a definition", path)
	}
	if info.Size() > config.MaxFileSize {
		return nil, fmt.Errorf("%s: file too large (%d bytes, max %d)", path, info.Size(), config.MaxFileSize)
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	src := &definitionSource{Path: abs, Name: filepath.Base(abs), Dir: filepath.Dir(abs), Raw: raw}
	local, err := os.ReadFile(config.LocalOverridePath(abs))
	switch {
	case err == nil:
		src.Local = local
	case !errors.Is(err, fs.ErrNotExist):
		return nil, err
	}
	src.Sum = definitionSum(src.Raw, src.Local)
	return src, nil
}

// approvedSource turns an approval from the ledger back into a source.
func approvedSource(a *ledger.Approval, invoicesDir string) *definitionSource {
	src := &definitionSource{
		Path:     filepath.Join(invoicesDir, a.Source),
		Name:     a.Source,
		Dir:      invoicesDir,
		Raw:      []byte(a.Definition),
		Sum:      a.DefinitionSHA256,
		Approval: a,
	}
	if a.Local != "" {
		src.Local = []byte(a.Local)
	}
	return src
}

// definitionSum identifies a definition version: the definition bytes,
// followed by the override's bytes when there is one.
func definitionSum(raw, local []byte) string {
	h := sha256.New()
	h.Write(raw)
	if local != nil {
		h.Write([]byte("\n\x00local override\x00\n"))
		h.Write(local)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// decodeDefinition decodes the definition and its override on top of
// cfg.
func decodeDefinition(cfg *config.Config, src *definitionSource) error {
	if err := config.DecodeLayer(cfg, src.Raw, src.Name, src.Dir); err != nil {
		return fmt.Errorf("%s: %w", src.Name, err)
	}
	if src.Local != nil {
		name := config.LocalOverridePath(src.Name)
		if err := config.DecodeLayer(cfg, src.Local, name, src.Dir); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	return nil
}

// definitionOnly decodes just the definition layers: what the
// definition itself sets, without the company defaults.
func definitionOnly(src *definitionSource) (*config.Config, error) {
	cfg := &config.Config{}
	if err := decodeDefinition(cfg, src); err != nil {
		return nil, err
	}
	return cfg, nil
}

// loadCompany layers company.yaml (and its .local override) into cfg.
// It returns the company config path, or "" when there is none.
func loadCompany(cfg *config.Config, dirs DataDirs) (string, error) {
	if dirs.Company == "" {
		return "", nil
	}
	if _, err := os.Stat(dirs.Company); err != nil {
		if dirs.CompanyRequired {
			return "", fmt.Errorf("company config not found: %s", dirs.Company)
		}
		return "", nil
	}
	if _, err := config.LoadInto(cfg, dirs.Company); err != nil {
		return "", fmt.Errorf("loading company config: %w", err)
	}
	return dirs.Company, nil
}

// layer merges company.yaml and the definition, key by key.
func layer(src *definitionSource, dirs DataDirs) (*config.Config, string, error) {
	cfg := &config.Config{}
	companyPath, err := loadCompany(cfg, dirs)
	if err != nil {
		return nil, "", err
	}
	if err := decodeDefinition(cfg, src); err != nil {
		return nil, "", err
	}
	return cfg, companyPath, nil
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// definitionID is the definition's identity in the ledger: id:, the
// older schedule.id, or the file name without extension.
func definitionID(cfg *config.Config, name string) (string, error) {
	id := cfg.ID
	if cfg.Schedule != nil && cfg.Schedule.ID != "" {
		if id != "" && id != cfg.Schedule.ID {
			return "", fmt.Errorf("id %q and schedule.id %q differ — keep one of them", id, cfg.Schedule.ID)
		}
		id = cfg.Schedule.ID
	}
	if id == "" {
		id = strings.TrimSuffix(name, filepath.Ext(name))
	}
	if !idPattern.MatchString(id) {
		return "", fmt.Errorf("definition id %q: use letters, digits, '.', '_' and '-' only (set id: or rename the file)", id)
	}
	return id, nil
}

// definitionKind reads kind: (invoice by default).
func definitionKind(cfg *config.Config) (ledger.Kind, error) {
	switch cfg.Kind {
	case "", config.KindInvoice:
		return ledger.KindInvoice, nil
	case config.KindOffer:
		return ledger.KindOffer, nil
	}
	return "", fmt.Errorf("kind must be invoice or offer, got %q", cfg.Kind)
}

// checkDefinitionKeys rejects keys that only the tool or a snapshot may
// set: numbers and issue dates are assigned when a document is issued.
func checkDefinitionKeys(cfg *config.Config, def *config.Config) error {
	var errs []error
	if cfg.Document != "" {
		errs = append(errs, errors.New("document: is set — this file is a snapshot of an issued document, not a definition (resend it with invoice send <number>)"))
	}
	if strings.TrimSpace(string(cfg.Invoice.Number)) != "" {
		errs = append(errs, errors.New("invoice.number: numbers are assigned when the document is issued — remove it"))
	}
	if strings.TrimSpace(cfg.Invoice.Date) != "" {
		errs = append(errs, errors.New("invoice.date: a document is dated on the day it is issued — remove it"))
	}
	if cfg.Recurring != nil {
		errs = append(errs, errors.New("recurring: belongs to snapshots — remove it"))
	}
	if def != nil && (def.Numbering.First != nil || def.Numbering.Invoice.Prefix != "" || def.Numbering.Invoice.First != nil ||
		def.Numbering.Offer.Prefix != "" || def.Numbering.Offer.First != nil) {
		errs = append(errs, errors.New("numbering: is a company setting — set it in company.yaml, not in a definition"))
	}
	if def != nil && cfg.Schedule != nil && def.Invoice.DueDate != "" {
		errs = append(errs, errors.New("invoice.due_date: a recurring definition uses due_days — one fixed due date cannot fit every period"))
	}
	if def != nil && (def.Invoice.Offer != "" || def.Invoice.OfferDate != "") {
		errs = append(errs, errors.New("invoice.offer: the offer of an invoice is recorded when it is issued — remove it"))
	}
	if def != nil {
		for i, it := range def.Items {
			if it.ProductRef != "" {
				errs = append(errs, fmt.Errorf("items[%d].product_ref belongs to snapshots — reference the product with product: instead", i+1))
			}
		}
	}
	return errors.Join(errs...)
}

// definitionIndex maps the ids of the live definitions in the invoices
// directory to their sources. Files that cannot be read or identified
// are returned as problems.
func definitionIndex(invoicesDir string) (map[string]*definitionSource, []error) {
	paths, err := listDefinitions(invoicesDir)
	if err != nil {
		return nil, []error{err}
	}
	index := map[string]*definitionSource{}
	var problems []error
	for _, path := range paths {
		src, err := readDefinition(path)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		def, err := definitionOnly(src)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		id, err := definitionID(def, src.Name)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s: %w", src.Name, err))
			continue
		}
		if other, dup := index[id]; dup {
			problems = append(problems, fmt.Errorf("%s and %s have the same id %q — give one of them its own id", other.Name, src.Name, id))
			continue
		}
		index[id] = src
	}
	return index, problems
}

// resolveDefinitionArg finds the definition a command line argument
// names: a path, or a name in the invoices directory (with or without
// extension).
func resolveDefinitionArg(arg, invoicesDir string) (string, error) {
	if strings.ContainsAny(arg, `/\`) || hasDefinitionExt(arg) {
		if _, err := os.Stat(arg); err == nil {
			return arg, nil
		}
	}
	if invoicesDir != "" && !strings.ContainsAny(arg, `/\`) {
		for _, ext := range []string{"", ".yaml", ".yml", ".toml"} {
			p := filepath.Join(invoicesDir, arg+ext)
			if info, err := os.Stat(p); err == nil && !info.IsDir() {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("definition not found: %s (looked in %s)", arg, invoicesDir)
}

func hasDefinitionExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".yaml", ".yml", ".toml":
		return true
	}
	return false
}
