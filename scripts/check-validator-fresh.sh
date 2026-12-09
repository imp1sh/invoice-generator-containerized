#!/usr/bin/env bash
# Fails if the Mustang validator pinned in scripts/validate-einvoices.sh is
# not the newest release on Maven Central. Dependabot cannot bump a jar
# that is downloaded by a script, so this scheduled check is the reminder
# (like check-deps-fresh.sh it blocks nothing: see deps.yml).
set -euo pipefail

cd "$(dirname "$0")/.."

pinned=$(sed -n 's/^MUSTANG_VERSION=\(.*\)$/\1/p' scripts/validate-einvoices.sh)
[[ -n $pinned ]] || {
  echo "no MUSTANG_VERSION in scripts/validate-einvoices.sh" >&2
  exit 1
}

# No error suppression: a failed lookup must fail the check instead of
# reporting "current". Only plain x.y.z releases count.
metadata=$(curl -fsSL --retry 3 --retry-delay 2 \
  https://repo1.maven.org/maven2/org/mustangproject/Mustang-CLI/maven-metadata.xml)
latest=$(sed -n 's|.*<version>\(.*\)</version>.*|\1|p' <<<"$metadata" |
  grep -E '^[0-9]+\.[0-9]+\.[0-9]+$' | sort -V | tail -n 1)
[[ -n $latest ]] || {
  echo "no release found in the Maven Central metadata" >&2
  exit 1
}

if [[ $pinned != "$latest" ]]; then
  echo "Mustang-CLI $pinned is pinned in scripts/validate-einvoices.sh, but $latest is out."
  echo "Bump MUSTANG_VERSION and MUSTANG_SHA256 together and run scripts/validate-einvoices.sh."
  exit 1
fi

echo "Mustang-CLI $pinned is the newest release."
