package main

import (
	"fmt"
	"os"
	"path/filepath"
)

func companyTemplate(lang string) string {
	return fmt.Sprintf(`# ============================================================
# Company config (company.yaml)
# Create once, use with every invoice:
#   invoice generate -company company.yaml invoice.yaml
# In the container it lives at /data/company.yaml and is found
# automatically via INVOICE_DATA_DIR.
#
# TIP: keep real bank/tax data out of version control by creating a
# "company.local.yaml" next to this file with the same keys — it is
# loaded automatically and overrides these values. It is gitignored
# by default (see .gitignore: *.local.yaml).
# ============================================================

# Logo (PNG/JPG, relative or absolute path)
# logo: "./logo.png"

# Language: de, en, fr, es, it, nl, pt
language: "%s"

# Accent color (hex)
color: "#5B9BD5"

# Currency
currency: "EUR"

company:
  name: "My Company GmbH"
  address: "Sample Street 1"
  zip: "12345"
  city: "Sample City"
  country: "DE"                  # required for an e-invoice (zugferd)
  phone: "+49 123 4567890"
  email: "info@mycompany.de"
  website: "www.mycompany.de"
  tax_number: "12/345/67890"     # an e-invoice needs a tax_number or a vat_id
  vat_id: "DE123456789"
  ceo: "John Doe"
  court: "Sample City"
  bank:
    name: "Sample Bank"
    iban: "DE89 3704 0044 0532 0130 00"
    bic: "COBADEFFXXX"
    account_holder: "John Doe"

# VAT settings
vat:
  liable: true            # false = small business (no VAT shown)
  rate: 19.0               # VAT rate in percent
  # reverse_charge: true   # EU B2B: recipient owes the VAT (needs customer.vat_id)

# Tax notice (small business exemption)
# notice: "According to §19 UStG no VAT is charged."

# Payment information
payment_terms: "Payable within 14 days of invoice date."
payment_method: "Bank transfer"

# Every invoice in EUR carries an EPC QR code (GiroCode) built from
# company.bank above: a banking app scans it and fills in the transfer.
# Opt out here for all invoices, or in a definition for one.
# epc_qr: false

# Outgoing mail relay: invoices marked for delivery (mail: true in the
# invoice definition) are emailed through this relay when they are
# issued. The password is a secret — when this file lives in version
# control, keep the real credentials in a gitignored
# company.local.yaml sibling that overrides these keys.
smtp:
  # host: mail.example.com
  # port: 587                  # default 587
  # encryption: starttls       # starttls (default) | tls (implicit, e.g. port 465) | none
  # username: rechnung@mycompany.de
  # password: "app-password"   # TIP: instead of any file, inject the
  #                            # credential via the environment variable
  #                            # INVOICE_SMTP_PASSWORD (e.g. a Kubernetes
  #                            # secretKeyRef); it overrides this value.
  # from: "My Company GmbH <rechnung@mycompany.de>"   # default: company.email
  # bcc: [archive@mycompany.de]                       # optional audit copy

# Formatting overrides (optional, overrides language defaults)
# format:
#   date: "02.01.2006"          # Go date format
#   decimal_separator: ","
#   thousand_separator: "."
#   currency_before: false
#   currency_space: true

# Custom fonts (optional)
# font:
#   regular: "/path/to/font.ttf"
#   bold: "/path/to/font-bold.ttf"
`, lang)
}

// invoiceTemplate is the reference-based invoice definition: the
// customer and every item are references into the data directory, so
// an invoice stays fully reproducible — only the references and the
// resolved snapshot next to the generated PDF pin the actual data.
func invoiceTemplate(lang string) string {
	return fmt.Sprintf(`# ============================================================
# Invoice definition (invoice.yaml)
# Check it:  invoice preview invoice.yaml
# Issue it:  invoice issue invoice.yaml
# The number and the date are assigned when it is issued.
#
# References: customer -> customers/acme.yaml, product ->
# products/hosting.yaml (both are created by this init command).
# In the container the data directory is mounted at /data:
#   /data/company.yaml     your sender data
#   /data/customers/*.yaml one file per customer
#   /data/products/*.yaml  one file per product
#   /data/invoices/*.yaml  this file — move it there
#   /data/out/             generated PDFs + resolved snapshots
# ============================================================

# Language (or set in company.yaml)
language: "%s"

# Customer reference: customers/<name>.yaml holds name and address.
customer: acme

invoice:
  due_days: 14                # due date = issue date + 14

# Product references: products/<product>.yaml holds description, unit
# and unit price; quantity and the optional comment are per invoice.
items:
  - product: hosting
    quantity: 1
    # comment: "January 2026"   # optional sub-line under the position
    # price: 89.00               # optional: override the product price

# Embed the ZUGFeRD/Factur-X e-invoice XML (BASIC profile). It needs the
# country of the company and of the customer, and a seller tax id
# (company.vat_id or company.tax_number); the README lists the rest under
# "What an e-invoice needs".
# zugferd: true

# Recurring invoice: approve it once with "invoice issue"; the daily
# "invoice run" then bills every interval from the approved version:
# schedule:
#   every: month           # day | week | month | quarter | year
#   on: 1                  # day of month (weekday for week)
#   start: "2026-01-01"    # optional: first period
#   end: "2027-12-31"      # optional: last period

# Stable identity in the ledger (default: the file name) — set it
# before renaming a definition that was already issued:
# id: acme-hosting

# Email this invoice to the customer when it is issued (the SMTP relay
# is configured once in company.yaml under smtp:). Uncomment to mark
# this invoice for delivery, with additional receivers as carbon copies:
# mail: true
# mail:
#   cc: [billing@client.de]

# Notes (shown at the bottom of the invoice)
# notes: "Thank you for your business."
`, lang)
}

func offerTemplate(lang string) string {
	return fmt.Sprintf(`# ============================================================
# Offer / Angebot (offer.yaml)
# Check it:  invoice preview offer.yaml
# Issue it:  invoice issue offer.yaml
# The number and the date are assigned when it is issued. An offer
# never carries an e-invoice. Once accepted, remove "kind: offer" and
# run invoice issue again: that issues the invoice for this offer.
#
# References: customer -> customers/acme.yaml, product ->
# products/hosting.yaml (both are created by this init command).
# ============================================================

kind: offer

# Language (or set in company.yaml)
language: "%s"

# Customer reference: customers/<name>.yaml holds name and address.
customer: acme

invoice:
  valid_days: 30              # valid until issue date + 30

# Product references: products/<product>.yaml holds description, unit
# and unit price; quantity and the optional comment are per offer.
items:
  - product: hosting
    quantity: 1
    # comment: "January 2026"   # optional sub-line under the position
    # price: 89.00               # optional: override the product price

# Email this offer when it is issued (requires the smtp: relay in
# company.yaml):
# mail: true
# mail:
#   cc: [billing@client.de]

# Notes (shown at the bottom of the offer)
# notes: "This offer is non-binding and valid until the date above."
`, lang)
}

// customerTemplate is one entry of the customers/ directory: the same
// keys as the inline customer block, one file per customer. The file
// name (without extension) is the reference used in the invoice
// definition ("customer: acme" -> customers/acme.yaml).
func customerTemplate() string {
	return `# ============================================================
# Customer file (customers/<name>.yaml)
# Referenced from an invoice definition via "customer: <name>" —
# the file name (without .yaml) is the reference.
# ============================================================

name: "Sample GmbH"
contact: "Jane Doe"          # optional contact person
email: "jane@sample.de"
address: "Client Road 42"
zip: "54321"
city: "Client City"
country: "DE"                # required for an e-invoice (zugferd)
country_name: "Germany"      # optional: overrides the localized name
vat_id: "DE987654321"        # required for reverse charge invoices
`

}

// productTemplate is one entry of the products/ directory: the reusable
// catalog data of an invoice position. The per-invoice data — quantity
// and the optional comment — lives in the invoice definition, so a
// price change here applies to future invoices while past invoices
// stay reproducible through their resolved snapshots.
func productTemplate() string {
	return `# ============================================================
# Product file (products/<product>.yaml)
# Referenced from an invoice definition via "product: <product>" —
# the file name (without .yaml) is the reference.
# ============================================================

description: "Managed Hosting"
details: "Managed server, updates, monitoring and backup"   # optional sub-line
unit: "month"                                                 # e.g. hours, flat, month
price: 89.00
`
}

func paperlessTemplate() string {
	return `# ============================================================
# Paperless-ngx upload config (paperless.yaml)
# Usage: invoice -paperless generate invoice.yaml
#
# TIP: the API key is a real secret. Keep it out of version control by
# creating a "paperless.local.yaml" next to this file with the same
# keys — it is loaded automatically and overrides these values. It is
# gitignored by default (see .gitignore: *.local.yaml).
# ============================================================

url: "https://paperless.example.com"
api_key: "your-paperless-api-key"

# Tags to apply to the uploaded document (created automatically in
# Paperless if they don't exist yet).
tags:
  - "Invoices"
`
}

// scaffoldReferences creates the sample customer and product files a
// fresh invoice/quote definition references, so a scaffolded definition
// generates out of the box. Existing files are never touched.
func scaffoldReferences(customer, product string) {
	if err := os.MkdirAll("customers", 0750); err == nil {
		path := filepath.Join("customers", customer+".yaml")
		if _, err := os.Stat(path); err != nil {
			if err := os.WriteFile(path, []byte(customerTemplate()), 0600); err == nil {
				fmt.Printf("Template created: %s\n", path)
			}
		}
	}
	if err := os.MkdirAll("products", 0750); err == nil {
		path := filepath.Join("products", product+".yaml")
		if _, err := os.Stat(path); err != nil {
			if err := os.WriteFile(path, []byte(productTemplate()), 0600); err == nil {
				fmt.Printf("Template created: %s\n", path)
			}
		}
	}
}
