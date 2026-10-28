#!/usr/bin/env bash
# MM bundle packager -- source-only zip distribution, built strictly from
# the pinned upstream gdx-go-sdk commit recorded in sdk/UPSTREAM_REF.
#
# What this script does:
#   1. Reads the pinned upstream ref from sdk/UPSTREAM_REF.
#   2. Resolves the upstream source tree:
#        - If $UPSTREAM_SRC is set, use that directory (CI / explicit local
#          checkout).
#        - Else if a sibling ../gdx-go-sdk exists, use that.
#        - Else clone godark/gdx-go-sdk@<pinned-ref> from GitLab into a temp dir.
#   3. Verifies the resolved upstream is at exactly the pinned ref.
#   4. Parity check: vendored sdk/ must match $UPSTREAM_SRC for every Go
#      source file the bundle ships (excluding *_test.go, .git/, .github/,
#      scripts/, gdx-proto/, README.md, CHANGELOG.md, SECURITY.md,
#      .env*, examples/, testdata/ -- the same exclusions refresh_sdk.sh
#      enforces). Drift here means somebody hand-edited the vendored copy
#      or forgot to bump UPSTREAM_REF after a refresh -- fail loudly.
#   5. Stages example sources + vendored sdk/ + top-level go.mod / go.sum +
#      recipient docs from bundle/, then zips them. Recipients run
#      `go build ./examples/...` from the unzipped bundle to produce the
#      example binaries on their platform.
#
# Output layout (mirrors the cpp / python bundle shape; `sdk/` is the Go-
# equivalent of cpp's `lib/libgodark.a + include/` -- the importable package
# source only, no upstream repo docs / tests / examples). The bundle is
# platform-agnostic; consumers can build on any OS/arch Go supports:
#
#   <DIST_NAME>/
#   |-- go.mod                     (workspace; godark = ./sdk)
#   |-- go.sum
#   |-- .env.example               (bundle template; tuned for the examples here)
#   |-- README.md                  (from bundle/README.md)
#   |-- SDK_REFERENCE.md           (from bundle/SDK_REFERENCE.md)
#   |-- examples/
#   |   |-- quickstart/main.go
#   |   |-- full_trader_example/main.go
#   |   `-- internal/envloader/envloader.go
#   `-- sdk/
#       |-- go.mod                 (godark module manifest)
#       |-- go.sum
#       |-- shared/symbols.json    (//go:embed asset)
#       |-- proto/...              (pre-generated bindings)
#       |-- internal/...           (private support packages)
#       `-- *.go                   (godark package source -- no tests, no docs)
#
# Usage:
#   bash scripts/package.sh                              # default: godark-go-sdk.zip
#   bash scripts/package.sh my-release-name
#   UPSTREAM_SRC=/path/to/gdx-go-sdk bash scripts/package.sh
set -euo pipefail

UPSTREAM_REPO="godark/gdx-go-sdk"
UPSTREAM_URL="${UPSTREAM_URL:-https://gitlab.prod-env.goquant.io/${UPSTREAM_REPO}.git}"

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/.." && pwd)"
DIST_NAME="${1:-godark-go-sdk}"

cd "$REPO_ROOT"

# ---- pre-flight ------------------------------------------------------------
if [[ ! -f "${REPO_ROOT}/sdk/UPSTREAM_REF" ]]; then
  echo "error: sdk/UPSTREAM_REF missing - run scripts/refresh_sdk.sh first" >&2
  exit 1
fi
PINNED_REF="$(tr -d '[:space:]' < "${REPO_ROOT}/sdk/UPSTREAM_REF")"
if [[ -z "$PINNED_REF" ]]; then
  echo "error: sdk/UPSTREAM_REF is empty" >&2
  exit 1
fi

for required in bundle/README.md bundle/SDK_REFERENCE.md bundle/go.mod \
                go.sum .env.example \
                examples/quickstart/main.go examples/full_trader_example/main.go \
                examples/rest_client_example/main.go \
                examples/internal/envloader/envloader.go; do
  if [[ ! -f "${REPO_ROOT}/${required}" ]]; then
    echo "error: required source file missing: ${required}" >&2
    exit 1
  fi
done
if ! command -v zip >/dev/null 2>&1 && ! command -v python3 >/dev/null 2>&1; then
  echo "error: packaging requires either 'zip' or 'python3'" >&2
  exit 1
fi

# ---- resolve upstream source tree -----------------------------------------
CLEANUP_UPSTREAM=false

if [[ -n "${UPSTREAM_SRC:-}" ]]; then
  echo "Using UPSTREAM_SRC=${UPSTREAM_SRC}"
elif git -C "${REPO_ROOT}/../gdx-go-sdk" rev-parse --git-dir >/dev/null 2>&1; then
  UPSTREAM_SRC="$(cd "${REPO_ROOT}/../gdx-go-sdk" && pwd)"
  echo "Using sibling upstream checkout: $UPSTREAM_SRC"
else
  CLEANUP_UPSTREAM=true
  UPSTREAM_SRC="$(mktemp -d)/gdx-go-sdk"
  echo "Cloning ${UPSTREAM_REPO}@${PINNED_REF} -> $UPSTREAM_SRC ..."
  git clone --quiet --filter=blob:none "${UPSTREAM_URL}" "$UPSTREAM_SRC"
  git -C "$UPSTREAM_SRC" checkout --quiet "$PINNED_REF"
fi

cleanup() {
  if [[ "$CLEANUP_UPSTREAM" == true && -n "${UPSTREAM_SRC:-}" ]]; then
    rm -rf "$(dirname "$UPSTREAM_SRC")"
  fi
}
trap cleanup EXIT

# ---- verify upstream is at the pinned ref ---------------------------------
if ! git -C "$UPSTREAM_SRC" rev-parse --git-dir >/dev/null 2>&1; then
  echo "error: '$UPSTREAM_SRC' is not a git checkout - cannot verify pin" >&2
  exit 1
fi
upstream_head_sha="$(git -C "$UPSTREAM_SRC" rev-parse HEAD)"
upstream_pin_sha="$(git -C "$UPSTREAM_SRC" rev-parse "$PINNED_REF" 2>/dev/null || true)"
if [[ -z "$upstream_pin_sha" ]]; then
  echo "error: pinned ref '$PINNED_REF' does not resolve in $UPSTREAM_SRC" >&2
  echo "       (try: git -C $UPSTREAM_SRC fetch --tags origin)" >&2
  exit 1
fi
if [[ "$upstream_head_sha" != "$upstream_pin_sha" ]]; then
  echo "error: upstream HEAD ($upstream_head_sha) does not match pinned ref" >&2
  echo "       sdk/UPSTREAM_REF=$PINNED_REF -> $upstream_pin_sha" >&2
  echo "       checkout the pinned ref before packaging:" >&2
  echo "         git -C $UPSTREAM_SRC checkout $PINNED_REF" >&2
  exit 1
fi
echo "Upstream verified at pin: $PINNED_REF ($upstream_head_sha)"

# ---- parity check: vendored sdk/ must match upstream  ---------------------
# Excludes mirror the rsync drops in refresh_sdk.sh. Vendored sdk/ ships
# only the importable Go package -- the equivalent of cpp's lib/.a +
# include/ -- not the upstream repo's docs / tests / in-repo examples.
PARITY_EXCLUDES=(
  --exclude='.git'
  --exclude='.github'
  --exclude='.gitlab-ci.yml'
  --exclude='scripts'
  --exclude='gdx-proto'
  --exclude='.gitmodules'
  --exclude='.gitignore'
  --exclude='README.md'
  --exclude='CHANGELOG.md'
  --exclude='SECURITY.md'
  --exclude='.env'
  --exclude='.env.example'
  --exclude='.env.*'
  --exclude='examples'
  --exclude='testdata'
  --exclude='*_test.go'
  --exclude='UPSTREAM_REF'
)
if ! diff -r --brief "${PARITY_EXCLUDES[@]}" \
       "$UPSTREAM_SRC" "$REPO_ROOT/sdk" >/dev/null; then
  echo
  echo "error: vendored sdk/ has drifted from upstream $PINNED_REF:" >&2
  diff -r --brief "${PARITY_EXCLUDES[@]}" \
       "$UPSTREAM_SRC" "$REPO_ROOT/sdk" >&2 || true
  echo >&2
  echo "  fix: bash scripts/refresh_sdk.sh $UPSTREAM_SRC && git add sdk/ && git commit" >&2
  exit 1
fi
echo "Parity check passed: sdk/ matches $UPSTREAM_SRC"

# ---- stage ----------------------------------------------------------------
# This bundle is source-only: recipients build the example binaries on
# their own platform with `go build ./examples/...`. No prebuilt binaries
# are shipped, which keeps the artifact platform-agnostic (works on every
# OS/arch Go supports) and aligns with the python / cpp / java / rust
# bundles in this family.
STAGING_DIR="$(mktemp -d)"
DEST="$STAGING_DIR/$DIST_NAME"
mkdir -p "$DEST"

echo "Staging distribution at $DEST ..."
mkdir -p "$DEST/examples/quickstart" "$DEST/examples/full_trader_example" \
         "$DEST/examples/rest_client_example" \
         "$DEST/examples/internal/envloader" "$DEST/sdk"

# Recipient docs come from bundle/, never from the repo-root copies.
cp "${REPO_ROOT}/.env.example"                "$DEST/.env.example"
cp "${REPO_ROOT}/bundle/README.md"            "$DEST/README.md"
cp "${REPO_ROOT}/bundle/SDK_REFERENCE.md"     "$DEST/SDK_REFERENCE.md"

# Top-level go.mod / go.sum so `cd <bundle> && go build ./examples/...`
# resolves the bundled godark via the `replace` directive.
cp "${REPO_ROOT}/bundle/go.mod"               "$DEST/go.mod"
cp "${REPO_ROOT}/go.sum"                      "$DEST/go.sum"

# Example sources — rewrite the examples module import path for recipients.
rewrite_example() {
  sed 's|gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/examples|godark-examples/examples|g' \
    "$1" > "$2"
}
rewrite_example "${REPO_ROOT}/examples/quickstart/main.go" \
  "$DEST/examples/quickstart/main.go"
rewrite_example "${REPO_ROOT}/examples/full_trader_example/main.go" \
  "$DEST/examples/full_trader_example/main.go"
rewrite_example "${REPO_ROOT}/examples/rest_client_example/main.go" \
  "$DEST/examples/rest_client_example/main.go"
cp "${REPO_ROOT}/examples/internal/envloader/envloader.go" \
  "$DEST/examples/internal/envloader/envloader.go"

# Bundled godark module — mirror of $REPO_ROOT/sdk/ minus maintainer pin.
cp -a "${REPO_ROOT}/sdk/." "$DEST/sdk/"
rm -f "$DEST/sdk/UPSTREAM_REF"
sed -i 's/list in sync with `gdx-protocol`/list mirrors the canonical protocol schema/' \
  "$DEST/sdk/order_error_code.go"

# ---- zip ------------------------------------------------------------------
ARCHIVE="$REPO_ROOT/${DIST_NAME}.zip"
rm -f "$ARCHIVE"
if command -v zip >/dev/null 2>&1; then
  ( cd "$STAGING_DIR" && zip -qr "$ARCHIVE" "$DIST_NAME" )
else
  ( cd "$STAGING_DIR" && python3 -m zipfile -c "$ARCHIVE" "$DIST_NAME" )
fi
rm -rf "$STAGING_DIR"

# ---- post-flight assertions ----------------------------------------------
echo
echo "Package created: $ARCHIVE"
LISTING="$(unzip -l "$ARCHIVE")"
echo "$LISTING"

# Recipient contract: no maintainer-only directories must leak at the
# bundle root.
if echo "$LISTING" | grep -E "${DIST_NAME}/(scripts|build|bundle|\.git|\.github)/" >/dev/null; then
  echo "error: bundle contains forbidden internal directory" >&2
  exit 1
fi

# Recipient contract: sdk/ ships only the importable Go package, not the
# upstream repo's docs / examples / VCS / CI cruft. Any of these creeping
# back in means refresh_sdk.sh's rsync excludes drifted.
FORBIDDEN_SDK=(
  "sdk/README\\.md"
  "sdk/CHANGELOG\\.md"
  "sdk/SECURITY\\.md"
  "sdk/\\.env([. ]|$)"
  "sdk/examples/"
  "sdk/scripts/"
  "sdk/\\.github/"
  "sdk/\\.gitignore"
  "sdk/\\.gitmodules"
  "sdk/testdata/"
  "sdk/.*_test\\.go"
)
for f in "${FORBIDDEN_SDK[@]}"; do
  if echo "$LISTING" | grep -E "${DIST_NAME}/${f}" >/dev/null; then
    echo "error: vendored sdk/ contains forbidden upstream cruft matching: ${f}" >&2
    echo "       (refresh_sdk.sh excludes must keep this out)" >&2
    exit 1
  fi
done
# Recipient contract: source-only bundle must NOT ship any binaries.
# sdk/LICENSE is the only allowed file without a source extension.
# (Catches accidental reintroduction of a `go build` step in CI.)
if echo "$LISTING" | awk 'NR>3 && $4!="" && $4 !~ /\/$/ && $4 !~ /\.(go|mod|sum|md|json|example)$/ && $4 !~ /\/sdk\/LICENSE$/ {print}' | grep -v "${DIST_NAME}/$" >/dev/null; then
  echo "error: bundle contains non-source artifacts (binaries or unexpected files):" >&2
  echo "$LISTING" | awk 'NR>3 && $4!="" && $4 !~ /\/$/ && $4 !~ /\.(go|mod|sum|md|json|example)$/ && $4 !~ /\/sdk\/LICENSE$/ {print "  " $4}' >&2
  exit 1
fi

if echo "$LISTING" | grep -E "${DIST_NAME}/(sdk/UPSTREAM_REF|/\\.env$)" >/dev/null; then
  echo "error: bundle contains maintainer-only metadata or .env" >&2
  exit 1
fi

# Every required path must be present.
for required in \
  "${DIST_NAME}/README\\.md" \
  "${DIST_NAME}/SDK_REFERENCE\\.md" \
  "${DIST_NAME}/go\\.mod" \
  "${DIST_NAME}/go\\.sum" \
  "${DIST_NAME}/\\.env\\.example" \
  "${DIST_NAME}/examples/quickstart/main\\.go" \
  "${DIST_NAME}/examples/full_trader_example/main\\.go" \
  "${DIST_NAME}/examples/rest_client_example/main\\.go" \
  "${DIST_NAME}/examples/internal/envloader/envloader\\.go" \
  "${DIST_NAME}/sdk/go\\.mod" \
  "${DIST_NAME}/sdk/go\\.sum" \
  "${DIST_NAME}/sdk/client\\.go"; do
  if ! echo "$LISTING" | grep -E "${required}" >/dev/null; then
    echo "error: bundle missing required entry: ${required}" >&2
    exit 1
  fi
done

echo
echo "bundle-shape assertion: PASSED"

# Must NOT leak internal repo names or maintainer markers into recipient docs.
# The public module path is the one allowed mention of this repository.
SDK_MODULE_PATH="gitlab.prod-env.goquant.io/godark/gdx-go-sdk-examples/sdk"
if unzip -p "$ARCHIVE" \
    "${DIST_NAME}/README.md" \
    "${DIST_NAME}/SDK_REFERENCE.md" \
    "${DIST_NAME}/.env.example" 2>/dev/null | strings | sed "s#${SDK_MODULE_PATH}##g" | grep -qiE \
  'gdx-go-sdk-examples|UPSTREAM_REF|refresh_sdk|package\.sh|\bvendored\b|gdx-proto'; then
  echo "error: bundle docs contain internal repo references or maintainer markers" >&2
  exit 1
fi

echo "leak guard: PASSED"
echo "built from upstream:    ${UPSTREAM_REPO}@${PINNED_REF} (${upstream_head_sha})"
