# invoice-generator

[![CI](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/ci.yml/badge.svg)](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/ci.yml)
[![Security](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/security.yml/badge.svg)](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/security.yml)
[![Image](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/image.yml/badge.svg)](https://github.com/imp1sh/invoice-generator-containerized/actions/workflows/image.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

A cloud-native fork of [kiefer-networks/invoice-generator](https://github.com/kiefer-networks/invoice-generator)
that issues invoices and offers as PDFs from a mounted data volume:
customers and products are referenced, not duplicated, every number is
assigned by the tool and recorded in an append-only ledger, and
recurring invoices run on a Kubernetes CronJob.

> [!NOTE]
> This fork is developed by vibe coding: its code is written with an AI
> coding assistant, directed by the maintainer.

- **Container image**, published automatically once CI passes for a
  push to `main`: `ghcr.io/imp1sh/invoice-generator-containerized`
  (linux/amd64 + linux/arm64)
- **Reference-based definitions**: `customer: acme` and `product: hosting`
  resolve against the customers and products volumes — the reference
  key is the **file name** of the customer/product file
- **Numbers and a ledger**: `inv-2026-031`, `off-2026-001` — one
  sequence per document kind and year, assigned when a document is
  issued and recorded in `out/lists/` with the hashes of the issued
  files. A number is never issued twice and never reused.
- **Explicit issuing**: nothing is issued for the first time unless it
  is named with `invoice issue` (one definition, or `--pending` for every
  definition that was never issued); `invoice preview` shows the result first
- **Offers that become invoices**: an offer has its own sequence and
  never an e-invoice; removing `kind: offer` issues the invoice for it,
  at the offered prices
- **Email delivery**: `mail: true` mails a document once, when it is
  issued, via the SMTP relay configured in `company.yaml`; a failed
  delivery is retried by the daily run until it succeeds
- **Recurring invoices**: a `schedule:` block, approved once with
  `invoice issue`; the daily `invoice run` bills every due period
- **Dates of service per item** (time of supply), on the PDF and in the
  e-invoice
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
cat > /data/invoices/acme-hosting.yaml <<EOF
customer: acme
invoice:
  due_days: 14
items:
  - product: hosting
    quantity: 1
EOF'

# 3. Check it, then issue it — the tool assigns the number and the date
docker compose -f container-compose.yaml run --rm invoice preview acme-hosting
docker compose -f container-compose.yaml run --rm invoice issue acme-hosting

# 4. List the ledger and fetch the PDF from the volume
docker compose -f container-compose.yaml run --rm invoice ledger
docker compose -f container-compose.yaml run --rm --entrypoint sh invoice \
  -c 'cat /data/out/*_Rechnung_inv-2026-001.pdf' > invoice.pdf

# 5. Recurring invoices: add a schedule: block (see below), approve it
#    once with invoice issue, then let invoice run bill it daily — the
#    Kubernetes CronJob (k8s/) or the simple daily runner:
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
| `/data/out` | issued PDFs, snapshots and the ledger (`lists/`) | the generator | `INVOICE_OUT_DIR` |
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
- **The out volume is your invoicing record.** It holds the ledger
  (`lists/`) next to the PDFs: back it up, and never edit or delete
  files in it. On NFS, mount it `hard` and without local locking (the
  default `local_lock=none`): the ledger lock must be held by the
  server. The tool refuses NFS mounts with local locking and warns
  about `soft` mounts, whose timeouts can silently lose writes.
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

The same file-name keying applies to the definitions themselves: a
definition's identity in the ledger is its file name, or `id:` when it
is set. Set `id:` before renaming a definition that was already issued;
a renamed copy with the same content is refused unless
`--allow-same-content` is given.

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
# a definition opts out with `zugferd: false` (or in with true). It needs
# both countries and a seller tax id: see "What an e-invoice needs".
zugferd: true

# Email every invoice by default; a definition opts out with
# `mail: false` or adds carbon copies with `mail: {cc: [...]}`.
mail: true

company:
  name: "My Company GmbH"
  address: "Sample Street 1"
  zip: "12345"
  city: "Berlin"
  country: "DE"                # required for an e-invoice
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

# Every invoice in EUR carries an EPC QR code (GiroCode) built from
# company.bank: a banking app scans it and fills in the transfer. Opt out
# here for all invoices, or in a definition for one.
# epc_qr: false

# Printed on offers where invoices print the payment terms and method.
offer_terms: "To accept this offer, simply reply to this email."

# Per-language variants of the free-text sender fields above (and the
# §19 notice): a document in that language carries these texts — on the
# PDF, in the mail body and in the e-invoice — without repeating them in
# every definition. Empty fields keep the default above. The key is the
# language code: a document in `en_US`, `EN` or `en-GB` finds `en` too.
language_overrides:
  en:
    payment_terms: "Payable within 14 days of the invoice date."
    payment_method: "Bank transfer"
    notice: "According to § 19 UStG, no VAT is charged."
    offer_terms: "To accept this offer, simply reply to this email."

# Numbers: <prefix>-<year>-<seq>, one sequence per document kind.
# first: continues a sequence from an earlier system (2026-001 …
# 2026-029 in use → the first 2026 invoice becomes inv-2026-030).
numbering:
  invoice:
    prefix: inv                 # default
    first:
      2026: 30
  offer:
    prefix: off                 # default

format:                       # optional overrides of the language defaults
  decimal_separator: ","
  thousand_separator: "."
  date: "02.01.2006"
  # currency_symbol: "EUR"    # replaces the symbol of the invoice's currency
  # currency_before: false    # the symbol before (true) or after the amount
  # currency_space: true      # a space between the amount and the symbol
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
country: "DE"                 # required for an e-invoice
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

### `invoices/<name>.yaml` — definitions

A definition describes one document. It references the customer and
the products; the number and the date are assigned when the document
is issued, so a definition never carries them:

```yaml
customer: acme                      # -> customers/acme.yaml
# kind: offer                       # an offer instead of an invoice
# id: acme-relaunch                 # identity in the ledger (default: the file name)

invoice:
  due_days: 14                      # due date = issue date + 14
  # valid_days: 30                  # offers: valid until issue date + 30

items:
  - product: hosting                # -> products/hosting.yaml
    quantity: 1
    comment: "Updates included"     # optional sub-line, replaces the product's details
    date: "2026-11"                 # date of service: a day or a month
  - product: consulting
    quantity: 2.5
    price: 95.00                    # optional: overrides the product price (0 = free)
    from: "2026-11-16"              # date of service as a range
    to: "2026-11-20"

notes: "Thank you for your business."
```

Items may also be written inline (`description`, `quantity`, `unit`,
`price` directly) — that is what the snapshots use, and it is still
accepted for one-off positions.

**Dates of service.** An invoice states when each service was provided
(§ 14 Abs. 4 Satz 1 Nr. 6 UStG): `date:` for a day or a calendar month
(`2026-11`, which § 31 Abs. 4 UStDV accepts), or `from:`/`to:` for a
range. The PDF prints it under the item; the e-invoice carries it per
line (BG-26) and, when every item is dated, as the invoice period
(BG-14). Items without a date are dated with the invoice date: the PDF
says "Leistungsdatum entspricht Rechnungsdatum." and the e-invoice gives
the issue date as the delivery date (BT-72). Recurring invoices date
their items with the billing period.

**Offers.** `kind: offer` issues an offer (Angebot) from its own number
sequence (`off-…`). An offer never carries an e-invoice — the company's
`zugferd: true` does not apply, and `zugferd: true` in an offer
definition is an error — and it prints `offer_terms` instead of the
payment terms. Issuing a changed offer again creates a revision with a
new number. When the offer is accepted, remove `kind: offer`, adjust
what was actually delivered, check it with `invoice preview` and issue
it: that issues the invoice for the offer. Product items keep the
offered unit price unless the definition sets `price:`, the invoice
names the offer ("Gemäß Angebot off-2026-001 vom 01.12.2026.", also in
the e-invoice as BT-22), and `preview` and `issue` list every difference
to the offer. An invoiced definition cannot become an offer again.

To embed the EN 16931 e-invoice (ZUGFeRD/Factur-X, BASIC profile) into
the PDF, set `zugferd: true` once in `company.yaml` — the default for
every invoice — or per definition; a definition opts out with
`zugferd: false`. The effective value is written to the snapshot
explicitly (including a `false`).

#### What an e-invoice needs

The standard asks for data that a plain PDF can do without. Whatever is
missing is an error that names the rule — no value is ever guessed — and
`invoice preview <definition>` runs the same rules without claiming a
number:

| Data | Rule | Checked |
|---|---|---|
| `company.country`, the seller's country (`DE`) | BR-9 | before a number is claimed |
| `country` in the customer file, or in the inline `customer:` block | BR-11 | before a number is claimed |
| `company.vat_id` (USt-IdNr) or `company.tax_number` (Steuernummer/Steuer-ID); a small business without a USt-IdNr (§19 UStG) invoices with its Steuernummer | BR-CO-26 | while rendering |
| `invoice.due_days` or `due_date`, or `payment_terms`, when an amount is due | BR-CO-25 | while rendering |
| `vat.rate` above 0 when `vat.liable` is true (`vat.liable: false` for VAT-exempt invoices) | BR-S-05 | before a number is claimed, for every document |
| `customer.vat_id` when `vat.reverse_charge` is true | BR-AE-02, § 14a UStG | before a number is claimed, for every document |
| no negative item price: a credit line takes a negative quantity | BR-27 | while rendering |

A rule that is checked while rendering leaves the number claimed: the
command says so, and the next `invoice run` or `invoice issue` resumes
the same number once the data is fixed. The two country rules are the
ones an existing data volume is most likely to trip over (the PDF prints
a country only when there is one, so a domestic customer file may have
none): the error reads `customer.country is required for an e-invoice`, and
`grep -L '^country:' customers/*.yaml` in the data directory lists the
customer files without one. Without an e-invoice (`zugferd: false`) the
countries stay optional: the PDF shows none.

#### Payment QR code (EPC / GiroCode)

Every invoice carries an EPC QR code, the "GiroCode": the customer scans
it with a banking app, which fills in the transfer — your IBAN and BIC,
the account holder, the invoice's total in EUR and "Rechnung
inv-2026-001" as the reference — instead of typing them. It is vector
graphics, 30 mm square, at the left of the totals it pays, in both
renderers. That space was empty, so the code hardly lengthens the
invoice: with VAT the totals box is nearly as tall. A preview carries
it too, so you can scan it with your phone to check; its reference
reads "Rechnung VORSCHAU", so do not forward previews.

It is built from `company.bank` — `iban`, `bic` (optional) and
`account_holder`, which falls back to `company.name` — and needs no
other setup. It is left out where it could not be valid or sensible:

- offers, which are not paid;
- invoices in any currency but EUR (the code can only start SEPA
  transfers), invoices with nothing to pay, and invoices with
  `status: PAID`;
- invoices whose bank data cannot make one. That is the case worth
  hearing about, so the command says it: `Note: acme.yaml: no EPC QR
  code: company.bank.iban is not set`. The same goes for an IBAN whose
  check digits do not match and for a malformed BIC. The other cases
  are silent.

`epc_qr: false` opts out: in `company.yaml` for every invoice, in a
definition for one (a customer who pays by direct debit, say), and
`epc_qr: true` in a definition turns it back on after the company file
said `false`.

### Email delivery — mailed once, when it is issued

Delivery is a layered setting. **The default is off** unless
`company.yaml` sets one: `mail: true` there emails every document, and a
definition overrides it — `mail: false` opts out, `mail: {cc: [...]}`
adds carbon copies on top. A document is mailed **once**, when it is
issued (`invoice issue`, or `invoice run` for recurring invoices), and
the ledger records the delivery with its Message-ID and recipients.
The effective request is part of the snapshot and of the ledger
(`deliver:`), so a later company default never changes how an issued
document is delivered.

```yaml
customer: acme
items:
  - product: hosting
mail: true                  # → email to customers/acme.yaml's email:
# mail:                      # … or, with additional receivers:
#   cc: [billing@client.de, "Accounting <accounting@client.de>"]
```

The relay lives once in `company.yaml` — it belongs to the sender, and
its password must not end up in the definitions or their snapshots:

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

With `starttls` the relay must offer STARTTLS — the tool refuses to
send a document unencrypted. Every SMTP session has a 30-second connect
and a 2-minute session timeout, and the client greets the relay with
the sender's domain.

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

The message follows the document's own language — subject and
attachment name are the localized document title plus the number
("Rechnung inv-2026-001"), and the body comes from the per-language
template (see below) or the built-in localized body with number, date,
due date, total and terms. The snapshot never carries the relay or its
password.

Delivery semantics:

- Everything a delivery needs is checked before a number is claimed:
  the relay, the customer's `email:`, and every address (customer, cc,
  bcc) is parsed.
- A failed delivery leaves the document issued: `invoice issue` exits
  with "issued but not delivered", and every `invoice run` retries the
  delivery until it succeeds.
- Send an issued document again — the exact PDF after a hash check, to
  the recipients from its snapshot; it is recorded as
  `.resent-<time>`:

  ```bash
  docker compose -f container-compose.yaml run --rm invoice send inv-2026-001
  ```

- Record a delivery made another way (handed over, uploaded to a
  portal), which also stops the retries:
  `invoice send inv-2026-001 --record-only --note "handed over"`.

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

Offers use their own templates, `mail/offer/<language>.tmpl` — never an
invoice template, which may well ask for payment. The template matching
the document's effective language is used; without a matching file the
built-in localized body is the fallback, so adding templates is
incremental. A language written with a region (`en_US`, `en-GB`) or in
capitals (`EN`) uses a template of exactly that name if there is one
(`mail/en_US.tmpl`) and `mail/en.tmpl` otherwise. A template that exists but cannot be parsed or executed
fails the delivery (the document stays issued and the next run retries).

Templates use Go's text/template syntax — placeholders and, at most, a
condition. All values are pre-formatted in the document's language:

| Field | Content |
|---|---|
| `.Language` | effective language (`de`, `en`, …) |
| `.Title` | localized document title ("Rechnung", "Angebot", …) |
| `.InvoiceNumber` | the document number |
| `.InvoiceDate` | formatted issue date |
| `.DueDate` | formatted due/valid-until date; empty when the document has none |
| `.Total` | formatted gross total |
| `.PaymentTerms`, `.PaymentMethod` | invoices: from the company config (or the language override) |
| `.OfferTerms` | offers: `offer_terms` (or the language override) |
| `.Notes` | from the definition (on an invoice for an offer, it starts with the offer reference) |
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

### Snapshots

Every issued document gets `<PDF name>.yaml` next to its PDF: the
complete, fully inlined document — company, customer, items, prices,
number, dates, e-invoice flag, delivery request and, for recurring
invoices, the billing period. The issued PDF is the document; the
snapshot records what it was generated from and supplies the
recipients when it is sent again. The ledger records the hashes of
both. Snapshots are never rendered again: an issued document never
changes, and a wrong invoice is corrected with a new document.

## Recurring invoices

A `schedule:` block makes a definition recurring:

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
  # arrears: true      # bill the period before (1 December → November)
```

**Approve it once.** `invoice issue <definition>` copies the definition
into the ledger (`out/lists/recurring/`) and bills every period that is
due. From then on, the daily `invoice run` bills each due period from
that approved copy — not from the live file. After editing the file,
run `invoice issue` again to approve the change (the output shows the
diff); until then every run reports "unapproved changes" and keeps
billing the approved version, so a half-finished edit is never billed.
To stop billing, set `end:` and approve. A definition that was never
approved is not billed; the run lists it as "Not issued yet".

- `every: month, on: 1` → due on the 1st of every month; `on: 31`
  clamps to the last day of shorter months
- `every: week, on: mon` → every Monday (ISO week periods)
- `every: quarter` → on the 1st of January, April, July, October
- `every: year` → on the month/day of `start` (default 1 January); the
  period runs from that day for one year
- Without `start`, billing begins with the period in which the
  definition was first approved; a `start` in the future bills nothing
  before it
- Every invoice is dated on the day it is issued; a period missed
  during an outage is billed by the next run, dated that day
- Items without their own date get the billing period as their date of
  service (with `arrears: true` the period before)
- Definitions with `mail: true` are mailed once per invoice; a failed
  delivery is retried by every run

`on` must not be set for `every: day` and `every: year` (for the
latter, the date comes from `start`).

## Numbers and the ledger

Numbers are `<prefix>-<year>-<seq>`: `inv-2026-031` for invoices,
`off-2026-001` for offers — one sequence per document kind and year,
with at least three digits (after `inv-2026-999` comes
`inv-2026-1000`). The full number is the document's only identifier: on
the PDF, in the e-invoice (BT-1), in the mail subject and in file names.
The prefixes and a per-year floor are set in `company.yaml`
(`numbering:`, see above); a prefix change continues the sequence.

The tool assigns every number when a document is issued and records it
in the ledger, `out/lists/`:

```
out/lists/
  invoices/
    inv-2026-030             the claim: number, date, definition, period
    inv-2026-030.issued      the PDF, snapshot and XML with their SHA-256
    inv-2026-030.delivered   the delivery: time, Message-ID, recipients
    inv-2026-030.resent-20261215T101500Z
    inv-2026-031             a claim without .issued: incomplete
    inv-2026-032.void        a number that never became a document, and why
  offers/
  recurring/                 approved versions of recurring definitions
```

- **Append-only.** Every state change is a new file; the tool never
  changes or deletes one. A record is written completely or not at all
  (`link(2)`), so it is never half-written or overwritten.
- **Claimed before it is rendered.** Number and date are fixed first. If
  rendering fails, the claim stays incomplete and the next
  `invoice run` (or `invoice issue`) finishes it with the same number
  and date; `invoice void <number> --reason "…"` abandons it instead.
- **Never reused.** The next number is the highest of its kind and year
  plus one — voided and incomplete claims count. Gaps are allowed
  (German VAT rules require unique numbers, not a gapless sequence); a
  `.void` record documents why a number has no document.
- **Strict.** A record that cannot be read stops every command instead
  of being skipped.
- **Locked.** Every command that writes the ledger holds a lock on
  `out/lists/.lock`, so the daily run and a manual issue can overlap
  safely.
- **Checked.** `invoice ledger verify` checks every issued file against
  its hash, and a delivery checks the PDF before sending it.
  `invoice ledger` lists the numbers and their state.

### Taking over an existing archive

Earlier versions kept the numbers only in the snapshots in `out/`.
`invoice ledger import` takes them over once, under their existing
numbers (`2026-029`), without mailing anything again: quotes become
offers, one-off snapshots are linked to the definition that carries
their number, and recurring definitions with imported periods are
approved as they are. Duplicate numbers stop the import until one of
them is moved out of `out/`. Afterwards remove `invoice.number` and
`invoice.date` from the definitions and add `kind: offer` to quote
definitions. `run-due` and `numbering.first` still work for now.

### The daily run

```bash
# plain container host: the simple 24h runner from the compose file
docker compose -f container-compose.yaml up -d invoice-daily
docker compose -f container-compose.yaml run --rm invoice run --dry-run
docker compose -f container-compose.yaml run --rm invoice run

# or a host crontab entry with a fixed time
#   0 6 * * * docker compose -f /path/to/container-compose.yaml run --rm invoice run
```

`invoice run` never issues anything new: it finishes incomplete issues,
bills approved recurring definitions, retries failed deliveries and
lists the definitions that were never issued. It exits non-zero when
anything failed. On Kubernetes, one daily CronJob runs it — see below.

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
# the daily run, plus a dry run on demand
kubectl apply -f k8s/dedicated/cronjob.yaml
kubectl apply -f k8s/dedicated/job.yaml      # runs `run --dry-run`
kubectl logs -f job.batch/invoice-run-dry
```

Manual commands run as one-off Jobs built from the CronJob, so image,
volumes, environment and security settings stay identical. The wrapper
does the `kubectl` work:

```bash
k8s/invoice.sh issue acme-relaunch
k8s/invoice.sh run --dry-run
k8s/invoice.sh send inv-2026-031
```

It finds the namespace from the CronJob, uses `KUBECONFIG` when it is
set and otherwise asks which kubeconfig in `~/.kube` to use. kubectl
does not check whether the daily run is still going; the ledger lock
makes the overlap safe. The by-hand recipe is in
[k8s/README.md](k8s/README.md).

All manifests run as non-root (uid 1000, `fsGroup: 1000`), with a
read-only root filesystem, `emptyDir` at `/tmp`, dropped capabilities
and the default seccomp profile; `imagePullPolicy: Always` picks up
the latest build at the next job.

## Container operations reference

The image is published after CI passes for a push to `main` and rebuilt
weekly from the last commit with a green CI run
([.github/workflows/image.yml](.github/workflows/image.yml)), and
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
  issue acme-hosting
```

The most useful commands inside the container:

| Command | Purpose |
|---|---|
| `preview <definition>` | render without a number; nothing is recorded or mailed |
| `issue <definition>...` | issue offers and one-off invoices, approve recurring definitions |
| `issue --pending [--dry-run]` | the same for every definition that was never issued |
| `run [--dry-run]` | the daily run |
| `send <number>` | send an issued document again (`--record-only --note "…"` records a delivery made another way) |
| `void <number> --reason "…"` | abandon an incomplete claim |
| `ledger [verify\|import]` | list, check or take over the ledger |
| `init customer [name]` / `init product [name]` | scaffold files (run inside the target volume, e.g. `cd /data/customers && invoice init customer acme`) |
| `init invoice` / `init offer` | scaffold a definition (references the acme/hosting sample files) |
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

The default template prints each item's date of service (`.Service` in
the rows) and the service note of undated invoices (`.ServiceNote`). A
custom template has to print them as well: the time of supply is a
mandatory invoice field.

The default template prints the EPC QR code at the left of the totals
box. A custom template prints it with `{{ .EPCQR }}`, an inline SVG
that is 30 mm wide and high unless your CSS says otherwise, and
`{{ .EPCQRLabel }}`, its caption in the document's language. Both are
empty when the document has no code, so wrap them in
`{{ if .EPCQR }}…{{ end }}`.

Chromium renders offline: a template that links a web font, an image or
a script from a server finds that request refused, so an invoice can
never send customer data anywhere. Keep fonts and images on the volume
and reference them by path. A template that really needs a trusted
server sets `INVOICE_CHROME_ALLOW_NETWORK=1` for the container.

## Paperless-ngx upload

Archive every issued PDF in
[Paperless-ngx](https://docs.paperless-ngx.com/): put a `paperless.yaml`
(url, api_key, tags) next to `company.yaml` and pass `-paperless` to
`issue` or `run`. The API key can live in a `paperless.local.yaml` next
to it. A failed upload is a warning — the document is issued either way.

## Supported languages and currencies

`de`, `en`, `fr`, `es`, `it`, `nl`, `pt`; EUR, USD, GBP, CHF, JPY, SEK,
NOK, DKK, PLN, CZK, HUF, TRY, INR, BRL, AUD, CAD, NZD, MXN, ZAR, KRW,
THB and more. The `language:` field sets the decimal/thousand
separators, currency position and date format; override individually
under `format:`. The code may be written `en`, `EN`, `en_US` or `en-GB`:
the region is ignored for the labels and formats, and a document without
a language is German. `format:` applies to its own document only.

## Project structure

```
cmd/invoice/            CLI: issue, preview, run, send, void, ledger, init
internal/ledger/        append-only ledger: numbers, states, lock, approvals
internal/config/        schema, loading, reference resolution, schedules
internal/locale/        language labels, number/currency/date formatting
internal/render/        HTML template + headless Chromium → PDF
internal/pdfgen/        built-in fpdf renderer (fallback)
internal/zugferd/       Factur-X / ZUGFeRD CII XML generation
internal/pdfattach/     embeds the Factur-X XML into the PDF
internal/mail/          SMTP delivery of issued documents
internal/paperless/     Paperless-ngx REST API upload
docs/design/            design notes (issuing.md: numbers, ledger, offers)
scripts/                CI checks: e-invoice validation, dependency freshness
testdata/einvoice/      fixture data volume for the e-invoice validation
Dockerfile              Alpine + Chromium + the static binary
container-compose.yaml  reference deployment for plain container hosts
k8s/                    PVCs, CronJob, Jobs, populate helper
```

Each Go package has its own test suite (`go test ./...`); `cmd/invoice`
carries end-to-end tests that build and exercise the real binary,
including the mount layouts, reference keys, the ledger, offers and
recurring invoices.

## Security & privacy

Local-first and offline-by-default: the tool never phones home; the
only traffic it ever generates is the explicit, opt-in `-paperless`
upload and the email delivery of documents you marked `mail: true` —
both to servers you configure yourself. See [SECURITY.md](SECURITY.md)
for the full policy. In short:

- Generated files that contain personal or financial data (PDFs, HTML,
  ZUGFeRD XML, snapshots, ledger records) are written with owner-only
  permissions (`0600`).
- Issued documents are recorded with their SHA-256: a PDF or snapshot
  that changed after it was issued is never sent, and
  `invoice ledger verify` reports it.
- With `encryption: starttls` the relay must offer STARTTLS; SMTP
  sessions time out instead of hanging.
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
with the race detector (two Go releases), the e-invoice conformance check
(below), a GoReleaser snapshot build, CodeQL, gitleaks and `govulncheck`.
A scheduled workflow
([.github/workflows/deps.yml](.github/workflows/deps.yml)) checks that
direct Go dependencies and the e-invoice validator are current;
Dependabot opens the update pull requests. The multi-arch `main` image is
published only after CI has passed for that commit, and the weekly
security rebuild uses the newest commit with a green CI run (provenance,
SBOMs, Trivy gate). Version-tag images are built when the release tag is
pushed.

**E-invoice conformance.** The unit tests check the generator against
its own idea of the standard, so CI also validates the real output:
`scripts/validate-einvoices.sh` issues the fixture documents of
`testdata/einvoice/` (German and English, standard-rated, reverse charge
and VAT-exempt, dated items, date ranges, notes, an offer turned into an
invoice, a credit line, a sub-cent price) with both renderers, and lets
the [Mustang](https://www.mustangproject.org/) validator check each PDF —
Factur-X BASIC / EN 16931 schema and schematron, and PDF/A-3B through
veraPDF — and the XML of a preview. It needs Java 11+ and downloads the
pinned validator once (checked against a SHA-256). Run it locally the
same way: `scripts/validate-einvoices.sh`. Warnings and the XRechnung
notices do not fail it; the one known warning is PEPPOL-EN16931-R008 for
the empty delivery element of an invoice whose items all carry a date.

## License

MIT
