# Kubernetes deployment

Two volume layouts are provided. Both mount everything the generator
needs at the same paths inside the container; they differ in how many
volumes back them. For plain container hosts (Docker/Podman without
Kubernetes) use the [container-compose.yaml](../container-compose.yaml)
reference in the repository root — it implements the dedicated layout
from below.

## Which layout?

| Layout | Use it when |
|---|---|
| [dedicated/](dedicated/) | One volume per data category: the company config (bank details — never in the public repo or image), customers, products, invoice definitions and the generated output. The generator mounts the input volumes **read-only**; only the output volume is writable. |
| [single-volume/](single-volume/) | One PVC for everything at `/data`. Simpler for single-node clusters; the whole data dir is writable by the generator. |

## Dedicated layout

```bash
# 0. The SMTP relay password (only when invoices are emailed, see the
#    README section "The relay password from a Secret") — it never
#    lives in any file on the volumes:
kubectl create secret generic invoice-smtp \
  --from-literal=password='app-password'

# 1. The five data volumes (company, customers, products, invoices, out)
kubectl apply -f dedicated/volumes.yaml

# 2. Populate the volumes once (helper pod, see its manifest comments)
kubectl apply -f dedicated/populate.yaml
POD=$(kubectl get pod -l job-name=invoice-populate -o jsonpath='{.items[0].metadata.name}')
kubectl cp company.yaml "$POD:/data/company/company.yaml"   # sender config (bank details)
kubectl cp customers "$POD:/data/"
kubectl cp products "$POD:/data/"
kubectl cp invoices "$POD:/data/"
kubectl exec -it "$POD" -- ls -R /data                     # verify
kubectl delete job invoice-populate

# 4. The daily recurring-invoice engine
kubectl apply -f dedicated/cronjob.yaml

# One-shot generation (change args for a specific definition)
kubectl apply -f dedicated/job.yaml
kubectl logs -f job.batch/invoice-generate
```

## Reference keys: how customers and products are referenced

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
  `customers/eu/acme.yaml` — useful for grouping, e.g. by region or by
  contract.
- References are sanitized: `..` and absolute paths are rejected — a
  config file cannot pull arbitrary files into an invoice.
- Renaming a file changes its key. Definitions that reference the old
  name fail **loudly** at the next generation ("no customer file found
  for reference ..."), while already generated invoices remain valid:
  their resolved snapshots pin the referenced data.

The same key scheme applies to the recurring definitions in
`/data/invoices/`: a definition's identity for the schedule is its file
name (or an explicit `schedule.id` — set one before renaming a
recurring definition, or every past period would be re-invoiced).

## Mounts and environment variables

The container defaults `INVOICE_DATA_DIR=/data`; the dedicated layout
additionally pins each directory explicitly via `INVOICE_COMPANY`,
`INVOICE_CUSTOMERS_DIR`, `INVOICE_PRODUCTS_DIR`, `INVOICE_INVOICES_DIR`
and `INVOICE_OUT_DIR` — so a missing volume is a loud error instead of
the generator silently working with wrong data. An explicitly requested
but missing company config aborts the run before anything is
generated.

| Mount | Content | Written by |
|---|---|---|
| `/data/company` | your sender config: `company.yaml` plus its assets (logo, `paperless.yaml`, `company.local.yaml`) | populate pod only (read-only in the generator) |
| `/data/customers` | one customer YAML per file (key = file name) | populate pod only (read-only in the generator) |
| `/data/products` | one product YAML per file (key = file name) | populate pod only |
| `/data/invoices` | invoice definitions, incl. recurring schedules | populate pod only |
| `/data/out` | generated PDFs + resolved snapshots (the archive) | the generator |
| `/tmp` | Chrome profile, font caches, staging files (emptyDir) | the generator |

The SMTP relay password is not a mount but an environment variable:
the manifests inject `INVOICE_SMTP_PASSWORD` from the `invoice-smtp`
Secret (`optional: true`) — it overrides `smtp.password` from
`company.yaml`, so the credential never has to live in a file. Without
the Secret, the password in `company.yaml` applies.

The resolved snapshots in `/data/out` are the archive that makes
recurring invoices idempotent and carries the `YYYY-NNN` numbering — do
not delete them.
