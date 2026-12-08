# invoice-generator

[![CI](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/ci.yml/badge.svg)](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/ci.yml)
[![Security](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/security.yml/badge.svg)](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/security.yml)
[![Image](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/image.yml/badge.svg)](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/image.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

A cloud-native fork of [kiefer-networks/invoice-generator](https://github.com/kiefer-networks/invoice-generator)
that generates professional invoice and quote PDFs from a mounted data
volume: customers and products are referenced, not duplicated, every
invoice is fully reproducible through a resolved snapshot, and
recurring invoices run on a Kubernetes CronJob.

- **Container image**, built automatically on every push to `main`:
  `ghcr.io/imp1sh/invoice-generator-containerized` (linux/amd64 +
  linux/arm64)
- **Reference-based invoices**: `customer: acme` and `product: hosting`
  resolve against the customers and products volumes — the reference
  key is the **file name** of the customer/product file
- **Email delivery**: `mail: true` in an invoice definition emails the
  invoice to the customer when it is issued — via the SMTP relay
  configured in `company.yaml`, with optional carbon copies; recurring
  invoices are emailed by the same daily Kubernetes CronJob
- **Fully reproducible**: every generation writes a resolved snapshot
  YAML next to the PDF — customer, items and prices pinned,
  re-renderable byte-for-byte even after the referenced files change
- **Recurring invoices**: a `schedule:` block plus a single daily
  Kubernetes CronJob (`invoice run-due`); reruns and retries are
  idempotent
- **ZUGFeRD / Factur-X** e-invoice XML embedding (BASIC profile,
  EN 16931) — invoices only
- **Dual renderer**: HTML template + headless Chromium (best quality)
  with a built-in fpdf fallback
- **7 languages**, locale-aware formatting, 20+ currencies,
  **Paperless-ngx** upload
- **No business data in the image or the repo** — the fork and its
  GHCR images are public, so everything customer-related lives on the
  mounted volumes only

The container runs as a non-root user (uid 1000), works with a
read-only root filesystem (only `/tmp` and the output volume are
writable) and ships its own Chromium and fonts. Deployment references:
[container-compose.yaml](container-compose.yaml) for plain container
hosts and [k8s/](k8s/) for Kubernetes.

## Quick Start

```bash
git clone https://github.com/imp1sh/invoice-generator-containerized.git
cd invoice-generator-containerized

# 1. Your sender config: bank details live here, so this file stays on
#    your machine — the data/ directory is gitignored. company.yaml
#    lives in its own directory together with the logo and other
#    sender-side assets.
mkdir -p data/company
cat > data/company/company.yaml <<'EOF'
company:
  name: "My Company GmbH"
  address: "Sample Street 1"
  zip: "12345"
  city: "Berlin"
  country: "DE"
  vat_id: "DE123456789"
  bank:
    name: "Sample Bank"
    iban: "DE89 3704 0044 0532 0130 00"
vat:
  liable: true
  rate: 19.0
payment_terms: "Payable within 14 days of invoice date."
payment_method: "Bank transfer"
EOF

# 2. Scaffold the reference data inside the volumes (customers,
#    products and invoice definitions are separate volumes)
docker compose -f container-compose.yaml run --rm --entrypoint sh invoice -c '
cd /data/customers && invoice init customer acme
cd /data/products  && invoice init product hosting
cat > /data/invoices/2026-03-acme.yaml <<EOF
customer: acme
invoice:
  number: 2026-001
  date: "2026-03-01"
  due_days: 14
items:
  - product: hosting
    quantity: 1
EOF'

# 3. Generate the invoice — Chromium rendering, into the out volume
docker compose -f container-compose.yaml run --rm invoice \
  generate /data/invoices/2026-03-acme.yaml

# 4. Fetch the PDF (and its reproducibility snapshot) from the volume
docker compose -f container-compose.yaml run --rm --entrypoint sh invoice \
  -c 'ls -la /data/out'
docker compose -f container-compose.yaml run --rm --entrypoint sh invoice \
  -c 'cat /data/out/20260301_My_Company_GmbH_Rechnung_2026-001.pdf' > invoice.pdf

# 5. Recurring invoices: add a schedule: block (see below), then either
#    use the Kubernetes CronJob (k8s/) or start the simple daily runner:
docker compose -f container-compose.yaml up -d invoice-daily
docker logs -f invoice-daily
```

Without compose, the same operations work with plain `docker run` —
see [Mounts](#mounts) for the exact mount flags. On Kubernetes, apply
the manifests in [k8s/](k8s/) — the data layout is identical.

## Mounts

The generator works on dedicated mounts — one volume per concern. The
table below is the single source of truth; it applies to
[container-compose.yaml](container-compose.yaml) and to the
[Kubernetes](#kubernetes) manifests alike.

| Mount | Content | Written by | Environment variable |
|---|---|---|---|
| `/data/company` | your sender config: `company.yaml` plus its assets (logo, `paperless.yaml`, `company.local.yaml`, `mail/<language>.tmpl`) | you, once (never by the generator) | `INVOICE_COMPANY` |
| `/data/customers` | one customer YAML per file | you | `INVOICE_CUSTOMERS_DIR` |
| `/data/products` | one product YAML per file | you | `INVOICE_PRODUCTS_DIR` |
| `/data/invoices` | invoice definitions, incl. recurring schedules | you | `INVOICE_INVOICES_DIR` |
| `/data/out` | generated PDFs + resolved snapshots (the archive) | the generator | `INVOICE_OUT_DIR` |
| `/tmp` | Chromium profile, font caches, staging files | the generator (ephemeral) | — |

Notes on the mounts:

- **The company config is its own volume, not a Secret**: it carries
  your bank details and tax IDs, and it must never live in the image
  or the (public) repository — so it travels on the `company` mount
  like the other data. `INVOICE_COMPANY` points at
  `/data/company/company.yaml`; the logo referenced by `logo:`, an
  optional `company.local.yaml` override and `paperless.yaml` live
  next to it on that volume. Keep `company.yaml` owner-only (0600) on
  the volume and let the container run as that same uid.
- **customers, products and invoices are read-only for the generator.**
  It only ever reads them; populate them once (see the Quick Start and
  the populate manifests/commands). Only `/data/out` and `/tmp` are
  writable.
- **Volumes are owned by the container user (uid 1000).** Fresh named
  volumes inherit the ownership from the image's `/data` subdirectories
  and work without any chown step. A volume that already exists from an
  older deployment may need a one-time ownership fix:
  ```bash
  docker compose -f container-compose.yaml run --rm --user 0 --entrypoint sh invoice \
    -c 'chown -R 1000:1000 /data/company /data/customers /data/products /data/invoices /data/out'
  ```
- All six paths can be overridden with the variables above (see also
  `invoice help`); the mounts make a missing volume a loud error
  instead of the generator silently working with wrong data. As a
  convenience for local use there is also `INVOICE_DATA_DIR`: set it
  once and `company.yaml`, `customers/`, `products/`, `invoices/` and
  `out/` resolve below it. That is how the single-volume Kubernetes
  layout in [k8s/single-volume/](k8s/single-volume/) works.
- Mounting everything under one directory works equally well
  (`docker run -v $PWD/data:/data ...`); dedicated mounts just make the
  boundaries between reference data and generated output explicit —
  which is what [k8s/dedicated/](k8s/dedicated/) and
  container-compose.yaml demonstrate.

### Reference keys: how customers and products are referenced

The **primary key of a customer or product is its file name without
extension**. The invoice definition references that key; the generator
resolves it against the mounted volume:

```yaml
customer: acme        # -> /data/customers/acme.yaml
product: hosting      # -> /data/products/hosting.yaml
```

Rules:

- `.yaml` and `.yml` are both accepted (`acme.yml` is found by the key
  `acme`).
- Subdirectory references are allowed: `customer: eu/acme` loads
  `customers/eu/acme.yaml` — useful for grouping, e.g. by region.
- References are sanitized: `..` and absolute paths are rejected — a
  config file cannot pull arbitrary files into an invoice.
- **Renaming a file changes its key.** Definitions that reference the
  old name fail loudly at the next generation ("no customer file found
  for reference ..."), while already generated invoices remain valid:
  their snapshots pin the referenced data.

The same file-name keying applies to the invoice definitions
themselves: a recurring definition is identified by its file name (or
an explicit `schedule.id` — set one before renaming a recurring
definition, or every past period would be re-invoiced).

## The data files

Unknown keys are an error everywhere, so a typo or a stray old key
stops the run instead of silently dropping data such as the VAT.
Relative `logo` and `font` paths resolve against the file that sets
them. Next to every config file, a `<name>.local.yaml` overrides its
keys — the mechanism for keeping real bank data out of version control
(only relevant for files you keep in git; on the volumes the files are
yours already).

### `company.yaml` — sender data

```yaml
logo: "./logo.png"           # PNG/JPG/SVG, relative to this file
language: "en"                # de, en, fr, es, it, nl, pt
color: "#5B9BD5"              # accent color
currency: "EUR"

# Embed the ZUGFeRD/Factur-X e-invoice into every invoice by default;
# a definition opts out with `zugferd: false` (or in with true).
zugferd: true

# Email every invoice by default; a definition opts out with
# `mail: false` or adds carbon copies with `mail: {cc: [...]}`.
mail: true

company:
  name: "My Company GmbH"
  address: "Sample Street 1"
  zip: "12345"
  city: "Berlin"
  country: "DE"
  email: "info@mycompany.de"
  vat_id: "DE123456789"        # USt-IdNr (e-invoice BT-31)
  # tax_number: "12/345/67890" # Steuernummer/Steuer-ID (e-invoice BT-32) —
  #                             # use it when there is no USt-IdNr; e-invoices
  #                             # work with either identifier (EN 16931 BR-CO-26)
  bank:
    name: "Sample Bank"
    iban: "DE89 3704 0044 0532 0130 00"
    bic: "COBADEFFXXX"

vat:
  liable: true                # false = VAT-exempt (e.g. small business)
  rate: 19.0
  # reverse_charge: true      # EU B2B: recipient owes the VAT

payment_terms: "Payable within 14 days of invoice date."
payment_method: "Bank transfer"

# Per-language variants of the free-text sender fields above (and the
# §19 notice): an invoice in that language carries these texts — on the
# PDF, in the mail body and in the e-invoice — without repeating them in
# every definition. Empty fields keep the default above.
language_overrides:
  en:
    payment_terms: "Payable within 14 days of the invoice date."
    payment_method: "Bank transfer"
    notice: "According to § 19 UStG, no VAT is charged."

# Automatic invoice numbers: the first number assigned per year —
# continue a sequence from an earlier system here (2026-001 … 2026-029
# in use → the first automatic 2026 number becomes 2026-030).
numbering:
  first:
    2026: 30

format:                       # optional overrides of the language defaults
  decimal_separator: ","
  thousand_separator: "."
  date: "02.01.2006"
```

### `customers/<name>.yaml` — one file per customer

The file name (without extension) is the reference key used in invoice
definitions.

```yaml
name: "Client GmbH"
contact: "Jane Doe"            # optional contact person
email: "jane@client.de"
address: "Client Road 42"
zip: "54321"
city: "Munich"
country: "DE"
vat_id: "DE987654321"          # required for reverse charge
```

### `products/<product>.yaml` — one file per product

The reusable part of an invoice position: description, unit and unit
price live here, so a price change applies to future invoices — past
invoices stay reproducible through their snapshots.

```yaml
description: "Managed Hosting"
details: "Updates, monitoring, backup"   # default sub-line, optional
unit: "month"                             # e.g. hours, flat, month
price: 89.00
```

### `invoices/<name>.yaml` — invoice definitions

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
    price: 95.00                   # optional: overrides the product price

notes: "Thank you for your business."
```

Items may also be written inline (`description`, `quantity`, `unit`,
`price` directly) — that is what the resolved snapshots use, and it is
still accepted for one-off positions. Quotes (`invoice quote`) use the
same references with `valid_until` instead of `due_date`.

To embed the EN 16931 e-invoice (ZUGFeRD/Factur-X, BASIC profile) into
the PDF, set `zugferd: true` once in `company.yaml` — the default for
every invoice — or per definition; a definition opts out with
`zugferd: false`, and `-zugferd` forces it on. The effective value is
written to the resolved snapshot explicitly (including a `false`), so
the e-invoice mode is part of the reproducible invoice and a later
company default never sneaks into a re-render. The e-invoice needs a
seller tax identifier — either `company.vat_id` (USt-IdNr, BT-31) or
`company.tax_number` (Steuernummer/Steuer-ID, BT-32); a small business
without a USt-IdNr
(§19 UStG) invoices with its Steuernummer.

### Email delivery — the invoice is mailed when it is issued

Delivery is a layered setting. **The default is off** unless
`company.yaml` sets one: `mail: true` there emails every invoice, and a
definition overrides it per invoice — `mail: false` opts out,
`mail: {cc: [...]}` adds carbon copies on top. With no setting at all
the invoice is not emailed — only the PDF and its snapshot are written
to the out volume. Delivery happens when the invoice is **issued** — by
`generate` and by `run-due`. **Re-rendering a snapshot never delivers**
(it is reproduction, not issuance); redelivery is the explicit
`invoice send` verb. The effective value is recorded in the resolved
snapshot (an explicit `mail: false` included), so the record shows how
each invoice was issued. Carbon copies to further receivers are part of
the request:

```yaml
customer: acme
invoice: {number: 2026-001, date: "2026-03-01"}
items:
  - product: hosting
mail: true                  # → email to customers/acme.yaml's email:
# mail:                      # … or, with additional receivers:
#   cc: [billing@client.de, "Accounting <accounting@client.de>"]
```

The relay lives once in `company.yaml` — it belongs to the sender, and
its password must not end up in the invoice definitions or their
snapshots:

```yaml
smtp:
  host: mail.example.com
  port: 587                  # default 587
  encryption: starttls       # starttls (default) | tls (implicit, port 465) | none
  username: rechnung@mycompany.de
  # password: left empty when the credential comes from the
  # environment — see "The relay password from a Secret" below.
  from: "My Company GmbH <rechnung@mycompany.de>"   # default: company.email
  bcc: [archive@mycompany.de]                       # optional audit copy
```

#### The relay password from a Secret

The relay credential never has to live in any file: the environment
variable `INVOICE_SMTP_PASSWORD` overrides `smtp.password` from
`company.yaml` and wins over every config layer. On Kubernetes, feed
it from a Secret via `secretKeyRef`:

```bash
# once per cluster/relay
kubectl create secret generic invoice-smtp \
  --from-literal=password='app-password'
```

The manifests in [k8s/dedicated/](k8s/dedicated/) already wire it:

```yaml
env:
  - name: INVOICE_SMTP_PASSWORD
    valueFrom:
      secretKeyRef:
        name: invoice-smtp
        key: password
        optional: true   # without the Secret: smtp.password from company.yaml
```

Rotate the credential by patching the Secret — no file on any volume
changes: `kubectl patch secret invoice-smtp -p '{"stringData":{"password":"new"}}'`.
Leave `smtp.password` out of `company.yaml` entirely when using the
Secret; the manifests declare the variable `optional`, so a deployment
without the Secret simply falls back to the password in
`company.yaml`.

On plain container hosts, the [container-compose.yaml](container-compose.yaml)
passes `INVOICE_SMTP_PASSWORD` from the host environment through:
`export INVOICE_SMTP_PASSWORD='app-password'` (or put it in an
untracked `.env` file next to the compose file).

Prefer a file over an environment variable? Mount a Secret as the
`company.local.yaml` override on the company volume — it layers on top
of `company.yaml` per key, so it may contain nothing but the
credential:

```yaml
# the Secret's company.local.yaml — mounted at
# /data/company/company.local.yaml in the generator pods
smtp:
  password: "app-password"
```

The message follows the invoice's own language — subject and
attachment name are the localized document title plus the number
("Rechnung 2026-001"), and the body comes from the per-language
template (see below) or the built-in localized body with number, date,
due date, total and payment terms. The delivery mode travels in the
resolved snapshot (`mail: true`/`false`), so the record shows how each
invoice was issued — the snapshot never carries the relay or its
password. Delivery itself is issuance-only: re-rendering a snapshot
never sends; use `invoice send` to redeliver an issued invoice.

Delivery semantics:

- The invoice is emailed when it is issued: `generate`, `quote`,
  `run-due` — a failed delivery fails the run, so a Kubernetes CronJob
  reports it. The generated invoice and its snapshot are kept either
  way; never destroy issued invoices.
- `-mail` forces delivery for a manual run or a whole `run-due`
  invocation; `--dry-run` previews which invoices would be sent.
- Everything needed must be in place before an invoice is generated:
  a marked invoice without a configured relay, or a customer without an
  `email:` in its file, fails before anything is written.
- Resend a generated invoice without regenerating it:

  ```bash
  docker compose -f container-compose.yaml run --rm invoice \
    send /data/out/20260301_My_Company_GmbH_Rechnung_2026-001.yaml
  ```

  `invoice send` takes the snapshot (or the PDF — the matching pair is
  found automatically), reuses the exact PDF from the out volume and
  delivers it with the recipients from the snapshot.

#### Per-language mail templates

The company config's `language:` is the default for every invoice; a
definition switches a single invoice — and with it the PDF *and* the
mail — with one key:

```yaml
# company.yaml
language: "de"

# invoices/acme-2026-03.yaml
language: "en"     # this invoice (and its mail) in English
```

Put one template per language on the company volume:

```
/data/company/mail/de.tmpl
/data/company/mail/en.tmpl
/data/company/mail/fr.tmpl   # de, en, fr, es, it, nl, pt
```

The template matching the invoice's effective language is used; without
a matching file the built-in localized body is the fallback, so adding
templates is incremental. A template that exists but cannot be parsed
or executed fails the delivery (the invoice is kept).

Templates use Go's text/template syntax — placeholders and, at most, a
condition. All values are pre-formatted in the invoice language:

| Field | Content |
|---|---|
| `.Language` | effective language (`de`, `en`, …) |
| `.Title` | localized document title ("Rechnung", "Invoice", …) |
| `.InvoiceNumber` | the invoice number |
| `.InvoiceDate` | formatted date |
| `.DueDate` | formatted due/valid-until date; empty when the document has none |
| `.Total` | formatted gross total |
| `.PaymentTerms` | from the company config (or the language override) |
| `.PaymentMethod` | from the company config (or the language override) |
| `.Notes` | from the definition |
| `.CompanyName`, `.CompanyAddress`, `.CompanyEmail`, `.CompanyPhone`, `.CompanyWebsite` | sender |
| `.CustomerName`, `.CustomerContact`, `.CustomerEmail` | recipient |

Example `mail/de.tmpl`:

```
{{ if .CustomerContact }}Hallo {{ .CustomerContact }},{{ else }}Sehr geehrte Damen und Herren,{{ end }}

anbei die Rechnung {{ .InvoiceNumber }} über {{ .Total }}.
{{ if .DueDate }}Fällig am {{ .DueDate }}.{{ end }}

{{ .PaymentTerms }}

Mit freundlichen Grüßen
{{ .CompanyName }}
```

Example `mail/en.tmpl`:

```
{{ if .CustomerContact }}Dear {{ .CustomerContact }},{{ else }}Dear Sir or Madam,{{ end }}

Please find attached our invoice {{ .InvoiceNumber }} for a total of {{ .Total }}.
{{ if .DueDate }}Please pay the invoice amount by {{ .DueDate }}.{{ end }}

{{ .PaymentTerms }}

Kind regards
{{ .CompanyName }}
```

Both examples branch on `.CustomerContact`: without a contact person the
greeting falls back to a general salutation instead of rendering a
bare "Dear,". The payment texts follow the invoice language through the
`language_overrides` block in company.yaml (see the company.yaml
schema): the German defaults stay on top, the English texts live under
`language_overrides.en`, and an `language: en` definition carries them
on the PDF, in the mail and in the e-invoice.

### Resolved snapshots — reproducibility

Every generation writes `<PDF name>.yaml` next to the PDF in the out
volume: the complete, fully inlined invoice — company, customer, items,
prices, number, dates, e-invoice flag and, for recurring invoices, the
billing-period provenance. Re-render an invoice exactly as it was
generated, even after customer or product files have changed:

```bash
docker compose -f container-compose.yaml run --rm invoice \
  generate /data/out/20260301_My_Company_GmbH_Rechnung_2026-001.yaml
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

`invoice run-due` scans the invoices volume and generates every period
that is due — oldest first, dated on the period's scheduled day,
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
- `--dry-run` prints what would be generated (and emailed) without
  writing anything
- Definitions with `mail: true` are emailed on issue; a failed delivery
  fails the run while keeping the invoice — redeliver with
  `invoice send <snapshot>` (see [Email delivery](#email-delivery--the-invoice-is-mailed-when-it-is-issued))

`on` must not be set for `every: day` and `every: year` (for the
latter, the date comes from `start`). Do not rename a recurring
definition without setting a stable `id:` — the file name is the
default identity, and a changed identity re-invoices every past period.

## Invoice numbers

Numbers follow `YYYY-NNN` — one sequence per calendar year. The only
ledger is the `out` volume: every generation writes a resolved snapshot
YAML next to its PDF, and the archive scan reads every `*.yaml`/`*.yml`
there to extract the invoice numbers (files that are not valid YAML or
carry no number are skipped — a stray file does no harm).

- **Who assigns numbers.** `run-due` assigns automatically: the next
  number is the highest `NNN` of the invoice period's year in the
  archive plus one — a fresh year starts at `001`, and a back-filled
  period numbers itself in *its* year's sequence, not the current
  year's. Within one run, every generated invoice is added to the
  archive before the next one is numbered, so multiple invoices in one
  run get distinct, incrementing numbers (oldest period first).
- **A definition with a `schedule:` never carries "the" number.** It
  describes a *series* — one invoice per period — so `run-due` assigns
  every period its own number from the archive and overwrites whatever
  `invoice.number` the file contains. A number in a scheduled
  definition matters only for a manual `generate`: it pins that number
  to the current period (the snapshot marks the period, so run-due
  leaves it alone afterwards). For a single invoice whose number you
  control, use a definition **without** a schedule — manual generation
  then always produces exactly that number.
- **Continuing an earlier system.** `numbering.first` in company.yaml
  sets the first automatically assigned number per year:

  ```yaml
  numbering:
    first:
      2026: 30      # the earlier system used 2026-001 … 2026-029
  ```

  The first automatic 2026 invoice becomes `2026-030`, then 031, …;
  years without an entry start at 001. Numbers already above the floor
  in the archive win (the floor never lowers a sequence), and a manual
  `YYYY-NNN` number below the floor is rejected — except when
  re-rendering an issued snapshot, which stays reproducible regardless
  of later policy changes.
- **Manual `generate` never checks.** The definition carries
  `invoice.number` and nothing verifies it against the archive —
  distinctness on manually generated invoices is your responsibility.
  Numbers in a different format are ignored for auto-numbering but
  stay in the archive for provenance.
- **Influencing the sequence.** The next number is derived from the
  archive at generation time, so every manual generation influences it:
  generating `2026-010` makes the next automatic number `2026-011` (a
  way to reserve numbers). Deleting the highest snapshot frees its
  number for reuse; gaps in between stay gaps — fortlaufend means
  distinct, not gapless. A manually generated invoice of a scheduled
  definition is marked with its period, so run-due never re-invoices
  that period: pre-generating a period with a chosen number pins it.
- **Never number concurrently.** `run-due` and a manual `generate`
  running at the same time both derive numbers from the same archive
  state and can produce duplicates — never run them simultaneously.

### Running the due engine

```bash
# plain container host: the simple 24h runner from the compose file
docker compose -f container-compose.yaml up -d invoice-daily
docker compose -f container-compose.yaml run --rm invoice run-due --dry-run
docker compose -f container-compose.yaml run --rm invoice run-due

# or a host crontab entry with a fixed time
#   0 6 * * * docker compose -f /path/to/container-compose.yaml run --rm invoice run-due
```

On Kubernetes, one daily CronJob covers all recurring invoices — see
below.

## Kubernetes

Two manifest sets in [k8s/](k8s/) share the data layout described in
[Mounts](#mounts):

- **[k8s/dedicated/](k8s/dedicated/)** — one volume per category
  (company, customers, products, invoices, out); the input volumes are
  mounted read-only, only `out` is writable. Recommended layout.
- **[k8s/single-volume/](k8s/single-volume/)** — one PVC at `/data`.
  Simpler; the whole data directory is writable by the generator.

```bash
# the five data volumes and the populate helper
kubectl apply -f k8s/dedicated/volumes.yaml
kubectl apply -f k8s/dedicated/populate.yaml
POD=$(kubectl get pod -l job-name=invoice-populate -o jsonpath='{.items[0].metadata.name}')
kubectl cp company.yaml "$POD:/data/company/company.yaml"  # your sender config
kubectl cp customers "$POD:/data/"                        # your customers/ directory
kubectl cp products  "$POD:/data/"
kubectl cp invoices "$POD:/data/"
kubectl exec -it "$POD" -- ls -R /data                    # verify
kubectl delete job invoice-populate

# the daily CronJob, plus one-shot generation when needed
kubectl apply -f k8s/dedicated/cronjob.yaml
kubectl apply -f k8s/dedicated/job.yaml      # runs `run-due --dry-run`
kubectl logs -f job.batch/invoice-generate
```

All manifests run as non-root (uid 1000, `fsGroup: 1000`), with a
read-only root filesystem, `emptyDir` at `/tmp`, dropped capabilities
and the default seccomp profile; `imagePullPolicy: Always` picks up
the latest build at the next job.

## Container operations reference

The image is rebuilt on every push to `main` and weekly
([.github/workflows/image.yml](.github/workflows/image.yml)) and
published to GHCR with provenance attestations, SBOMs and a Trivy gate
(fails on fixed CRITICAL findings).

```bash
docker pull ghcr.io/imp1sh/invoice-generator-containerized:latest
```

Available tags: `latest`, `sha-<commit>`, semver tags (`1.2.3`,
`1.2`) for tagged releases, and `weekly-*` for the scheduled security
rebuilds. All commands below assume the dedicated mounts from
[Mounts](#mounts); with `docker run` instead of compose:

```bash
docker run --rm \
  --read-only --tmpfs /tmp \
  -v invoice-out:/data/out \
  -v "$PWD/data/company:/data/company:ro" \
  -v "$PWD/data/customers:/data/customers:ro" \
  -v "$PWD/data/products:/data/products:ro" \
  -v "$PWD/data/invoices:/data/invoices:ro" \
  -e INVOICE_COMPANY=/data/company/company.yaml \
  ghcr.io/imp1sh/invoice-generator-containerized:latest \
  generate /data/invoices/2026-03-acme.yaml
```

The most useful commands inside the container:

| Command | Purpose |
|---|---|
| `generate <definition.yaml>` | render one invoice (references resolved) |
| `generate /data/out/<snapshot>.yaml` | re-render an invoice from its snapshot |
| `quote <quote.yaml>` | render a quote (Angebot) |
| `run-due [--dry-run]` | generate/preview due recurring invoices (emailed per `mail: true`) |
| `send <snapshot.yaml \| invoice.pdf>` | (re)send a generated invoice by email |
| `init customer [name]` / `init product [name]` | scaffold files (run inside the target volume, e.g. `cd /data/customers && invoice init customer acme`) |
| `init invoice` / `init quote` | scaffold a definition (references the acme/hosting sample files) |
| `init template` | extract the HTML template for customization |
| `version`, `help` | image version (`sha-<commit>`), full help |

## Custom templates

Extract the built-in HTML template and customize it:

```bash
docker compose -f container-compose.yaml run --rm --entrypoint sh invoice -c \
  'cd /tmp && invoice init template' | head   # inspect...
```

A `template.html` next to the definition is picked up automatically;
pass `-t <path>` to use one from anywhere on the volumes. The template
uses Go's `html/template` syntax with CSS custom properties for easy
theming; the repeating per-page footer is rendered by Chromium's native
print mechanism and can be customized with a
`{{define "footer"}}...{{end}}` block.

## Paperless-ngx upload

Automatically archive every generated PDF in
[Paperless-ngx](https://docs.paperless-ngx.com/): put a `paperless.yaml`
(url, api_key, tags) next to `company.yaml` and pass `-paperless`. The
API key can live in a `paperless.local.yaml` next to it. A failed
upload is a warning — the PDF is always kept locally.

## Supported languages and currencies

`de`, `en`, `fr`, `es`, `it`, `nl`, `pt`; EUR, USD, GBP, CHF, JPY, SEK,
NOK, DKK, PLN, CZK, HUF, TRY, INR, BRL, AUD, CAD, NZD, MXN, ZAR, KRW,
THB and more. The `language:` field sets the decimal/thousand
separators, currency position and date format; override individually
under `format:`.

## Project structure

```
cmd/invoice/            CLI: generate, quote, run-due, send, init
internal/config/        schema, loading, reference resolution, schedules
internal/locale/        language labels, number/currency/date formatting
internal/render/        HTML template + headless Chromium → PDF
internal/pdfgen/        built-in fpdf renderer (fallback)
internal/zugferd/       Factur-X / ZUGFeRD CII XML generation
internal/pdfattach/     embeds the Factur-X XML into the PDF
internal/mail/           SMTP delivery of issued invoices
internal/paperless/     Paperless-ngx REST API upload
Dockerfile              Alpine + Chromium + the static binary
container-compose.yaml  reference deployment for plain container hosts
k8s/                    PVCs, CronJob, Jobs, populate helper
```

Each Go package has its own test suite (`go test ./...`); `cmd/invoice`
carries end-to-end tests that build and exercise the real binary,
including the mount layouts, reference keys and the run-due workflow.

## Security & privacy

Local-first and offline-by-default: the tool never phones home; the
only traffic it ever generates is the explicit, opt-in `-paperless`
upload and the email delivery of invoices you marked `mail: true` —
both to servers you configure yourself. See [SECURITY.md](SECURITY.md)
for the full policy. In short:

- Generated files that contain personal or financial data (PDFs, HTML,
  ZUGFeRD XML, snapshots) are written with owner-only permissions
  (`0600`).
- Customer and product references are sanitized against path traversal;
  they resolve only inside the mounted volumes.
- The container runs as the non-root user `invoice` (uid 1000) with a
  read-only root filesystem; headless Chromium keeps its sandbox.
- The image contains no business data; the repository and the GHCR
  images are public, so customers, products and invoice definitions
  live only on the mounted volumes, and the company config (bank
  details) lives on the company volume — never in the image, the repo
  or a manifest.
- Dependencies are scanned continuously via Dependabot, `govulncheck`,
  CodeQL and gitleaks; the published image is scanned weekly by Trivy.

## Contributing / CI

Every push and pull request runs: `gofmt`, `go vet`, `go mod tidy`/`verify`
checks, `golangci-lint`, `actionlint` + `shellcheck`, the full test suite
with the race detector (two Go releases), a GoReleaser snapshot build, a
dependency-freshness gate, CodeQL, gitleaks and `govulncheck`. Pushes to
`main` and the weekly schedule build the multi-arch container image and
push it to GHCR (provenance, SBOMs, Trivy gate).

## License

MIT
