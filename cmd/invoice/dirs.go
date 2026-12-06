// Data directory resolution: reference-based invoice definitions live in
// a data directory (company.yaml, customers/, products/, invoices/, out/)
// that is mounted into the container. Flags win over environment
// variables, environment variables over INVOICE_DATA_DIR, and
// INVOICE_DATA_DIR over the local defaults.

package main

import (
	"os"
	"path/filepath"
)

// DataDirs bundles the directories and files the generator works with.
type DataDirs struct {
	// Company is the company config to layer under the invoice
	// definition; "" keeps the old behavior of reading the company data
	// from the definition file itself.
	Company string
	// CompanyRequired marks a company path that came from -company or
	// INVOICE_COMPANY: a missing file is an error instead of being
	// silently skipped, because an invoice must never silently lose or
	// swap its sender.
	CompanyRequired bool
	// Customers is the directory customer references resolve from.
	Customers string
	// Products is the directory product references resolve from.
	Products string
	// Invoices is the directory run-due scans for definitions.
	Invoices string
	// Out is the default output directory; "" writes next to the
	// definition file (the pre-container behavior).
	Out string
}

// resolveDirs computes the effective data directories. The explicit
// flag values win, then the INVOICE_COMPANY / INVOICE_CUSTOMERS_DIR /
// INVOICE_PRODUCTS_DIR / INVOICE_INVOICES_DIR / INVOICE_OUT_DIR
// environment variables, then the layout under INVOICE_DATA_DIR
// (company.yaml, customers/, products/, invoices/, out/), then the
// local defaults: company.yaml next to the definition file, ./customers,
// ./products, ./invoices and the output next to the definition.
func resolveDirs(company, customers, products, invoices, out, configPath string) DataDirs {
	dataDir := os.Getenv("INVOICE_DATA_DIR")

	companyPath, companyRequired := company, true
	if companyPath == "" {
		companyPath = os.Getenv("INVOICE_COMPANY")
	}
	if companyPath == "" && dataDir != "" {
		companyPath = filepath.Join(dataDir, "company.yaml")
		// Best-effort default: if the data dir has no company.yaml the
		// definition may carry the company data itself.
		if _, err := os.Stat(companyPath); err != nil {
			companyPath, companyRequired = "", false
		} else {
			companyRequired = false
		}
	}
	if companyPath == "" && configPath != "" {
		// Local default: company.yaml next to the definition file, so a
		// scaffolded directory generates without any flags.
		companyPath = filepath.Join(filepath.Dir(configPath), "company.yaml")
		if _, err := os.Stat(companyPath); err != nil {
			companyPath, companyRequired = "", false
		} else {
			companyRequired = false
		}
	}

	return DataDirs{
		Company:         companyPath,
		CompanyRequired: companyRequired,
		Customers:       pickDir(customers, "INVOICE_CUSTOMERS_DIR", dataDir, "customers", "customers"),
		Products:        pickDir(products, "INVOICE_PRODUCTS_DIR", dataDir, "products", "products"),
		Invoices:        pickDir(invoices, "INVOICE_INVOICES_DIR", dataDir, "invoices", "invoices"),
		// Under the data dir, PDFs land in <data>/out; without one, the
		// local default "" writes the PDF next to the definition file
		// (the pre-container behavior).
		Out: pickDir(out, "INVOICE_OUT_DIR", dataDir, "out", ""),
	}
}

// pickDir resolves one directory: flag, then env var, then the named
// subdirectory of the data dir, then the local default. dataName and
// localName differ for the out directory: <data>/out exists only when a
// data dir is configured.
func pickDir(flagValue, envName, dataDir, dataName, localName string) string {
	if flagValue != "" {
		return flagValue
	}
	if v := os.Getenv(envName); v != "" {
		return v
	}
	if dataDir != "" {
		return filepath.Join(dataDir, dataName)
	}
	return localName
}
