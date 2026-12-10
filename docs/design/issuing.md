# Design: issuing documents — numbers, ledger, offers

Status: implemented on the `issuing` branch (2026-12-09). The README
describes the result for users; this document records why it works the
way it does.

It replaces how the tool issues documents today: the snapshot scan in
`internal/config/archive.go`, hand-written numbers in definitions,
`generate` and `quote` as issuing commands, and `run-due` picking up
every scheduled definition on its own.

## 1. At a glance

```text
$ invoice issue acme-relaunch            # definition with kind: offer
Issued offer off-2026-001 (acme-relaunch), mailed to billing@example.com

$ invoice issue acme-relaunch            # unchanged
off-2026-001 is already issued for acme-relaunch: nothing to do

# The customer accepts. Remove "kind: offer", enter the hours actually worked.
$ invoice preview acme-relaunch
Preview: out/preview/acme-relaunch.pdf
Differences to off-2026-001: Consulting 10 h -> 12 h; total 950.00 -> 1,140.00

$ invoice issue acme-relaunch
Issued invoice inv-2026-031 (acme-relaunch, offer off-2026-001), mailed to billing@example.com

$ ls out/lists/invoices/
inv-2026-030  inv-2026-030.delivered  inv-2026-030.issued
inv-2026-031  inv-2026-031.delivered  inv-2026-031.issued
```

The daily `invoice run` only bills recurring invoices that were
approved with `issue`, finishes interrupted issues and retries failed
deliveries.

## 2. Problems this solves

| Today | Consequence |
|---|---|
| The ledger is rebuilt on every run from the snapshot YAMLs in `out/`. Unreadable files are skipped, a failed snapshot write is only a warning, and deleting a snapshot frees its number. | A number can be issued twice, and the second document can overwrite the first PDF. |
| A failed delivery returns before the issued number is added to the archive. | The next definition in the same run gets the same number. |
| Delivery state is not stored. | A failed delivery is never retried; it only shows up as a failed job. |
| Quotes share the invoice sequence and inherit `zugferd: true`. | Quote numbers use up invoice numbers; quotes carry an invoice XML. |
| One-off documents carry a hand-written number that nothing checks. | Duplicate numbers go unnoticed. |
| Every scheduled definition is picked up by the next daily run. | A recurring definition that is still being edited gets invoiced and mailed. |
| Catch-up invoices are dated on the period's scheduled day. | They are backdated and can arrive already overdue. |
| Invoices have no service date field (only free text in item comments), and the e-invoice always gives the issue date as the delivery date (BT-72). | The time of supply, a mandatory invoice field (§ 14 Abs. 4 Satz 1 Nr. 6 UStG), is missing on the PDF and can be wrong in the XML. |
| A `schedule.start` in a later period never ends the period loop. | One new recurring definition stops the whole daily run. |
| Re-rendering a snapshot writes into the archive. | It replaces the issued PDF or adds a second entry with the same number. |

## 3. Rules

1. **Nothing is issued for the first time unless it is named.**
   `invoice issue <definition>` issues an offer or a one-off invoice, or
   approves a recurring invoice. The daily run only bills recurring
   invoices approved this way, resumes interrupted issues and retries
   deliveries; it never issues anything that was not named.
2. **The tool assigns every number.** Definitions carry neither a
   number nor an issue date.
3. **The ledger is append-only.** Every state change is a new file in
   `out/lists/`. The tool never modifies or deletes a ledger file.
4. **Fail closed.** If the ledger cannot be read or written completely,
   nothing is issued.
5. **Issued documents never change.** The issued PDF is the document
   and its SHA-256 is recorded. A wrong invoice is corrected with a new
   document (a credit note, see §15), never by rendering it again.
6. **External effects come last.** Mail and the Paperless upload happen
   only after the document is fully recorded, and every successful
   delivery is recorded.

## 4. Numbers

Format: `<prefix>-<year>-<seq>`, e.g. `inv-2026-031` and `off-2026-001`.

- **Prefix:** one per document kind, set in `company.yaml`: 1–8 ASCII
  letters, used exactly as written. Two kinds may not share a prefix
  (compared case-insensitively).
- **Year:** the year of the issue date.
- **Seq:** decimal, zero-padded to at least three digits, with no upper
  limit: after `inv-2026-999` comes `inv-2026-1000`. The tool compares
  numbers, not strings.
- **Next number:** the highest `seq` of that kind and year in the
  ledger, plus one, never below the floor. The ledger includes voided
  and incomplete claims and numbers with an older prefix or none
  (`2026-029`), so a prefix change never restarts the sequence.
- **One identifier everywhere:** the PDF, the e-invoice XML (BT-1), the
  mail subject and attachment name, file names and the ledger all use
  the full number. Lookups such as `invoice send INV-2026-031` ignore
  case.
- **Hyphens** are valid in file names and in the basic SEPA character
  set, so the number can go into a bank transfer reference unchanged.

```yaml
# company.yaml
numbering:
  invoice:
    prefix: inv        # default
    first:
      2026: 30         # floor: the first 2026 invoice is inv-2026-030
  offer:
    prefix: off        # default
```

Today's `numbering.first` is read as `numbering.invoice.first` during
the transition (§14).

German VAT guidance (UStAE 14.5 Abs. 10–11) allows letters in the
number and separate number ranges, provided that every number is unique
and its range is easy to recognise; the prefix is that recognisable
classification. Gaps are allowed, and the ledger documents why a number
has no document (`.void`).

## 5. The ledger

```text
out/
  lists/
    .lock                                   run lock (§6)
    invoices/
      inv-2026-030                          claim: number and date assigned
      inv-2026-030.issued                   PDF and snapshot recorded
      inv-2026-030.delivered                first successful delivery
      inv-2026-030.resent-20261215T101500Z  a later explicit delivery
      inv-2026-031                          claim without .issued: incomplete
      inv-2026-032
      inv-2026-032.void                     abandoned claim, with the reason
    offers/
      off-2026-001
      off-2026-001.issued
      off-2026-001.delivered
    recurring/
      acme-hosting.20261208T101500Z.yaml    approved recurring definition (§9)
  preview/                                  previews (§11), not part of the ledger
  20261208_Company_Rechnung_inv-2026-030.pdf
  20261208_Company_Rechnung_inv-2026-030.yaml   resolved snapshot
```

`ls out/lists/invoices/` shows the state of every number. The record
files are small YAML documents, written with mode 0600:

| File | Fields |
|---|---|
| claim `<number>` | `number`, `kind`, `definition` (id), `period` (recurring invoices), `offer` (an invoice converted from an offer), `supersedes` (an offer revision), `date` (issue date), `claimed_at`, `run` (pod name or host:pid) |
| `<number>.issued` | `pdf`, `pdf_sha256`, `snapshot`, `snapshot_sha256`, `xml_sha256` (invoices), `definition_sha256`, `deliver` (true/false), `issued_at`, `tool` (version) |
| `<number>.delivered`, `<number>.resent-<ts>` | `at`, `message_id`, `to`, `cc`, `bcc`; with `manual: true` and a `note` when recorded by hand (§11) |
| `<number>.void` | `reason`, `at` |

PDF and snapshot names keep today's scheme, but with the issue date
instead of the generation date, so a resumed render produces the same
name.

Reading the ledger is strict: a record that cannot be read or parsed
stops the command. Today's archive scan skips such files.

## 6. Locking and atomic writes

- **Run lock.** Every command that writes the ledger (`issue`, `run`,
  `send`, `void`, `ledger import`) holds an exclusive POSIX lock
  (`fcntl`) on `out/lists/.lock` until it exits. On NFSv4 the server
  keeps this lock: it is released when the process exits, or when the
  lease expires if the node dies. A second command waits up to ten
  minutes, then fails. The daily run and a manual `issue` can therefore
  overlap safely.
- **Records** are written to a temp file and published with `link(2)`,
  which fails when the name exists: a record appears complete or not at
  all, and is never overwritten. When `link` reports `EEXIST` and the
  existing file is the temp file's inode (a retransmitted NFS reply),
  the record is ours.
- **PDFs and snapshots** are written as today (temp file, then rename),
  plus `fsync` before the rename.
- **Storage requirements for `out`:** no local locking (`local_lock`),
  a `hard` mount (per nfs(5), a `soft` timeout can silently corrupt
  writes) and a `sync` export. On Linux the tool reads
  `/proc/self/mountinfo`, refuses an NFS mount with local locking and
  warns about `soft`.

## 7. Issuing one document

With the lock held:

1. **Validate** the definition completely: references, amounts, dates,
   VAT rules, for an e-invoice the country of the seller and of the
   buyer (EN 16931 BR-9, BR-11: a missing one is an error, never a
   default), and, when mail is requested, the relay and the recipient
   addresses (parsed, not just present). All errors are reported, and
   nothing is claimed for a definition with errors. Other definitions
   continue.
2. **Decide** what is due (§8 for one-off documents, §9 for recurring
   invoices).
3. **Claim** the next number by writing the claim record. Number and
   issue date are now fixed.
4. **Render** the PDF (with the e-invoice XML for invoices) and the
   snapshot into `out/`. The snapshot records number, kind, definition,
   period and offer.
5. **Record** `<number>.issued` with the hashes. The document now exists
   and is never rendered again.
6. **Upload** to Paperless, if configured (a failure is only a warning,
   as today).
7. **Deliver**, if requested. On success, write `<number>.delivered`.

| Failure at | Result |
|---|---|
| 1–2 | This definition is skipped and reported; the exit code is non-zero. |
| 3 | A ledger I/O error: the command stops. |
| 4–5 | The claim stays incomplete. The next `run` (or `issue`) resumes it with the same number and date. Nothing has left the system, so rendering again is safe. The e-invoice rules that only the XML generator checks fail here too: the seller's tax identifier (BR-CO-26), a due date or payment terms (BR-CO-25) and negative item prices (BR-27). The README lists every rule under "What an e-invoice needs". |
| 6 | Warning only. |
| 7 | `.issued` without `.delivered`: every `run` retries the delivery; `invoice send <number>` retries it immediately. |

An incomplete claim whose definition is gone or no longer validates is
reported on every run until it is fixed or voided with
`invoice void <number> --reason "…"`. If a resume happens much later,
voiding and issuing again gives the document a current date.

## 8. Offers and one-off invoices

**Kinds.** A definition has `kind: offer` or `kind: invoice` (the
default). This replaces the `quote` command.

**Offers**

- Own number sequence (`off-…`).
- Never an e-invoice: the `zugferd` setting applies to invoices only.
  The company default is ignored for offers, and `zugferd: true` in an
  offer definition is an error.
- Offer texts instead of payment terms: `offer_terms` in `company.yaml`
  (per language via `language_overrides`), and `valid_until` or
  `valid_days`. The mail body comes from `mail/offer/<lang>.tmpl`,
  falling back to a built-in offer text.
- `issue` on an unchanged offer does nothing. After a change it issues a
  **revision** with a new number, recorded with
  `supersedes: off-2026-001`.

**One-off invoices**

- `issue` on a definition without an invoice issues one. Unchanged
  afterwards: nothing happens. Changed afterwards: refused, because an
  issued invoice cannot be changed (credit notes, §15).
- `kind: offer` on a definition that already has an invoice is refused.

**Offer to invoice.** Remove `kind: offer` (or set `kind: invoice`),
adjust what was actually delivered, check with `preview`, then `issue`:

- The items come from the definition as it is now.
- Product items take the **unit price from the latest offer** for the
  same product, unless the definition sets `price:` explicitly. A
  catalogue price change after the offer does not reach the invoice.
- The invoice refers to the offer: "Gemäß Angebot off-2026-001 vom
  01.12.2026" (localised) on the PDF, a note (BT-22) in the e-invoice,
  and `offer:` in the claim.
- The output lists every difference from the offer: added and removed
  items, quantities, prices and the total.

**Identity.** A definition is identified by `id:` (new, top level) or by
its file name. Today's `schedule.id` keeps working. An id consists of
letters, digits, `.`, `_` and `-`. `issue` refuses a definition whose
exact content was already issued under another id (a renamed file),
unless `--allow-same-content` is given.

**Changed** means: the bytes of the definition and its `.local`
override differ from those recorded at issue (`definition_sha256`).

## 9. Recurring invoices

A recurring definition is a definition with a `schedule:` block, e.g.
monthly hosting.

- **Approval.** `issue` on a recurring definition approves it: the
  definition, merged with its `.local` override, is copied to
  `out/lists/recurring/<id>.<timestamp>.yaml`, and the log shows the
  diff to the previous approval. Then the due periods are issued. If
  nothing is due yet, the definition is only approved. If it equals the
  latest approval, only the due periods are issued.
- **Billing uses the approved copy.** The daily run bills each
  recurring definition from its latest approved copy, not from the live
  file. An edit in `invoices/` takes effect only once it is approved
  with `issue`; until then every run reports "unapproved changes". A
  definition file that disappears is reported as well, and billing
  continues. To stop billing, set `schedule.end` and run `issue`.
- **References resolve at billing time.** Customer and product files
  are read when a period is issued, so address and price changes apply
  from the next period on. The run reports when a period's total differs
  from the previous one.
- **Periods.** Without `start`, billing begins with the period in which
  the definition was first approved. Due periods are enumerated from the
  first unbilled period up to today; a `start` after today yields
  nothing (today's loop never terminates in that case).
- `schedule:` is only valid on invoices, as today.

## 10. Dates

- **Invoice date:** always the day the document is issued, i.e. the day
  its number is claimed. It never comes from the definition, and a
  resumed issue keeps it. A recurring invoice for November that is
  issued on 3 December is dated 3 December and numbered in that year.
- **Due date:** `due_days` after the invoice date or, for one-off
  invoices, an explicit `due_date` that must not be before the invoice
  date.
- **Offers:** `valid_until`, or `valid_days` after the issue date.
- **Item dates** (time of supply, § 14 Abs. 4 Satz 1 Nr. 6 UStG). Every
  item may carry the date of its service: a day, a calendar month (which
  § 31 Abs. 4 UStDV accepts) or a range.

  ```yaml
  items:
    - product: consulting
      quantity: 3
      date: "2026-12-03"     # a day
    - product: support
      date: "2026-11"        # a calendar month
    - description: Server migration
      quantity: 1
      price: 800.00
      from: "2026-11-16"     # a range
      to: "2026-12-04"
  ```

  The PDF prints the date with the item. The e-invoice carries it as
  the line period BG-26 (BT-134/BT-135; a day has the same start and end
  date), which the BASIC profile supports.
- **Recurring invoices:** items without their own date get the billing
  period, e.g. December 2026. With `schedule.arrears: true` they get the
  previous period instead: the invoice of 1 December covers November.
- **Items without a date** are dated with the invoice date: the PDF says
  "Leistungsdatum entspricht Rechnungsdatum" (localised), and the
  e-invoice gives the invoice date as the delivery date (BT-72). On a
  plain PDF that note is enough; an e-invoice must carry the date in its
  structured data (UStAE 14.5 Abs. 16). `preview` and `issue` point out
  items without a date.

## 11. Commands

`<definition>` is a definition in the invoices directory, given by name
(`acme-relaunch`) or by path.

| Command | Does | Writes |
|---|---|---|
| `invoice issue <definition>…` | First issue of an offer or one-off invoice; approves a recurring definition and issues its due periods | ledger, `out/` |
| `invoice preview <definition>` | Renders what `issue` would produce now (see below) | `out/preview/` |
| `invoice run` | The daily run (§12); `run-due` stays an alias | ledger, `out/` |
| `invoice send <number>` | Sends the issued PDF again, after checking its hash | `.delivered` or `.resent-<ts>` |
| `invoice send <number> --record-only --note "…"` | Records a delivery made another way and stops the retries | `.delivered` |
| `invoice void <number> --reason "…"` | Abandons an incomplete claim; refused once `.issued` exists | `.void` |
| `invoice ledger [--kind …] [--year …]` | Lists the numbers with definition, date and state | — |
| `invoice ledger verify` | Checks every recorded hash; reports PDFs without a record | — |
| `invoice ledger import` | One-time migration from the snapshot archive (§14) | ledger |

`--dry-run` on `issue` and `run` prints what would happen without
writing anything. Flags that change a document's content (`-lang`,
`-zugferd`, `-mail`, `-o`) are not accepted by `issue` and `run`: the
definition and `company.yaml` are the only inputs, so the recorded
definition hash describes the document.

Removed as issuing paths: `generate`, the bare `invoice <file>` and
`quote` (they exit with a pointer to `issue` and `preview`), and
re-rendering a snapshot. `invoice init offer` replaces
`invoice init quote`; the init templates drop `number` and `date`.

**Preview.** `invoice preview` renders exactly what `issue` would
produce now, with three differences:

- the number field reads `PREVIEW` (localised) instead of a number, so a
  preview that reaches a customer can never carry a number that later
  belongs to another document;
- the e-invoice XML is not embedded; it is written next to the PDF for
  validation;
- nothing is claimed, recorded, mailed or uploaded.

The output goes to `out/preview/<definition>.pdf`, overwritten by every
preview. For an invoice converted from an offer, the preview also lists
the differences from the offer.

## 12. The daily run

`invoice run`, with the lock held:

1. Checks the ledger: every `.issued` PDF and snapshot exists, and every
   PDF in `out/` has a record. Hashes are checked before each delivery;
   `ledger verify` checks all of them.
2. Resumes incomplete claims (§7).
3. Issues the due periods of approved recurring definitions (§9).
4. Retries deliveries: `.issued` with `deliver: true` and no
   `.delivered`.
5. Reports definitions that were never issued, recurring definitions
   with unapproved changes or missing files, and the problems from
   steps 1–4.
6. Exits non-zero if anything failed, so the scheduler shows it.

The run never issues a new one-off document, and no document is mailed
automatically more than once.

## 13. Kubernetes

- The CronJob runs `invoice run` daily.
- Manual commands run as one-off Jobs built from the CronJob, so image,
  volumes, environment, security context and node placement are
  identical. `kubectl create job --from=cronjob/…` refuses extra
  arguments, so the Job is rendered, patched and created:

  ```bash
  kubectl -n invoice create job "invoice-issue-$(date +%s)" \
      --from=cronjob/invoice-run --dry-run=client -o json \
    | jq --arg d acme-relaunch \
        '.spec.template.spec.containers[0].args = ["issue", $d]
         | .spec.backoffLimit = 0' \
    | kubectl create -f -
  ```

  A small wrapper script in the deployment repository offers `issue`,
  `preview`, `send`, `run`, `void` and `ledger`, waits for the Job and
  prints its log. With `backoffLimit: 0` a failed manual command is
  shown, not retried.
- kubectl does not check whether the daily run is still active when a
  Job is started by hand; the run lock (§6) makes that overlap safe.
- The invoices volume stays read-only for the generator; approvals live
  in `out/lists/recurring/`.

## 14. Migration

Deployments that pull `:latest` on every run must keep working through
the switch:

1. **Aliases** for one transition release: `run-due` for `run`,
   `numbering.first` for `numbering.invoice.first`, `schedule.id` for
   `id`. Quote definitions get `kind: offer` (the old `quote` command
   set the document type, not the file).
2. **`invoice ledger import`** (once): for every snapshot in `out/` it
   creates a claim and an `.issued` record with `deliver: false`,
   keeping the legacy number (`2026-029`), so nothing is mailed again.
   Quotes go to `offers/`. Legacy one-off snapshots are
   linked to their definition by number, which today's definitions
   carry. Every recurring definition with imported periods is approved
   as it is, because it is already billing.
3. **Definitions** drop `invoice.number` and `invoice.date`. A
   definition that is already issued is not validated again, so old
   keys there do not break the run; in a new definition they are an
   error with a hint.
4. **Switch** the CronJob to `invoice run`, then remove the aliases in a
   later release.

## 15. Not in this change

- **Credit notes and cancellation invoices** (`kind: credit_note`, its
  own prefix, TypeCode 381, the invoice reference in BT-25): the only
  correct way to fix an issued invoice. This is the next step.
- Several VAT rates per document.
- Protection against changed bank details (refuse or alert when the
  IBAN differs from the last issued document).
- An HTTP API: the Job is the interface (§13).
- Recording and retrying Paperless uploads.

## 16. Tests

- Ledger: number parsing; next number with floors, legacy and voided
  numbers and a prefix change; publishing with `link`; an unreadable
  record stops the command.
- Crash injection after every step of §7: the next run resumes or
  retries, never assigns a second number to the same definition and
  period, and never sends twice.
- Two processes: the lock serialises them; the second waits, then fails
  cleanly.
- Offers: separate sequence, no XML, revisions, price lock, differences
  report, refused transitions.
- Recurring invoices: approval, unapproved changes, a missing file,
  end, a future start, catch-up dates.
- Item dates: a day, a month, a range, the automatic billing period and
  items without a date, on the PDF and in the XML (BG-26, BT-72),
  validated against the BASIC schematron.
- Delivery: failure then retry, hash mismatch refused, `--record-only`.
- Import from a fixture archive.

## 17. Implementation order

1. `internal/ledger`: lock, records, numbers, import.
2. `issue`, `run`, `send`, `void` and `ledger` for one-off and
   recurring invoices, with per-definition validation errors instead of
   `os.Exit`, and the period loop fix.
3. Offers, the conversion and `preview`.
4. Item dates (BG-26) and the invoice date.
5. README and `k8s/` examples. Deployment: wrapper script, CronJob
   arguments, mount options for `out`.
