// Reference resolution: invoice definitions reference a customer file
// and product files by name instead of inlining their data. Resolve
// loads those files and fills the Config with plain inline data, so the
// rendering pipeline (and the reproducible snapshot) never sees a
// reference.

package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Dirs names the directories that reference-based definitions resolve
// their customer and product references from. A reference "acme" loads
// <Customers>/acme.yaml, a product reference "hosting" loads
// <Products>/hosting.yaml. Subdirectory references such as "eu/acme"
// are allowed; parent-directory traversal is not.
type Dirs struct {
	Customers string
	Products  string
}

// Product is one reusable catalog entry: a products/<name>.yaml file
// with the item text and unit price. The per-invoice amount (quantity)
// and the optional comment live in the invoice definition, so a price
// change in the product file applies to future invoices while past
// invoices stay reproducible through their resolved snapshots.
type Product struct {
	Description string  `yaml:"description" toml:"description"`
	Details     string  `yaml:"details" toml:"details"`
	Unit        string  `yaml:"unit" toml:"unit"`
	Price       float64 `yaml:"price" toml:"price"`
}

// Resolve fills in the data behind every reference in cfg: the customer
// reference and all product references. After Resolve the Config is
// fully inline — its customer and items carry plain data, ready to
// render and to serialize as a resolved snapshot.
//
// Item merging rules for product references:
//   - description, unit and price come from the product file
//   - an explicit price on the item overrides the product price
//     (one-off discount) and an explicit unit overrides the product unit
//   - an explicit comment on the item replaces the product's default
//     details sub-line
//   - quantity defaults to 1 when omitted
func Resolve(cfg *Config, dirs Dirs) error {
	if err := resolveCustomer(&cfg.Customer, dirs.Customers); err != nil {
		return err
	}
	for i := range cfg.Items {
		if err := resolveItem(&cfg.Items[i], dirs.Products); err != nil {
			return err
		}
	}
	return nil
}

// resolveCustomer replaces a customer reference with the referenced
// file's data. An inline customer mapping (already loaded fields) is
// left as is.
func resolveCustomer(c *Customer, customersDir string) error {
	if c.Ref == "" {
		return nil
	}
	path, err := refFile(customersDir, c.Ref, "customer")
	if err != nil {
		return err
	}
	loaded, err := loadCustomerFile(path)
	if err != nil {
		return fmt.Errorf("customer %q: %w", c.Ref, err)
	}
	if loaded.Ref != "" {
		return fmt.Errorf("customer file %s references customer %q itself: references are not chained", path, loaded.Ref)
	}
	*c = *loaded
	return nil
}

// resolveItem fills an item that references a product with the product
// data and clears the reference. An inline item (description set, no
// product) is left as is.
func resolveItem(it *Item, productsDir string) error {
	if it.Product == "" {
		return nil
	}
	if it.Description != "" {
		return fmt.Errorf("item with product %q: description is set — a product item takes its description from the product file", it.Product)
	}
	path, err := refFile(productsDir, it.Product, "product")
	if err != nil {
		return err
	}
	var p Product
	if err := loadConfigFile(path, &p); err != nil {
		return fmt.Errorf("product %q: %w", it.Product, err)
	}
	if p.Description == "" {
		return fmt.Errorf("product %q: description is required", it.Product)
	}
	if it.Comment != "" {
		it.Details = it.Comment
	} else {
		it.Details = p.Details
	}
	it.Description = p.Description
	if it.Unit == "" {
		it.Unit = p.Unit
	}
	// An explicit price: 0 is a free item and an explicit quantity: 0 a
	// zero line; only a missing value takes the default.
	if !it.priceSet && it.Price == 0 {
		it.Price = p.Price
	}
	if !it.quantitySet && it.Quantity == 0 {
		it.Quantity = 1
	}
	it.ProductRef = it.Product
	it.Product = ""
	it.Comment = ""
	return nil
}

// loadCustomerFile loads a customer file: a flat mapping with the same
// keys as the inline customer block, under the same strictness and size
// limit as every other config file.
func loadCustomerFile(path string) (*Customer, error) {
	var c Customer
	if err := loadConfigFile(path, &c); err != nil {
		return nil, err
	}
	return &c, nil
}

// refFile validates a reference and returns the file it points to. A
// reference is a relative path under dir (".yaml"/".yml" extension is
// appended); ".." and absolute paths must not escape the reference
// directory, since the reference comes from a config file and must not
// be able to read arbitrary files into an invoice.
func refFile(dir, ref, what string) (string, error) {
	if ref == "" {
		return "", fmt.Errorf("empty %s reference", what)
	}
	if strings.Contains(ref, "..") {
		return "", fmt.Errorf("%s reference %q must not contain '..'", what, ref)
	}
	for _, b := range []byte{'/', '\\', 0} {
		if ref[0] == b {
			return "", fmt.Errorf("%s reference %q must be relative", what, ref)
		}
	}
	for _, ext := range []string{".yaml", ".yml"} {
		p := filepath.Join(dir, ref+ext)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("no %s file found for reference %q in %s (expected %s.yaml)", what, ref, dir, ref)
}

// loadConfigFile reads and decodes a customer or product file with the
// same strictness and size limits as the main configuration: unknown
// keys are errors, so a typo in a customer file fails the run instead of
// silently dropping the customer's address.
func loadConfigFile(path string, v any) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if info.Size() > MaxFileSize {
		return fmt.Errorf("file too large (%d bytes, max %d)", info.Size(), MaxFileSize)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return DecodeYAML(data, v)
}

// MarshalSnapshot serializes a resolved Config as a reproducible
// snapshot: everything the invoice was generated from, fully inlined.
// The schedule is dropped — a snapshot is one concrete invoice, never a
// recurring definition again — and so is the smtp: relay: it carries
// the password and belongs to the sender's environment (company.yaml),
// not to the invoice. Together with the e-invoice flag, the delivery
// request (mail:) and the recurring provenance it makes every
// generated invoice re-renderable byte-for-byte, even after customer or
// product files change.
func MarshalSnapshot(cfg *Config) ([]byte, error) {
	snap := *cfg
	snap.Schedule = nil
	snap.Smtp = nil
	// Definition-only settings: the ledger records which definition and
	// number sequence a document came from.
	snap.Kind = ""
	snap.ID = ""
	snap.Numbering = NumberingConfig{}
	out, err := yaml.Marshal(&snap)
	if err != nil {
		return nil, err
	}
	return out, nil
}
