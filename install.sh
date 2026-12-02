#!/bin/sh
# Terrace installer — downloads a prebuilt GitHub Release archive,
# verifies its SHA256 checksum against SHA256SUMS.txt, and installs `terrace`.
#
# Usage:
#   curl -fsSL https://raw.githubusercontent.com/lyu-xg/terrace/main/install.sh | sh
#
# Environment overrides:
#   TERRACE_VERSION      Release tag to install (e.g. v1.0.1; default: latest)
#   TERRACE_INSTALL_DIR  Destination directory (default: $HOME/.local/bin)
#   TERRACE_REPO         GitHub repository (default: lyu-xg/terrace)
#   TERRACE_BASE_URL     Override release host URL (for mirrors or offline tests)

set -eu

REPO="${TERRACE_REPO:-lyu-xg/terrace}"
INSTALL_DIR="${TERRACE_INSTALL_DIR:-${HOME:-}/.local/bin}"
REQUESTED_VERSION="${TERRACE_VERSION:-}"
BASE_URL="${TERRACE_BASE_URL:-}"
TMP_DIR=""
STAGED_BIN=""

say() {
  printf '%s\n' "$*"
}

die() {
  printf 'terrace install: %s\n' "$*" >&2
  exit 1
}

cleanup() {
  if [ -n "$STAGED_BIN" ] && [ -e "$STAGED_BIN" ]; then
    rm -f "$STAGED_BIN" 2>/dev/null || true
  fi
  if [ -n "$TMP_DIR" ] && [ -d "$TMP_DIR" ]; then
    rm -rf "$TMP_DIR" 2>/dev/null || true
  fi
}

trap cleanup EXIT INT TERM HUP

detect_os() {
  _os=$(uname -s 2>/dev/null || true)
  case "$_os" in
    Linux) printf 'linux\n' ;;
    Darwin) printf 'darwin\n' ;;
    *) die "unsupported operating system '${_os:-unknown}' (prebuilt binaries are available for Linux and macOS)" ;;
  esac
}

detect_arch() {
  _arch=$(uname -m 2>/dev/null || true)
  case "$_arch" in
    x86_64|amd64) printf 'amd64\n' ;;
    aarch64|arm64) printf 'arm64\n' ;;
    *) die "unsupported CPU architecture '${_arch:-unknown}' (prebuilt binaries are available for amd64 and arm64)" ;;
  esac
}

validate_repo() {
  case "$1" in
    */*)
      _owner="${1%%/*}"
      _name="${1#*/}"
      case "$_name" in
        */*) die "invalid TERRACE_REPO '$1' (expected owner/repo)" ;;
      esac
      if [ -z "$_owner" ] || [ -z "$_name" ]; then
        die "invalid TERRACE_REPO '$1' (expected owner/repo)"
      fi
      case "$_owner$_name" in
        *[!A-Za-z0-9._-]*) die "invalid TERRACE_REPO '$1' (expected owner/repo)" ;;
      esac
      ;;
    *) die "invalid TERRACE_REPO '$1' (expected owner/repo)" ;;
  esac
}

normalize_version() {
  case "$1" in
    ""|latest)
      printf '\n'
      return 0
      ;;
    v*)
      _ver="$1"
      ;;
    *)
      _ver="v$1"
      ;;
  esac
  case "$_ver" in
    v*[!A-Za-z0-9._-]*|v|*..*|v-*)
      die "invalid TERRACE_VERSION '$1'"
      ;;
  esac
  printf '%s\n' "$_ver"
}

download() {
  _url="$1"
  _dest="$2"
  if command -v curl >/dev/null 2>&1; then
    case "$_url" in
      https://*)
        curl -fsSL --proto '=https' --tlsv1.2 -o "$_dest" "$_url"
        ;;
      http://*)
        curl -fsSL --proto '=http,https' -o "$_dest" "$_url"
        ;;
      *)
        die "unsupported download URL '$_url'"
        ;;
    esac
  elif command -v wget >/dev/null 2>&1; then
    case "$_url" in
      https://*|http://*)
        wget -q -O "$_dest" "$_url"
        ;;
      *)
        die "unsupported download URL '$_url'"
        ;;
    esac
  else
    die "curl or wget is required to download Terrace"
  fi
}

sha256_file() {
  _file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$_file" | awk '{print tolower($1)}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$_file" | awk '{print tolower($1)}'
  else
    die "sha256sum or shasum is required to verify the download checksum"
  fi
}

resolve_checksum_entry() {
  _sums_file="$1"
  _os="$2"
  _arch="$3"
  _pinned_ver="$4"
  tr -d '\r' < "$_sums_file" | awk -v os="$_os" -v arch="$_arch" -v ver="$_pinned_ver" '
    NF >= 2 {
      hash = tolower($1)
      name = $2
      sub(/^\*/, "", name)
      sub(/^\.\//, "", name)
      if (ver != "") {
        target = "terrace_" ver "_" os "_" arch ".tar.gz"
        if (name == target) {
          count++
          found_hash = hash
          found_name = name
        }
      } else {
        prefix = "terrace_"
        suffix = "_" os "_" arch ".tar.gz"
        if (index(name, prefix) == 1 && length(name) > length(prefix) + length(suffix) &&
            substr(name, length(name) - length(suffix) + 1) == suffix) {
          v = substr(name, length(prefix) + 1, length(name) - length(prefix) - length(suffix))
          if (v ~ /^v[0-9][0-9A-Za-z._-]*$/) {
            count++
            found_hash = hash
            found_name = name
          }
        }
      }
    }
    END {
      if (count == 1) {
        printf "%s %s\n", found_hash, found_name
      } else if (count > 1) {
        exit 2
      } else {
        exit 3
      }
    }
  '
}

main() {
  validate_repo "$REPO"
  if [ -z "$INSTALL_DIR" ] || [ "$INSTALL_DIR" = "/.local/bin" ]; then
    die "unable to determine install directory; set TERRACE_INSTALL_DIR"
  fi
  if [ "$INSTALL_DIR" != "/" ]; then
    INSTALL_DIR=$(printf '%s' "$INSTALL_DIR" | sed 's:/*$::')
  fi
  command -v tar >/dev/null 2>&1 || die "tar is required to extract the Terrace archive"
  command -v awk >/dev/null 2>&1 || die "awk is required to parse SHA256SUMS.txt"

  OS=$(detect_os)
  ARCH=$(detect_arch)
  VERSION=$(normalize_version "$REQUESTED_VERSION")

  if [ -n "$BASE_URL" ]; then
    BASE_URL=$(printf '%s' "$BASE_URL" | sed 's:/*$::')
  else
    BASE_URL="https://github.com/${REPO}"
  fi

  _tmp_root="${TMPDIR:-/tmp}"
  _tmp_root="${_tmp_root%/}"
  TMP_DIR=$(mktemp -d "${_tmp_root:-/tmp}/terrace-install.XXXXXX")

  if [ -n "$VERSION" ]; then
    SUMS_URL="${BASE_URL}/releases/download/${VERSION}/SHA256SUMS.txt"
  else
    SUMS_URL="${BASE_URL}/releases/latest/download/SHA256SUMS.txt"
  fi

  SUMS_FILE="${TMP_DIR}/SHA256SUMS.txt"
  say "Fetching checksums from ${SUMS_URL}..."
  download "$SUMS_URL" "$SUMS_FILE" || die "failed to download ${SUMS_URL}"

  ENTRY=$(resolve_checksum_entry "$SUMS_FILE" "$OS" "$ARCH" "$VERSION") || {
    _rc=$?
    if [ "$_rc" -eq 2 ]; then
      die "multiple matching archives found in SHA256SUMS.txt for ${OS}/${ARCH}"
    fi
    if [ -n "$VERSION" ]; then
      die "no checksum entry found in SHA256SUMS.txt for terrace_${VERSION}_${OS}_${ARCH}.tar.gz"
    else
      die "no checksum entry found in SHA256SUMS.txt for ${OS}/${ARCH}"
    fi
  }

  EXPECTED_SHA="${ENTRY%% *}"
  ARCHIVE_NAME="${ENTRY#* }"

  case "$EXPECTED_SHA" in
    *[!0-9a-f]*) die "invalid SHA256 digest in SHA256SUMS.txt for ${ARCHIVE_NAME}" ;;
  esac
  if [ "${#EXPECTED_SHA}" -ne 64 ]; then
    die "invalid SHA256 digest length in SHA256SUMS.txt for ${ARCHIVE_NAME}"
  fi

  RESOLVED_VERSION="${ARCHIVE_NAME#terrace_}"
  RESOLVED_VERSION="${RESOLVED_VERSION%_${OS}_${ARCH}.tar.gz}"
  if [ -z "$VERSION" ]; then
    VERSION="$RESOLVED_VERSION"
  fi

  ARCHIVE_URL="${BASE_URL}/releases/download/${VERSION}/${ARCHIVE_NAME}"
  ARCHIVE_FILE="${TMP_DIR}/${ARCHIVE_NAME}"
  say "Downloading Terrace ${VERSION} (${OS}/${ARCH})..."
  download "$ARCHIVE_URL" "$ARCHIVE_FILE" || die "failed to download ${ARCHIVE_URL}"

  ACTUAL_SHA=$(sha256_file "$ARCHIVE_FILE")
  if [ "$ACTUAL_SHA" != "$EXPECTED_SHA" ]; then
    die "SHA256 mismatch for ${ARCHIVE_NAME} (expected ${EXPECTED_SHA}, got ${ACTUAL_SHA})"
  fi
  say "Verified SHA256 checksum."

  EXTRACT_DIR="${TMP_DIR}/extract"
  mkdir -p "$EXTRACT_DIR"
  tar -xzf "$ARCHIVE_FILE" -C "$EXTRACT_DIR" || die "failed to extract ${ARCHIVE_NAME}"
  if [ ! -f "${EXTRACT_DIR}/terrace" ] || [ -L "${EXTRACT_DIR}/terrace" ]; then
    die "archive ${ARCHIVE_NAME} does not contain a regular 'terrace' binary"
  fi

  mkdir -p "$INSTALL_DIR"
  STAGED_BIN="${INSTALL_DIR}/.terrace.install.$$"
  cp "${EXTRACT_DIR}/terrace" "$STAGED_BIN"
  chmod 0755 "$STAGED_BIN"
  mv -f "$STAGED_BIN" "${INSTALL_DIR}/terrace"
  STAGED_BIN=""

  INSTALLED_BIN="${INSTALL_DIR}/terrace"
  INSTALLED_VER=$("$INSTALLED_BIN" version 2>/dev/null || "$INSTALLED_BIN" --version 2>/dev/null || printf 'terrace %s\n' "$VERSION")
  say "Installed ${INSTALLED_VER} to ${INSTALLED_BIN}"

  case ":${PATH:-}:" in
    *":${INSTALL_DIR}:"*)
      say ""
      say "Next step:"
      say "  terrace serve"
      say "Then open http://127.0.0.1:8088/ in your browser."
      ;;
    *)
      say ""
      say "Note: ${INSTALL_DIR} is not currently on your PATH."
      say "Add it to your shell profile (~/.zshrc or ~/.bashrc), for example:"
      say "  export PATH=\"${INSTALL_DIR}:\$PATH\""
      say ""
      say "Next step:"
      say "  ${INSTALLED_BIN} serve"
      say "Then open http://127.0.0.1:8088/ in your browser."
      ;;
  esac
}

main "$@"
