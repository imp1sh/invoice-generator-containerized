#!/usr/bin/env bash
# Validates the e-invoices the tool produces against the official rules —
# the Factur-X / EN 16931 schema and schematron, and PDF/A-3 (veraPDF) —
# with the Mustang validator.
#
#   scripts/validate-einvoices.sh [path/to/invoice]
#
# It issues the fixture documents of testdata/einvoice with every renderer
# that is available, the built-in one and Chrome, plus a preview of one of
# them (whose XML sidecar is not embedded anywhere), and fails when the
# validator finds any of them invalid. Warnings and notices do not fail
# it: PEPPOL-EN16931-R008 (the empty ApplicableHeaderTradeDelivery of an
# invoice whose items are all dated) is a known warning, and the notices
# are XRechnung rules for German public authorities, not Factur-X BASIC.
# The binary is built from the checkout unless one is given.
#
# Each document is validated on its own and the verdict is read from the
# report: Mustang's exit code only reflects the XML, and even its overall
# summary says "valid" for a PDF that violates PDF/A (found by breaking
# the PDF/A output intent on purpose).
#
# Needs Java 11 or newer, curl, and network access once, for the validator
# (version and SHA-256 are pinned below; MUSTANG_JAR=<path> uses a copy you
# already have, and checks it against the checksum too). INVOICE_CHROME
# names the Chrome to use; without it a Chrome or Chromium on the PATH is
# taken, and REQUIRE_CHROME=1 turns "no Chrome" into an error (CI).
set -euo pipefail

# Bump both together: the SHA-256 of
# https://repo1.maven.org/maven2/org/mustangproject/Mustang-CLI/<version>/
# (scripts/check-validator-fresh.sh reminds you when a newer one is out).
MUSTANG_VERSION=2.26.0
MUSTANG_SHA256=42d7868cb68264874a7b8cab4c3587b03b23ccc7cd72373da917f66758bb9736

# The fixtures issue 7 invoices per renderer (and one offer, which carries
# no e-invoice); the check below keeps a change to them from silently
# validating less.
EXPECTED_INVOICES=7

root=$(cd "$(dirname "$0")/.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

die() {
  echo "error: $*" >&2
  exit 1
}

command -v java >/dev/null 2>&1 || die "Java 11 or newer is needed for the validator"
java_major=$(java -version 2>&1 | sed -n '1s/.*version "\([0-9]*\).*/\1/p')
[[ ${java_major:-0} -ge 11 ]] || die "Java 11 or newer is needed, found: $(java -version 2>&1 | head -n 1)"

bin=${1:-}
if [[ -z $bin ]]; then
  echo "Building the invoice binary"
  (cd "$root" && go build -o "$work/invoice" ./cmd/invoice)
  bin=$work/invoice
fi
[[ -x $bin ]] || die "$bin is not an executable"
bin=$(readlink -f "$bin")

jar=${MUSTANG_JAR:-$work/Mustang-CLI-$MUSTANG_VERSION.jar}
if [[ ! -f $jar ]]; then
  echo "Downloading Mustang-CLI $MUSTANG_VERSION"
  curl -fsSL --retry 3 --retry-delay 2 -o "$jar" \
    "https://repo1.maven.org/maven2/org/mustangproject/Mustang-CLI/$MUSTANG_VERSION/Mustang-CLI-$MUSTANG_VERSION.jar"
fi
printf '%s  %s\n' "$MUSTANG_SHA256" "$jar" | sha256sum --check --quiet - ||
  die "the validator jar does not match the pinned SHA-256 of Mustang-CLI $MUSTANG_VERSION"

chrome=${INVOICE_CHROME:-}
if [[ -z $chrome ]]; then
  for candidate in google-chrome-stable google-chrome chromium chromium-browser; do
    if command -v "$candidate" >/dev/null 2>&1; then
      chrome=$(command -v "$candidate")
      break
    fi
  done
fi

# Everything to validate is collected here, named by renderer: the issued
# PDFs (each carries its XML, byte for byte the sidecar) and the preview
# sidecar, which no PDF carries.
validate_dir=$work/validate
mkdir -p "$validate_dir"

# issue_fixtures <name> [flag...]: issue the fixtures with one renderer and
# collect what is to be validated.
issue_fixtures() {
  local name=$1
  shift
  local volume=$work/$name/volume out=$work/$name/volume/out
  mkdir -p "$work/$name/cwd"
  cp -R "$root/testdata/einvoice" "$volume"
  mkdir -p "$out"

  echo "== $name: issuing the fixtures"
  (
    cd "$work/$name/cwd"
    export INVOICE_DATA_DIR=$volume
    "$bin" issue "$@" standard period undated reverse-charge exempt credit-and-subcent relaunch
    # The offer is issued; without "kind: offer" the same definition is
    # the invoice for it.
    sed -i '/^kind: offer$/d' "$volume/invoices/relaunch.yaml"
    "$bin" issue "$@" relaunch
    "$bin" preview "$@" standard
  )

  local sidecars=("$out"/*_factur-x.xml) xml stem
  [[ -e ${sidecars[0]} && ${#sidecars[@]} -eq $EXPECTED_INVOICES ]] ||
    die "$name: expected $EXPECTED_INVOICES e-invoices, found ${#sidecars[@]} (see EXPECTED_INVOICES)"
  for xml in "${sidecars[@]}"; do
    stem=${xml%_factur-x.xml}
    cp "$stem.pdf" "$validate_dir/$name-$(basename "$stem").pdf"
  done
  cp "$out/preview/standard_factur-x.xml" "$validate_dir/$name-preview_factur-x.xml"
}

issue_fixtures fpdf -fpdf
if [[ -n $chrome ]]; then
  INVOICE_CHROME=$chrome issue_fixtures chrome
elif [[ ${REQUIRE_CHROME:-} == 1 ]]; then
  die "REQUIRE_CHROME=1, but there is no Chrome (set INVOICE_CHROME)"
else
  echo "== no Chrome found: only the built-in renderer is validated"
fi

report=$work/mustang.out

# check <file>: validate one document; the report stays in $report. It
# passes when the report is complete (it has a verdict) and none of its
# summaries says "invalid" — the PDF part, the XML part and the overall one.
check() {
  (cd "$work" && java -jar "$jar" --disable-file-logging --action validate --no-notices --source "$1") \
    >"$report" 2>/dev/null || true
  grep -q 'status="valid"' "$report" && ! grep -q 'status="invalid"' "$report"
}

files=("$validate_dir"/*)
echo "== validating ${#files[@]} documents with Mustang-CLI $MUSTANG_VERSION"
invalid=0
for file in "${files[@]}"; do
  if check "$file"; then
    echo "valid:   $(basename "$file")"
  else
    invalid=$((invalid + 1))
    echo "INVALID: $(basename "$file")" >&2
    # PDF/A: the violated clauses; XML: the messages of every error.
    grep -o 'clause=[0-9.]*, testNumber=[0-9]*\], status=failed, message=[^]]*' "$report" | cut -c1-300 | sed 's/^/  - PDF\/A /' >&2 || true
    grep '<error' "$report" | sed -E 's/^ *<error( [a-z]+="[^"]*")*>/  - /; s#</error> *$##' >&2 || true
    [[ -s $report ]] || echo "  - the validator produced no report" >&2
  fi
done
[[ $invalid -eq 0 ]] || die "$invalid of ${#files[@]} documents are invalid"
echo "All ${#files[@]} documents are valid."
