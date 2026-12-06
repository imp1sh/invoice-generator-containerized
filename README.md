# invoice-generator

[![CI](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/ci.yml/badge.svg)](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/ci.yml)
[![Security](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/security.yml/badge.svg)](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/security.yml)
[![Image](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/image.yml/badge.svg)](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/image.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

A cloud-native fork of [kiefer-networks/invoice-generator](https://github.com/kiefer-networks/invoice-generator)
that generates professional invoice and quote PDFs from a data volume:
customers and products are referenced, not duplicated, every invoice is
fully reproducible through a resolved snapshot, and recurring invoices
run on a Kubernetes CronJob. Ships as a container image for
linux/amd64 and linux/arm64 — Windows and macOS are not supported.

- **Container image** built automatically on every push to `main`:
  `ghcr.io/imp1sh/invoice-generator-containerized`
- **Reference-based invoices**: `customer: acme` and
  `product: hosting` resolve against `customers/` and `products/` on the
  mounted data volume
- **Fully reproducible**: every generation writes a resolved snapshot
  YAML next to the PDF — customer, items and prices pinned, re-renderable
  byte-for-byte even after the referenced files change
- **Recurring invoices**: a `schedule:` block plus a single daily
  Kubernetes CronJob (`invoice run-due`); reruns and retries are
  idempotent
- **ZUGFeRD / Factur-X** e-invoice XML embedding (BASIC profile,
  EN 16931) — invoices only
- **Dual renderer**: HTML template + headless Chromium (best quality)
  with a built-in fpdf fallback
- **7 languages**, locale-aware formatting, 20+ currencies
- **Paperless-ngx upload** of the generated PDF
- **No business data in the image or the repo** — the fork is public,
  so everything customer-related lives on the mounted volume only

## Quick Start (container)

```bash
# The data volume layout
mkdir -p data/{customers,products,invoices,out}

# Your sender data (keep bank details in company.local.yaml, not here)
docker run --rm -v "$PWD/data:/data" \
  ghcr.io/imp1sh/invoice-generator-containerized:latest \
  init company

# A customer and a product
docker run --rm -v "$PWD/data:/data" \
  ghcr.io/imp1sh/invoice-generator-containerized:latest \
  init customer acme     # -> writes acme.yaml, move to customers/
docker run --rm -v "$PWD/data:/data" \
  ghcr.io/imp1sh/invoice-generator-containerized:latest \
  init product hosting   # -> writes hosting.yaml, move to products/

# An invoice definition referencing them, then generate
docker run --rm -v "$PWD/data:/data" \
  ghcr.io/imp1sh/invoice-generator-containerized:latest \
  init invoice           # -> invoice.yaml, move to invoices/
docker run --rm -v "$PWD/data:/data" \
  ghcr.io/imp1sh/invoice-generator-containerized:latest \
  generate /data/invoices/invoice.yaml
```

The generated PDF and its snapshot land in `data/out/`:

```
data/
├── company.yaml         # your sender data
├── customers/
│   └── acme.yaml       # referenced by "customer: acme"
├── products/
│   └── hosting.yaml    # referenced by "product: hosting"
├── invoices/
│   └── invoice.yaml    # one definition per invoice
└── out/                # generated PDFs + snapshots
```

The same commands work with a locally built binary
(`go build -o invoice ./cmd/invoice`) — the data layout resolves via
`INVOICE_DATA_DIR` or defaults to `./customers`, `./products`,
`./invoices` and `out` next to the definition.

## Installation

Prebuilt binaries for linux/amd64 and linux/arm64 are published on the
[Releases](../../releases) page, or build from source:

```bash
git clone https://github.com/imp1sh/invoice-generator-containerized.git
cd invoice-generator-containerized
go build -o invoice ./cmd/invoice
```

The container image is built automatically on every push to `main` by
[.github/workflows/image.yml](.github/workflows/image.yml) and published
to GHCR — including provenance attestations and SBOMs, verified weekly
by a Trivy scan (see `image.yml`).

### Requirements

- **Linux** (amd64 or arm64). Windows and macOS are not supported.
- The container image ships its own Chromium and fonts. For the binary
  only: Chrome/Chromium optional for the HTML renderer, a TTF font pair
  (e.g. `ttf-liberation`) for the built-in fallback.

## Usage

```
invoice generate <invoice.yaml> [flags] Generate invoice PDF (references resolved)
invoice <invoice.yaml> [flags]         Generate invoice PDF (shorthand)
invoice quote <quote.yaml> [flags]      Generate quote (Angebot) PDF
invoice run-due [flags]                 Generate due recurring invoices
invoice init company [--lang <code>]    Create company config template
invoice init invoice [--lang <code>]    Create invoice definition template
invoice init quote [--lang <code>]      Create quote template
invoice init customer [name]            Create a customer file template
invoice init product [name]             Create a product file template
invoice init paperless                  Create paperless.yaml upload config template
invoice init template                   Extract HTML template for customization
invoice version                         Show version
invoice help                             Show this help
```

Run `invoice help` for the full flag reference including the
`INVOICE_*` environment variables.

## Configuration: the data volume

All data lives in one directory (mounted at `/data` in the container,
`INVOICE_DATA_DIR` or the current directory locally). Every part can be
overridden individually: `INVOICE_COMPANY`, `INVOICE_CUSTOMERS_DIR`,
`INVOICE_PRODUCTS_DIR`, `INVOICE_INVOICES_DIR`, `INVOICE_OUT_DIR`.

Unknown keys are an error everywhere, so a typo or a stray old key
stops the run instead of silently dropping data such as the VAT.
Relative `logo` and `font` paths resolve against the file that sets
them. `*.local.yaml` siblings override their base file key by key —
the mechanism for keeping real bank data out of version control.

### Company config (`company.yaml`)

```yaml
logo: "./logo.png"
language: "en"
color: "#5B9BD5"
currency: "EUR"

company:
  name: "My Company GmbH"
  address: "Sample Street 1"
  zip: "12345"
  city: "Berlin"
  country: "DE"
  email: "info@mycompany.de"
  vat_id: "DE123456789"
  bank:
    name: "Sample Bank"
    iban: "DE89 3704 0044 0532 0130 00"

vat:
  liable: true
  rate: 19.0

payment_terms: "Payable within 14 days of invoice date."
payment_method: "Bank transfer"
```

### Customer files (`customers/<name>.yaml`)

One file per customer; the file name (without extension) is the
reference used in invoice definitions.

```yaml
name: "Client GmbH"
contact: "Jane Doe"            # optional
email: "jane@client.de"
address: "Client Road 42"
zip: "54321"
city: "Munich"
country: "DE"
vat_id: "DE987654321"          # required for reverse charge
```

### Product files (`products/<product>.yaml`)

One file per catalog entry: the reusable part of an invoice position.
The price lives here, so a price change applies to future invoices —
past invoices stay reproducible through their snapshots.

```yaml
description: "Managed Hosting"
details: "Updates, monitoring, backup"  # default sub-line, optional
unit: "month"
price: 89.00
```

### Invoice definitions (`invoices/<name>.yaml`)

A definition references the customer and the products; only the
per-invoice data — quantity, an optional comment and the invoice
header — is written here:

```yaml
customer: acme                      # -> customers/acme.yaml

invoice:
  number: 2026-001                  # required for manual generation
  date: "2026-03-01"
  due_days: 14                      # due_date = date + 14
  status: "SENT"

items:
  - product: hosting                # -> products/hosting.yaml
    quantity: 1
    comment: "January 2026"         # optional sub-line, replaces the
                                    # product's default details
  - product: consulting
    quantity: 2.5
    price: 95.00                    # optional: overrides the product price

notes: "Thank you for your business."
```

Items may also be written inline (`description`, `quantity`, `unit`,
`price` directly) — that is what the resolved snapshots use, and it is
still accepted for one-off positions. Quotes (`invoice quote`) use the
same references with `valid_until` instead of `due_date`.

### Reverse charge

For a B2B supply to a company in another EU country, set in the
definition:

```yaml
vat:
  reverse_charge: true
```

The customer file must then contain its `vat_id`. The invoice charges
no VAT and prints the § 14a UStG note (or the equivalent in the invoice
language; a `notice:` replaces it). `-zugferd` writes VAT category AE.

### E-invoice (ZUGFeRD / Factur-X)

Set `zugferd: true` in the definition — or pass `-zugferd` — to embed
the EN 16931 e-invoice XML (BASIC profile) into the PDF. The flag is
kept in the resolved snapshot, so the e-invoice is part of the
reproducible invoice. Quotes cannot carry an e-invoice.

### Resolved snapshots (reproducibility)

Every generation writes `<PDF name>.yaml` next to the PDF in `out/`:
the complete, fully inlined invoice — company, customer, items, prices,
number, dates, e-invoice flag and, for recurring invoices, the
billing-period provenance. Re-render an invoice exactly as it was
generated, even after customer or product files have changed:

```bash
invoice generate "/data/out/20260301; My Company; Rechnung 2026-001.yaml"
```

The snapshots are also the archive used for automatic numbering and
recurring-invoice idempotency — do not delete them.

## Recurring invoices

Add a `schedule:` block to a definition to make it recurring:

```yaml
customer: acme
invoice:
  due_days: 14
items:
  - product: hosting
schedule:
  every: month        # day | week | month | quarter | year
  on: 1               # day of month (weekday for week, e.g. mon or 3)
  start: "2026-01-01"  # optional: first period to invoice
  end: "2027-12-31"    # optional: last period to invoice
  id: acme-hosting     # optional: stable identity across file renames
```

`invoice run-due` scans the definitions directory and generates every
period that is due — oldest first, dated on the period's scheduled day,
numbered `YYYY-NNN` with the next free number of that year from the
archive:

- `every: month, on: 1` → an invoice on the 1st of every month;
  `on: 31` clamps to the last day of shorter months
- `every: week, on: mon` → every Monday (ISO week periods)
- `every: quarter` → on the 1st of January, April, July, October
- `every: year` → on the month/day of `start` (default 1 January)
- Without `start`, the first run invoices only the current period —
  set `start` to back-fill missed periods after an outage
- A period with a snapshot is never invoiced twice; a manually
  generated invoice of a scheduled definition is marked with its period
- `--dry-run` prints what would be generated without writing anything

`on` must not be set for `every: day` and `every: year` (for the
latter, the date comes from `start`). Do not rename a recurring
definition without setting a stable `id:` — the file name is the default
identity, and a changed identity re-invoices every past period.

### Kubernetes

One daily CronJob covers all recurring invoices
([k8s/cronjob.yaml](k8s/cronjob.yaml)); run one-shot generations with
[k8s/job.yaml](k8s/job.yaml). Both mount the data volume
([k8s/pvc.yaml](k8s/pvc.yaml)) at `/data`, run as non-root with a
read-only root filesystem, and keep Chrome's temporary files on an
`emptyDir` at `/tmp`.

```bash
kubectl apply -f k8s/pvc.yaml
# populate /data (company, customers, products, invoices) once — e.g.:
kubectl run invoice-shell --rm -it --image=ghcr.io/imp1sh/invoice-generator-containerized:latest \
  --overrides='{"spec":{"volumes":[{"name":"data","persistentVolumeClaim":{"claimName":"invoice-data"}}],"containers":[{"name":"invoice","volumeMounts":[{"name":"data","mountPath":"/data"}]}]}}' -- sh
kubectl apply -f k8s/cronjob.yaml
kubectl apply -f k8s/job.yaml      # one-shot: dry-run the due engine
kubectl logs -f job.batch/invoice-generate
```

The container image is rebuilt on every push to `main` and weekly;
`imagePullPolicy: Always` picks up the latest build at the next job.

## Paperless-ngx Upload

Automatically archive every generated PDF in
[Paperless-ngx](https://docs.paperless-ngx.com/): put a `paperless.yaml`
(url, api_key, tags) next to `company.yaml` on the data volume and pass
`-paperless`. The API key can live in a gitignored
`paperless.local.yaml` next to it. A failed upload is a warning — the
PDF is always kept locally.

## Custom Templates

Extract the built-in HTML template and customize it:

```bash
invoice init template
# edit template.html — change colors, fonts, layout
invoice generate -t template.html /data/invoices/invoice.yaml
```

The template uses Go's `html/template` syntax with CSS custom properties
for easy theming. A `template.html` next to the definition is picked up
automatically. The repeating per-page footer is rendered by Chromium's
native print mechanism; add a `{{define "footer"}}...{{end}}` to your
template to customize it.

## Supported Languages

| Code | Language |
|------|----------|
| `de` | Deutsch |
| `en` | English |
| `fr` | Français |
| `es` | Español |
| `it` | Italiano |
| `nl` | Nederlands |
| `pt` | Português |

## Formatting Overrides

Override locale defaults per config file:

```yaml
format:
  decimal_separator: ","
  thousand_separator: "."
  currency_before: false
  currency_space: true
  date: "02.01.2006"
```

## Project Structure

```
cmd/invoice/          CLI entry point: generate, quote, run-due, init
internal/config/      Schema, loading, reference resolution, schedules
internal/locale/      Language labels, number/currency/date formatting
internal/render/      HTML template rendering + headless Chromium → PDF
internal/pdfgen/      Built-in fpdf renderer (Chromium-free fallback)
internal/zugferd/     Factur-X / ZUGFeRD CII XML generation
internal/pdfattach/   Embeds the Factur-X XML into the rendered PDF
internal/paperless/   Paperless-ngx REST API upload
Dockerfile            Alpine + Chromium + the static binary
k8s/                  PVC, daily run-due CronJob, one-shot Job
.github/workflows/    CI, security scans, GHCR image build
```

Each package has its own test suite (`go test ./...`); `cmd/invoice`
carries end-to-end tests that build and exercise the real binary,
including the data-volume and run-due workflows.

## Security & Privacy

This is a local-first, offline-by-default tool — it never phones home,
and the only network request it ever makes is the explicit, opt-in
`-paperless` upload. See [SECURITY.md](SECURITY.md) for the full
policy. In short:

- Generated PDFs/HTML/XML/snapshots (which contain customer and bank
  data) are written with owner-only file permissions.
- Config files are size-limited to guard against malicious/huge input.
- Customer and product references are sanitized against path
  traversal; they resolve only inside the data directory.
- Headless Chromium runs with a timeout, an isolated temp profile, and
  a sandbox that is only relaxed when unavoidable (running as root in a
  container) — the container runs as a non-root user, so the sandbox
  stays on.
- The container image contains no business data; the fork and its
  GHCR images are public, so customers, products and invoices live on
  the mounted volume only.
- Dependencies are continuously scanned via Dependabot, `govulncheck`,
  CodeQL and gitleaks; the published image is scanned weekly by Trivy
  (fails on fixed CRITICAL findings).

## Contributing / CI

Every push and pull request runs: `gofmt`, `go vet`, a `go mod tidy`
and `go mod verify` check, `golangci-lint`, `actionlint` and
`shellcheck`, the full test suite with the race detector on Linux (two
Go releases), a GoReleaser snapshot build, a dependency-freshness
gate, CodeQL, gitleaks and `govulncheck`. Pushes to `main` and weekly
schedule builds build the multi-arch container image and push it to
GHCR with provenance attestations, SBOMs and a Trivy scan. Tagged
releases (`vX.Y.Z`) publish linux binaries via GoReleaser, with
checksums, SBOMs and build provenance attestations.

## License

MIT
