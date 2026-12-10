# TODO — findings from the 2026-12-08 review

Open work from the code review of `63c470c`, updated after the issuing
rework (`docs/design/issuing.md`, commits `8f7a90f` … `d6372ea`).
Severity is the review's.

Legend: ✅ fixed · ◐ partly fixed · ☐ open

## Open at a glance

| ID | Sev | Item |
|---|---|---|
| S1 | High | NFS exports are ULA-wide; bank details/ledger can be tampered with |
| A9 | Med | Credit notes, multiple VAT rates |
| S4 | Low | Chrome runs without its sandbox with full network access |
| S7 | Low | Mutable `:latest`, provenance not verified |
| N2–N6, N8, N10, N11 | — | Found during the rework, see below |

## a) Bugs

| ID | Sev | Finding | Status |
|---|---|---|---|
| B1 | High | A failed delivery returned before the number was archived, so the next definition reused the number and overwrote the PDF. | ✅ The number is claimed *before* rendering; `.issued` and `.delivered` are separate records. A failed delivery leaves the document issued and every `run` retries it. `TestCLIIssueMailsInvoice`, `TestCLIDeliveryFailureIsRetriedByRun` |
| B2 | High | `schedule.start` in a later period never reached the current period: the loop ran forever, blocking every later definition. | ✅ `DuePeriods` stops at the current period and has a hard bound; `TestCLIRecurringFutureStart` |
| B3 | High | Quotes inherited `zugferd: true` and carried an e-invoice declaring a commercial invoice. | ✅ Offers never carry an e-invoice; the company default does not apply and `zugferd: true` on an offer is an error. `TestCLIOfferRejectsZugferd` |
| B4 | High | A failed snapshot write was only a warning; the mail went out and the next run reissued the number. | ✅ Snapshot and sidecar writes are errors; `.issued` is only written after the files are complete (`renderDocument`, `issuedRecord`) |
| B5 | High | `ScanArchive` skipped unreadable snapshots, so their numbers counted as free. | ✅ The ledger loads strictly: an unreadable record stops the command (`TestLoadIsStrict`) |
| B6 | Med | One invalid definition stopped the whole `run-due` batch (`os.Exit` inside validation). | ✅ `validateDocument` collects every error; `run` and `issue --pending` report a definition and continue |
| B7 | Med | Re-rendering a snapshot wrote into the archive (overwrote the PDF or added a second entry with the same number). | ✅ Issued documents are immutable and never re-rendered; `preview` writes to `out/preview/` only |
| B8 | Med | Explicit `price: 0`/`quantity: 0` counted as unset and took the catalogue values. | ✅ `priceSet`/`quantitySet`; `TestResolveExplicitZeroAndProductRef`. This held for YAML only; TOML followed with N9 |
| B9 | Med | The issue date was not required; an undated invoice was generated and mailed. | ✅ The issue date is assigned when the number is claimed; definitions reject `invoice.number`/`invoice.date` |
| B10 | Med | `language_overrides` was applied before `-lang`; `EN`/`en-US` was normalized for the PDF but not for overrides or the mail template. | ✅ `-lang` is gone. `locale.Normalize` is the one normalization (case, region, unset = German); `language_overrides` and the mail template look a language up as written first, then normalized (`locale.Candidates`), so a working `mail/en_US.tmpl` keeps working and `mail/en.tmpl` is found too. An unset language is now German for the country names as well (they printed the bare code). `TestCLILanguageFormsShareTheEnglishTexts`, `TestApplyLanguageOverridesNormalizesTheLanguage`, `TestNormalize` |
| B11 | Med | Quotes shared the invoice number sequence. | ✅ One sequence per kind (`inv`/`off`), and every claim counts |
| B12 | Low | `format.currency_symbol` is stored in a process-global map and leaks into later documents; `send` never applies it. | ✅ The symbol is part of the per-document `Locale`; `RegisterCurrencySymbol` and the global write are gone, and a resend builds the same locale. `TestCLICurrencySymbolStaysWithItsDocument`, `TestCurrencySymbolStaysWithItsDocument` |
| B13 | Low | TOML `mail = true` is rejected; `[mail] cc = […]` sends nothing but is recorded as a delivery request. | ✅ `MailRequest.UnmarshalTOML` accepts the same two forms as YAML (a bool, or a `[mail]` table whose only key is `cc`, which enables delivery) and checks the keys itself, because the TOML decoder counts everything under an unmarshaler as decoded. `TestMailRequestFormsAgreeInYAMLAndTOML`, `TestMailRequestLayersInTOML`, `TestCLIMailInTOMLDefinitions` |
| B14 | Low | `run-due -o x.pdf` made every invoice overwrite one file. | ✅ `issue`/`run` accept no output path; names are derived from the number |
| B15 | Low | The e-invoice silently fills in `DE` for a missing seller/buyer country while the PDF shows none. | ✅ A missing country is a configuration error (EN 16931 BR-9, BR-11), in `GenerateCII` and — so that it shows before a number is claimed — in `validateDocument`; without an e-invoice (`zugferd: false`) a missing country is still fine. **Needs `country:` in `company.yaml` and in every customer file of the data volume** that gets an e-invoice (`grep -L '^country:' customers/*.yaml` lists the files without one). Documented in the README ("What an e-invoice needs", which lists every e-invoice rule and when it is checked), in the `init` company, customer and invoice templates and in `docs/design/issuing.md` §7. `TestCLIEInvoiceNeedsBothCountries`, `TestGenerateCIIRejectsInvalidEInvoices` |
| B16 | Low | Non-ASCII attachment names are RFC-2047 encoded inside a quoted parameter; HELO was `localhost`. | ✅ HELO uses the sender's domain (`heloName`). The attachment name goes through `mime.FormatMediaType`: plain names stay a quoted `filename`, others become RFC 2231 `filename*=utf-8''…` (percent-encoded, control characters included). The old header, `filename==?utf-8?q?"Or=C3=A7amento…"?=`, was rejected by Go's own parser; it occurs with the Portuguese offer title "Orçamento". `TestAttachmentFilenameIsRFC2231`, `TestCLIAttachmentNameWithCedilla` |
| B17 | Low | Docs had drifted; `NumberYear` was dead code. | ✅ Docs rewritten; `internal/config/archive.go` (and its test) deleted, the ledger replaced it (N1) |

## b) Architectural flaws

| ID | Sev | Finding | Status |
|---|---|---|---|
| A1 | High | The ledger was reconstructed on every run from a mutable directory, with no reservation, lock or append-only record. | ✅ `internal/ledger`: claims with `link(2)`, a POSIX/NFSv4 run lock, strict loading, per-kind sequences |
| A2 | High | Issuing had no state machine; delivery state was not stored and partial failures were never retried. | ✅ claim → `.issued` → `.delivered`/`.resent`/`.void`, resumed by `run` |
| A3 | High | The image was built in parallel with CI (and the weekly rebuild re-pushed `latest`), so production could run a commit whose CI was red. | ✅ `image.yml` runs on CI completion and publishes only for a successful `push` run on `main`; the weekly rebuild resolves the newest commit with a green CI run. Version-tag images are still built on the tag push (release tags are cut from green `main`). Deploy-by-digest remains S7 |
| A4 | Med | Issuing and reproducing shared one command, distinguished by a config field. | ✅ `issue` vs `preview`; issued documents are never re-rendered |
| A5 | Med | "Byte-for-byte reproducible" was overclaimed. | ✅ The issued PDF is the artifact and its SHA-256 is recorded; snapshots are records, not sources |
| A6 | Med | Business logic sat in a 1638-line `main.go` with `os.Exit` inside loading and validation. | ✅ Split into `ledger`, `definition`, `document`, `issue`, `run`, `ledgercmd`; validation returns errors. Every command handler returns its error and `main` is the only caller of `os.Exit`: `execute` maps errors to the exit codes 0 / 1 / 2 and the flag sets are `ContinueOnError`, so a command line runs in-process (`TestExecuteRunsCommandsInProcess`, `TestExecuteExitCodesAndMessages`). Checked once with a throwaway script: exit code, stdout and stderr of 57 invocations covering every exit path are identical before and after |
| A7 | Med | Which config values apply was spread across layering, overrides and global state. | ✅ `buildDocument` is the single resolve step; the language overrides use the same language resolution as the locale (B10), and `Config.Locale()` is the one place that builds a document's locale (it replaces five hand-copied `locale.Formatting` blocks in production code, three of which left fields out). No formatting state is global any more (B12) |
| A8 | Med | PDF/A-3B and Factur-X conformance was stamped on, never checked; no validator gate. | ✅ `scripts/validate-einvoices.sh`, run by the CI job `einvoice` (so a condition of the image and of releases): it issues the fixtures of `testdata/einvoice/` (7 invoices and an offer, covering BG-26/BG-14/BT-72/BT-22, reverse charge, §19, a credit line, a sub-cent price, an offer turned into an invoice) with both renderers and has Mustang-CLI (pinned version and SHA-256; `scripts/check-validator-fresh.sh` in `deps.yml` reminds of newer ones) validate every PDF and the preview's XML. **First result: both renderers produce valid Factur-X BASIC / EN 16931 and PDF/A-3B documents**, with one known warning (N10) and XRechnung notices that Factur-X BASIC does not need. Two traps found while making the gate bite: Mustang's exit code, and even its overall summary, say "valid" for a PDF that violates PDF/A, so the script validates each document and reads every summary of its report; it was mutation-tested with an invalid country code and with the PDF/A output intent removed. The CI job runs on GitHub and is green |
| A9 | Med | Model gaps: backdated catch-ups, no service period, one VAT rate, no credit notes. | ◐ Catch-ups are dated on the issue day; items carry their date of service (BG-26/BG-14, `schedule.arrears`). ☐ Credit notes/cancellations; several VAT rates per document |
| A10 | Low | The dependency-freshness gate turns `main` red on unrelated upstream releases (twice this week). | ✅ `scripts/check-deps-fresh.sh` moved out of `ci.yml` into the scheduled `deps.yml`; Dependabot still opens the PRs |

## c) Security issues

| ID | Sev | Finding | Status |
|---|---|---|---|
| S1 | High | The `out` and `company` shares are exported to the whole home ULA, writable via AUTH_SYS as uid 2048: any host can change the IBAN on every invoice or tamper with the ledger. Bank-detail changes are never checked. | ☐ Restrict the exports to the three node addresses plus the admin host. Add a check that refuses or alerts when `company.bank` differs from the last issued snapshot |
| S2 | Med | `encryption: starttls` was not enforced; `net/smtp` used STARTTLS only if offered. | ✅ The relay must offer STARTTLS; `TestSendInsistsOnSTARTTLS` |
| S3 | Med | SMTP connect and I/O had no timeouts. | ✅ 30 s dial, 2 min session; `TestSendTimesOut` |
| S4 | Low | Chrome runs with `--no-sandbox` and full network access; SECURITY.md said otherwise. | ◐ SECURITY.md corrected. Chrome now renders offline: it gets a closed proxy without the loopback exception, so a template, a logo or an injected image can neither leave the host nor reach a service on it; `INVOICE_CHROME_ALLOW_NETWORK=1` opts back in for a custom template that needs a trusted server. `TestChromeRendersOffline` (a probe server must see no request) and `TestChromeCanBeAllowedTheNetwork` (the same probe does get one, so the first cannot pass vacuously); the container renders and its PDF validates. ☐ Still open, in the cluster repo: a NetworkPolicy that allows only SMTP and Paperless — the second, independent layer — and `--no-sandbox` on hosts that forbid user namespaces |
| S5 | Low | The mail template path was built from an unchecked language value (`../../x`). | ✅ `languagePattern` before the path; `TestCLIMailLanguageNeverBecomesAPath` |
| S6 | Low | Delivery log lines printed customer, cc and bcc addresses into VictoriaLogs. | ◐ Logs show counts only. ☐ The ledger keeps recipients and Message-IDs forever: decide a retention/redaction policy (N4) |
| S7 | Low | Mutable `latest`, provenance never verified, base images not pinned by digest. | ◐ The base images are pinned by the digest of their multi-arch index (`golang:1.26-alpine@sha256:…`, `alpine:3.22@sha256:…`); Dependabot's docker ecosystem bumps tag and digest together. The pinned Dockerfile was built with podman, the container renders with Alpine's Chromium and the PDF validates. ☐ Deploy by digest (Flux image automation, cluster repo) and verify the attestations before deploying |
| S8 | Low | Customer files skipped the 5 MiB limit promised by SECURITY.md. | ✅ `loadCustomerFile` goes through `loadConfigFile`; `TestResolveReferencedFilesAreSizeLimited` |

## Found during the rework

| ID | Item |
|---|---|
| N1 | ✅ `internal/config/archive.go` (and its test) was dead code since the ledger replaced it; deleted (B17) |
| N2 | Mail delivery is at-least-once: if the relay accepts the message but writing `.delivered` fails, the next run mails it again. This cannot be exactly-once over SMTP; document it, and consider a `sending` marker plus an operator review path |
| N3 | `issue --pending` can mail many documents at once. Consider a confirmation threshold, or requiring `--dry-run` first in the docs (already recommended there) |
| N4 | The ledger stores recipient addresses and Message-IDs. Define retention (e.g. keep the Message-ID, drop addresses after a while) and make `ledger` not print them |
| N5 | The recurring test definition `demmer-jochen-test-recurring` (`every: day`, `mail: true`) bills and mails daily until `schedule.end` is set and approved |
| N6 | Offer conversion matches offered prices by `product_ref`, falling back to description. A product renamed after the offer falls back to the catalogue price; consider matching only by ref and warning when there is none |
| N7 | ✅ Preview writes a `_factur-x.xml` sidecar next to the PDF, but the XML is not embedded, so a preview cannot be validated as a hybrid document; the A8 gate validates the sidecar of a preview on its own |
| N8 | A TOML definition cannot reference a customer file: `customer = "acme"` fails with "expected table but found string", because `Customer` has a YAML unmarshaler only — the same gap `MailRequest` had (B13). Add `Customer.UnmarshalTOML` (a string is the reference, a table is inline; `decodeTOMLTable` does the strict part), or document TOML definitions as inline-only. The README does not mention TOML at all. Found while testing B13 |
| N9 | ✅ The B8 fix lived in the YAML unmarshaler of `Item` only: in a TOML definition an explicit `price = 0` / `quantity = 0` on a product item was silently billed at the product price / 1 — a wrong amount without an error. `Item.UnmarshalTOML` records them like YAML does and checks the keys. `TestResolveExplicitZeroInTOML`, `TestTOMLItemKeepsAllFields`. Found while testing B13; with it every custom YAML unmarshaler (`MailRequest`, `Item`, `Customer`, `DocNumber`) has been compared against TOML — only `Customer` (N8) is left |
| N10 | The one warning the A8 gate shows: PEPPOL-EN16931-R008, "must not contain empty elements", for the empty `<ram:ApplicableHeaderTradeDelivery/>` that is written when every item has a date of service (the invoice period BG-14 then carries the time of supply). Mustang calls it "still status warning" and Factur-X does not care, but a PEPPOL network or a stricter validator may refuse it. The element is mandatory, so the options are a `ShipToTradeParty` (the buyer) or an `OccurrenceDateTime` (the last service date) — both state something the definition did not say |
| N11 | `country` (company and customer) must be an ISO 3166-1 alpha-2 code, but only its presence is checked. `country: Germany` passes `issue --dry-run`, prints GERMANY on the PDF (the name lookup falls back to the upper-cased value) and writes `<ram:CountryID>GERMANY</ram:CountryID>` into the e-invoice, which Mustang rejects (FX-SCH-A-000495, not an allowed country code); `issue` would claim the number for it. Check the shape (two letters, ideally the ISO list) in `validateDocument`, before the claim, and point to `country_name` for a printed name. Found 2026-12-10 while answering a question |

## Wanted

| ID | Item |
|---|---|
| F1 | ✅ An EPC QR code (GiroCode) in every invoice, so that the customer scans it with a banking app instead of typing IBAN, amount and reference. `internal/epcqr` builds the EPC069-12 payload (version 002, so the BIC is optional): `company.bank` (IBAN, BIC, `account_holder`, else `company.name`), the gross total in EUR and "Rechnung inv-2026-001" as the remittance text; the name is shortened if the payload would exceed the 331 bytes of version 13. It is encoded at level M (`github.com/boombuler/barcode`) and drawn as vector graphics in both renderers, 30 mm with the quiet zone, at the left of the totals box: there a one-page invoice holds as many line items as without the code in Chrome (11) and one fewer in fpdf (16 of 17) — under the totals the code had cost 3 and 4 and left the payment sentence alone on a second page. Only an invoice in EUR with an amount due and not `status: PAID` gets one; `epc_qr: false` opts out in `company.yaml` or a definition; a missing or mistyped IBAN or a malformed BIC prints a note instead. Every fixture of the A8 gate, a preview and 58 documents whose totals land at every height of pages 1 and 2 decode (ZXing and zbar) to the printed IBAN, total and number, in both renderers; the Mustang gate stays valid. `TestPayloadFollowsTheSpecification`, `TestNormalizeIBAN`, `TestForInvoiceKnowsWhenThereIsNoCode`, `TestMatrixIsTheOneThatWasScanned` (the decoded matrix, pinned by hash), `TestGenerateDrawsTheEPCQRCode`, `TestSVGDrawsTheModulesOfTheCode`, `TestDefaultTemplatePlacesTheEPCQRCode`, `TestCLIIssuedInvoicesCarryTheEPCQRCode`, `TestCLIEPCQRNote` |

## Reproducing

The review's probes were ad-hoc; every fixed finding now has a permanent
test (`go test ./...`, `go test -race ./...`), named in its row above.
The open ones have no probe to run: S1, S4 and S7 are cluster and
supply-chain settings, A9 is design work, N8 is a TOML definition with
`customer = "acme"`, and N11 a customer file with `country: Germany`.


## Where things are

- Design and semantics: `docs/design/issuing.md`
- Ledger: `internal/ledger/`
- Issue steps and commands: `cmd/invoice/issue.go`, `run.go`,
  `ledgercmd.go`
- Cluster side: `k8s/invoice.sh`, `k8s/README.md`
- Deployment (out volume, migration): the cluster repo's
  `bases/invoice-generator/README.md`
