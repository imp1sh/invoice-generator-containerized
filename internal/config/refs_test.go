package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestResolveCustomerReference(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "customers", "acme.yaml"),
		"name: Acme Corp\ncontact: Jane Smith\naddress: Road 1\nzip: \"12345\"\ncity: Munich\ncountry: DE\nvat_id: DE123\n")

	var cfg Config
	if err := yaml.Unmarshal([]byte("customer: acme\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Customer.Ref != "acme" {
		t.Fatalf("ref = %q, want acme", cfg.Customer.Ref)
	}
	if err := Resolve(&cfg, Dirs{Customers: filepath.Join(dir, "customers")}); err != nil {
		t.Fatal(err)
	}
	if cfg.Customer.Ref != "" {
		t.Error("ref not cleared after resolution")
	}
	if cfg.Customer.Name != "Acme Corp" || cfg.Customer.City != "Munich" || cfg.Customer.VatID != "DE123" {
		t.Errorf("customer not resolved: %+v", cfg.Customer)
	}
}

func TestResolveInlineCustomerStays(t *testing.T) {
	var cfg Config
	if err := yaml.Unmarshal([]byte("customer:\n  name: Inline GmbH\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if err := Resolve(&cfg, Dirs{}); err != nil {
		t.Fatal(err)
	}
	if cfg.Customer.Name != "Inline GmbH" || cfg.Customer.Ref != "" {
		t.Errorf("inline customer broken: %+v", cfg.Customer)
	}
}

func TestResolveProductItems(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "products", "hosting.yaml"),
		"description: Managed Hosting\ndetails: Updates and monitoring\nunit: month\nprice: 89.0\n")
	writeFile(t, filepath.Join(dir, "products", "hours.yaml"),
		"description: Consulting\nunit: hours\nprice: 85.0\n")

	var cfg Config
	def := `
customer:
  name: X GmbH
items:
  - product: hosting
    quantity: 2
    comment: "January 2026"
  - product: hours
    quantity: 3.5
    price: 95.0
  - description: Inline item
    quantity: 1
    price: 10.0
`
	if err := yaml.Unmarshal([]byte(def), &cfg); err != nil {
		t.Fatal(err)
	}
	if err := Resolve(&cfg, Dirs{Products: filepath.Join(dir, "products")}); err != nil {
		t.Fatal(err)
	}

	if len(cfg.Items) != 3 {
		t.Fatalf("items = %d, want 3", len(cfg.Items))
	}
	hosting := cfg.Items[0]
	if hosting.Description != "Managed Hosting" || hosting.Unit != "month" || hosting.Price != 89.0 {
		t.Errorf("hosting not resolved: %+v", hosting)
	}
	if hosting.Details != "January 2026" {
		t.Errorf("comment must replace the product details, got %q", hosting.Details)
	}
	if hosting.Product != "" || hosting.Comment != "" {
		t.Errorf("reference not cleared: %+v", hosting)
	}
	if hosting.Quantity != 2 {
		t.Errorf("quantity = %v, want 2", hosting.Quantity)
	}

	hours := cfg.Items[1]
	if hours.Price != 95.0 {
		t.Errorf("explicit price must override the product price, got %v", hours.Price)
	}
	if hours.Details != "" {
		t.Errorf("no comment: product has no details, got %q", hours.Details)
	}

	inline := cfg.Items[2]
	if inline.Description != "Inline item" || inline.Price != 10.0 || inline.Quantity != 1 {
		t.Errorf("inline item changed: %+v", inline)
	}
}

func TestResolveProductQuantityDefaultsToOne(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "products", "flat.yaml"), "description: Setup fee\nprice: 150.0\n")

	var cfg Config
	if err := yaml.Unmarshal([]byte("items:\n  - product: flat\n"), &cfg); err != nil {
		t.Fatal(err)
	}
	if err := Resolve(&cfg, Dirs{Products: filepath.Join(dir, "products")}); err != nil {
		t.Fatal(err)
	}
	if cfg.Items[0].Quantity != 1 {
		t.Errorf("quantity = %v, want default 1", cfg.Items[0].Quantity)
	}
	if cfg.Items[0].Unit != "" {
		t.Errorf("unit = %q, want empty (product has none)", cfg.Items[0].Unit)
	}
}

func TestResolveErrors(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "products", "ok.yaml"), "description: Ok\nprice: 1.0\n")
	writeFile(t, filepath.Join(dir, "products", "empty-desc.yaml"), "price: 1.0\n")
	writeFile(t, filepath.Join(dir, "customers", "chain.yaml"), "acme\n")

	cases := []struct {
		name, def, wantErr string
	}{
		{"missing customer", "customer: nobody\n", "no customer file found"},
		{"missing product", "items:\n  - product: nobody\n", "no product file found"},
		{"traversal customer", "customer: ../../etc/passwd\n", "must not contain '..'"},
		{"absolute customer", "customer: /etc/passwd\n", "must be relative"},
		{"missing description", "items:\n  - product: empty-desc\n", "description is required"},
		{"product and description", "items:\n  - product: ok\n    description: Both\n", "description is set"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var cfg Config
			if err := yaml.Unmarshal([]byte(tc.def), &cfg); err != nil {
				// The traversal/absolute refs fail at refFile, not at
				// unmarshal; a scalar is valid YAML either way.
				_ = err
			}
			err := Resolve(&cfg, Dirs{
				Customers: filepath.Join(dir, "customers"),
				Products:  filepath.Join(dir, "products"),
			})
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("Resolve error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestResolveUnknownKeysAreErrors(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "customers", "typo.yaml"), "nane: Acme\n")

	// A typo inside the definition's customer mapping must fail the
	// strict decode, not pass silently.
	var cfg Config
	err := yaml.Unmarshal([]byte("customer:\n  nane: Acme\n"), &cfg)
	if err == nil {
		t.Error("unknown key in the customer mapping must be a decode error")
	}

	// A typo inside a customer file must fail when the file is loaded.
	var cfg2 Config
	if err := yaml.Unmarshal([]byte("customer: typo\n"), &cfg2); err != nil {
		t.Fatal(err)
	}
	err = Resolve(&cfg2, Dirs{Customers: filepath.Join(dir, "customers")})
	if err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Errorf("typo in a customer file must fail the run, got %v", err)
	}
}

// A customer or product file is a config file like any other: the size
// limit SECURITY.md promises applies before anything is parsed (S8).
func TestResolveReferencedFilesAreSizeLimited(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{
		filepath.Join(dir, "customers", "huge.yaml"),
		filepath.Join(dir, "products", "huge.yaml"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0750); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(MaxFileSize + 1); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()
	}
	dirs := Dirs{Customers: filepath.Join(dir, "customers"), Products: filepath.Join(dir, "products")}

	for name, def := range map[string]string{
		"customer": "customer: huge\n",
		"product":  "items:\n  - product: huge\n",
	} {
		t.Run(name, func(t *testing.T) {
			var cfg Config
			if err := yaml.Unmarshal([]byte(def), &cfg); err != nil {
				t.Fatal(err)
			}
			err := Resolve(&cfg, dirs)
			if err == nil || !strings.Contains(err.Error(), "too large") {
				t.Errorf("Resolve error = %v, want a 'too large' error", err)
			}
		})
	}
}

func TestMarshalSnapshotRoundTrip(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "products", "p.yaml"), "description: Product X\nunit: month\nprice: 42.5\n")

	var cfg Config
	def := `
customer: acme
invoice:
  number: 2026-014
  date: "2026-03-01"
  due_days: 14
items:
  - product: p
    quantity: 1
    comment: "March"
zugferd: true
schedule:
  every: month
`
	if err := yaml.Unmarshal([]byte(def), &cfg); err != nil {
		t.Fatal(err)
	}
	// customer ref resolves to acme.yaml; the file does not exist, so
	// only the product ref is used here.
	writeFile(t, filepath.Join(dir, "customers", "acme.yaml"), "name: Acme\n")
	if err := Resolve(&cfg, Dirs{Customers: filepath.Join(dir, "customers"), Products: filepath.Join(dir, "products")}); err != nil {
		t.Fatal(err)
	}

	data, err := MarshalSnapshot(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "schedule:") {
		t.Error("snapshot must not carry the schedule")
	}
	if strings.Contains(string(data), "product:") {
		t.Error("snapshot must not carry product references")
	}
	if !strings.Contains(string(data), "recurring:") && cfg.Recurring != nil {
		t.Error("recurring provenance must be kept")
	}

	// The snapshot must load as a plain inline config and render the
	// same data.
	var reloaded Config
	if err := DecodeYAML(data, &reloaded); err != nil {
		t.Fatalf("snapshot does not load: %v\n%s", err, data)
	}
	if reloaded.Items[0].Description != "Product X" || reloaded.Items[0].Price != 42.5 {
		t.Errorf("snapshot items lost data: %+v", reloaded.Items[0])
	}
	if reloaded.Invoice.Number != "2026-014" || reloaded.Invoice.DueDays != 14 {
		t.Errorf("snapshot invoice data lost: %+v", reloaded.Invoice)
	}
	if !reloaded.Zugferd {
		t.Error("zugferd flag lost")
	}
	if reloaded.Customer.Name != "Acme" {
		t.Errorf("snapshot customer lost: %+v", reloaded.Customer)
	}
}

// An explicit price: 0 is a free item and an explicit quantity: 0 a zero
// line — only missing values take the product price and quantity 1. The
// resolved item keeps its product key for the offer price lock.
func TestResolveExplicitZeroAndProductRef(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "products", "hosting.yaml"), "description: Hosting\nprice: 89.0\n")
	var cfg Config
	def := "items:\n  - product: hosting\n    price: 0\n  - product: hosting\n    quantity: 0\n  - product: hosting\n"
	if err := DecodeYAML([]byte(def), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Items[0].HasPrice() || cfg.Items[1].HasPrice() {
		t.Errorf("HasPrice: %v %v", cfg.Items[0].HasPrice(), cfg.Items[1].HasPrice())
	}
	if err := Resolve(&cfg, Dirs{Products: filepath.Join(dir, "products")}); err != nil {
		t.Fatal(err)
	}
	got := [][2]float64{}
	for _, it := range cfg.Items {
		got = append(got, [2]float64{it.Quantity, it.Price})
		if it.ProductRef != "hosting" || it.Product != "" {
			t.Errorf("product key: %+v", it)
		}
	}
	want := [][2]float64{{1, 0}, {0, 89}, {1, 89}}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("item %d: quantity/price %v, want %v", i, got[i], want[i])
		}
	}
	if err := DecodeYAML([]byte("items:\n  - product: hosting\n    pricee: 3\n"), &cfg); err == nil || !strings.Contains(err.Error(), "pricee") {
		t.Errorf("a misspelled item key must fail: %v", err)
	}
}

// The same in TOML: its decoder never told the config that price = 0
// was written, so a free product item was billed at the product price —
// the B8 fix only covered YAML (N9).
func TestResolveExplicitZeroInTOML(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "products", "hosting.yaml"), "description: Hosting\nprice: 89.0\n")
	var cfg Config
	def := "[[items]]\nproduct = \"hosting\"\nprice = 0\n\n[[items]]\nproduct = \"hosting\"\nquantity = 0\n\n[[items]]\nproduct = \"hosting\"\n"
	if err := DecodeLayer(&cfg, []byte(def), "definition.toml", dir); err != nil {
		t.Fatal(err)
	}
	if !cfg.Items[0].HasPrice() || cfg.Items[1].HasPrice() || cfg.Items[2].HasPrice() {
		t.Errorf("HasPrice: %v %v %v", cfg.Items[0].HasPrice(), cfg.Items[1].HasPrice(), cfg.Items[2].HasPrice())
	}
	if err := Resolve(&cfg, Dirs{Products: filepath.Join(dir, "products")}); err != nil {
		t.Fatal(err)
	}
	want := [][2]float64{{1, 0}, {0, 89}, {1, 89}}
	for i, it := range cfg.Items {
		if got := [2]float64{it.Quantity, it.Price}; got != want[i] {
			t.Errorf("item %d: quantity/price %v, want %v", i, got, want[i])
		}
		if it.ProductRef != "hosting" || it.Product != "" {
			t.Errorf("item %d product key: %+v", i, it)
		}
	}

	var typo Config
	err := DecodeLayer(&typo, []byte("[[items]]\nproduct = \"hosting\"\npricee = 3\n"), "definition.toml", dir)
	if err == nil || !strings.Contains(err.Error(), "pricee") {
		t.Errorf("a misspelled item key must fail: %v", err)
	}
	if err := DecodeLayer(&typo, []byte("items = [1]\n"), "definition.toml", dir); err == nil {
		t.Error("an item that is not a table must fail")
	}
}

// Every field an inline TOML item can carry survives the decoding that
// records price and quantity.
func TestTOMLItemKeepsAllFields(t *testing.T) {
	var cfg Config
	def := `
[[items]]
description = "Web Development"
details = "Landing page"
quantity = 10
unit = "hours"
price = 85.5
date = "2026-03-01"
from = "2026-03-01"
to = "2026-03-31"
comment = "March"
`
	if err := DecodeLayer(&cfg, []byte(def), "definition.toml", t.TempDir()); err != nil {
		t.Fatal(err)
	}
	want := Item{
		Description: "Web Development", Details: "Landing page", Quantity: 10, Unit: "hours", Price: 85.5,
		Date: "2026-03-01", From: "2026-03-01", To: "2026-03-31", Comment: "March",
		priceSet: true, quantitySet: true,
	}
	if len(cfg.Items) != 1 || cfg.Items[0] != want {
		t.Errorf("item = %+v, want %+v", cfg.Items, want)
	}
}
