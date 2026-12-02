#!/bin/sh
set -eu

# Installer for lg-cli (Looking Glass CLI client).
# Usage:
#   curl -fsSL https://as203038.github.io/looking-glass/install-cli.sh | sh
#   curl -fsSL https://as203038.github.io/looking-glass/install-cli.sh | sh -s -- --version v1.2.3

LG_RELEASE_BASE_URL="${LG_RELEASE_BASE_URL:-https://github.com/AS203038/looking-glass/releases}"
LG_VERSION="${LG_VERSION:-}"
LG_INSTALL_DIR="${LG_INSTALL_DIR:-}"
FORCE=0
QUIET=0

usage() {
	cat <<'EOF'
Install lg-cli (Looking Glass command-line client).

Usage:
  install-cli.sh [options]

Options:
  -v, --version <tag>   Install a specific release tag (default: latest)
  -d, --dir <path>      Destination directory (default: $XDG_BIN_HOME or ~/.local/bin, or /usr/local/bin for root)
      --system          Install into /usr/local/bin
  -f, --force           Reinstall even if the target version is already installed
  -q, --quiet           Suppress informational output
  -h, --help            Show this help message

Environment variables:
  LG_VERSION            Same as --version
  LG_INSTALL_DIR        Same as --dir
  XDG_BIN_HOME          Fallback user bin directory when --dir / LG_INSTALL_DIR is unset
EOF
}

log() {
	if [ "$QUIET" -eq 0 ]; then
		printf '%s\n' "$*"
	fi
}

err() {
	printf 'Error: %s\n' "$*" >&2
}

need_cmd() {
	if ! command -v "$1" >/dev/null 2>&1; then
		err "required command not found: $1"
		exit 1
	fi
}

normalize_tag() {
	t="$1"
	case "$t" in
	"")
		printf ''
		;;
	v*)
		printf '%s' "$t"
		;;
	V*)
		printf 'v%s' "${t#?}"
		;;
	*)
		printf 'v%s' "$t"
		;;
	esac
}

parse_args() {
	while [ "$#" -gt 0 ]; do
		case "$1" in
		-v | --version)
			if [ "$#" -lt 2 ]; then
				err "$1 requires an argument"
				exit 1
			fi
			LG_VERSION="$2"
			shift 2
			;;
		--version=*)
			LG_VERSION="${1#--version=}"
			shift
			;;
		-d | --dir)
			if [ "$#" -lt 2 ]; then
				err "$1 requires an argument"
				exit 1
			fi
			LG_INSTALL_DIR="$2"
			shift 2
			;;
		--dir=*)
			LG_INSTALL_DIR="${1#--dir=}"
			shift
			;;
		--system)
			LG_INSTALL_DIR="/usr/local/bin"
			shift
			;;
		-f | --force)
			FORCE=1
			shift
			;;
		-q | --quiet)
			QUIET=1
			shift
			;;
		-h | --help)
			usage
			exit 0
			;;
		*)
			err "unknown option: $1 (run with --help for usage)"
			exit 1
			;;
		esac
	done
}

detect_os() {
	os_raw="$(uname -s)"
	case "$os_raw" in
	Linux)
		printf 'linux'
		;;
	Darwin)
		printf 'darwin'
		;;
	MINGW* | MSYS* | CYGWIN* | Windows_NT)
		err "Windows is not supported by install-cli.sh; download the .zip archive from ${LG_RELEASE_BASE_URL}/latest"
		exit 1
		;;
	*)
		err "unsupported operating system: ${os_raw}"
		exit 1
		;;
	esac
}

detect_arch() {
	arch_raw="$(uname -m)"
	case "$arch_raw" in
	x86_64 | amd64)
		printf 'amd64'
		;;
	aarch64 | arm64)
		printf 'arm64'
		;;
	*)
		err "unsupported CPU architecture: ${arch_raw} (supported: amd64, arm64)"
		exit 1
		;;
	esac
}

resolve_latest_tag() {
	latest_url="${LG_RELEASE_BASE_URL%/}/latest"
	location=""

	if command -v curl >/dev/null 2>&1; then
		headers=""
		if ! headers="$(curl -fsS -I "$latest_url" 2>/dev/null)"; then
			headers="$(curl -fsS -D - -o /dev/null "$latest_url" 2>/dev/null || true)"
		fi
		location="$(printf '%s\n' "$headers" | tr -d '\r' | awk '/^[Ll][Oo][Cc][Aa][Tt][Ii][Oo][Nn]:[[:space:]]*/{sub(/^[^:]*:[[:space:]]*/, ""); print; exit}')"
	elif command -v wget >/dev/null 2>&1; then
		headers="$(wget -S -O /dev/null --max-redirect=0 "$latest_url" 2>&1 || true)"
		location="$(printf '%s\n' "$headers" | tr -d '\r' | awk '/^[[:space:]]*[Ll][Oo][Cc][Aa][Tt][Ii][Oo][Nn]:[[:space:]]*/{sub(/^[[:space:]]*[^:]*:[[:space:]]*/, ""); print; exit}')"
	else
		err "either curl or wget is required to download lg-cli"
		exit 1
	fi

	# Strip query/fragment if present and trailing slash, then extract tag after /tag/.
	location="${location%%\#*}"
	location="${location%%\?*}"
	location="${location%/}"
	case "$location" in
	*/tag/*)
		tag="${location##*/tag/}"
		;;
	*)
		tag=""
		;;
	esac

	case "$tag" in
	"" | */*)
		err "could not resolve latest release tag from ${latest_url}"
		exit 1
		;;
	esac
	printf '%s' "$tag"
}

download_file() {
	src_url="$1"
	dst_file="$2"
	if command -v curl >/dev/null 2>&1; then
		curl -fsSL -o "$dst_file" "$src_url"
	elif command -v wget >/dev/null 2>&1; then
		wget -q -O "$dst_file" "$src_url"
	else
		err "either curl or wget is required to download lg-cli"
		exit 1
	fi
}

compute_sha256() {
	target_file="$1"
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$target_file" | awk '{print $1}' | tr '[:upper:]' '[:lower:]'
	elif command -v shasum >/dev/null 2>&1; then
		shasum -a 256 "$target_file" | awk '{print $1}' | tr '[:upper:]' '[:lower:]'
	elif command -v openssl >/dev/null 2>&1; then
		openssl dgst -sha256 "$target_file" | awk '{print $NF}' | tr '[:upper:]' '[:lower:]'
	else
		err "no SHA-256 tool found (need sha256sum, shasum, or openssl)"
		exit 1
	fi
}

lookup_checksum() {
	checksum_file="$1"
	archive_name="$2"
	awk -v target="$archive_name" '
		{
			sub(/\r$/, "")
			if ($0 ~ /^[[:space:]]*$/ || $0 ~ /^[[:space:]]*#/) next
			file = $2
			sub(/^\*/, "", file)
			sub(/^\.\//, "", file)
			if (file == target) {
				print $1
				exit
			}
		}
	' "$checksum_file" | tr '[:upper:]' '[:lower:]'
}

print_path_hint() {
	dir="$1"
	case ":${PATH:-}:" in
	*":${dir}:"*)
		return 0
		;;
	esac

	shell_name="$(basename "${SHELL:-sh}")"
	log ""
	log "Note: ${dir} is not currently in your PATH."
	case "$shell_name" in
	fish)
		log "Add it with:"
		log "  fish_add_path ${dir}"
		;;
	zsh)
		log "Add it with:"
		log "  echo 'export PATH=\"${dir}:\$PATH\"' >> ~/.zshrc && export PATH=\"${dir}:\$PATH\""
		;;
	bash)
		log "Add it with:"
		log "  echo 'export PATH=\"${dir}:\$PATH\"' >> ~/.bashrc && export PATH=\"${dir}:\$PATH\""
		;;
	*)
		log "Add it with:"
		log "  export PATH=\"${dir}:\$PATH\""
		;;
	esac
}

TMP_DIR=""
TMP_BIN=""

cleanup() {
	if [ -n "$TMP_BIN" ] && [ -f "$TMP_BIN" ]; then
		rm -f "$TMP_BIN"
	fi
	if [ -n "$TMP_DIR" ] && [ -d "$TMP_DIR" ]; then
		rm -rf "$TMP_DIR"
	fi
}

main() {
	parse_args "$@"

	need_cmd uname
	need_cmd tar
	need_cmd awk
	need_cmd tr
	need_cmd mktemp

	OS="$(detect_os)"
	ARCH="$(detect_arch)"

	if [ -z "$LG_INSTALL_DIR" ]; then
		if [ "$(id -u)" -eq 0 ]; then
			LG_INSTALL_DIR="/usr/local/bin"
		else
			LG_INSTALL_DIR="${XDG_BIN_HOME:-$HOME/.local/bin}"
		fi
	fi

	if [ -n "$LG_VERSION" ]; then
		TAG="$(normalize_tag "$LG_VERSION")"
	else
		log "Resolving latest lg-cli release..."
		TAG="$(resolve_latest_tag)"
	fi

	TARGET_BIN="${LG_INSTALL_DIR%/}/lg-cli"

	if [ "$FORCE" -eq 0 ] && [ -x "$TARGET_BIN" ]; then
		EXISTING_RAW="$("$TARGET_BIN" version -o raw 2>/dev/null || true)"
		EXISTING_TAG="$(normalize_tag "$EXISTING_RAW")"
		if [ -n "$EXISTING_TAG" ] && [ "$EXISTING_TAG" = "$TAG" ]; then
			log "lg-cli ${TAG} is already installed at ${TARGET_BIN}"
			print_path_hint "${LG_INSTALL_DIR%/}"
			exit 0
		fi
	fi

	if ! mkdir -p "$LG_INSTALL_DIR" 2>/dev/null; then
		err "cannot create install directory ${LG_INSTALL_DIR} (try --dir \"\$HOME/.local/bin\" or re-run with sudo / --system)"
		exit 1
	fi

	if ! WRITE_PROBE="$(mktemp "${LG_INSTALL_DIR%/}/.lg-cli-write-check.XXXXXX" 2>/dev/null)"; then
		err "cannot write to ${LG_INSTALL_DIR} (try --dir \"\$HOME/.local/bin\" or re-run with sudo / --system)"
		exit 1
	fi
	rm -f "$WRITE_PROBE"

	trap cleanup EXIT INT TERM
	TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/lg-cli-install.XXXXXX")"

	ARCHIVE_NAME="lg-cli-${TAG}-${OS}-${ARCH}.tar.gz"
	DOWNLOAD_BASE="${LG_RELEASE_BASE_URL%/}/download/${TAG}"
	CHECKSUMS_PATH="${TMP_DIR}/checksums.txt"
	ARCHIVE_PATH="${TMP_DIR}/${ARCHIVE_NAME}"

	log "Downloading lg-cli ${TAG} (${OS}/${ARCH})..."
	download_file "${DOWNLOAD_BASE}/checksums.txt" "$CHECKSUMS_PATH"
	download_file "${DOWNLOAD_BASE}/${ARCHIVE_NAME}" "$ARCHIVE_PATH"

	EXPECTED_HASH="$(lookup_checksum "$CHECKSUMS_PATH" "$ARCHIVE_NAME")"
	if [ -z "$EXPECTED_HASH" ]; then
		err "no checksum found for ${ARCHIVE_NAME} in checksums.txt"
		exit 1
	fi

	ACTUAL_HASH="$(compute_sha256 "$ARCHIVE_PATH")"
	if [ "$ACTUAL_HASH" != "$EXPECTED_HASH" ]; then
		err "SHA-256 mismatch for ${ARCHIVE_NAME}: expected ${EXPECTED_HASH}, got ${ACTUAL_HASH}"
		exit 1
	fi
	log "Verified SHA-256 checksum."

	tar -xzf "$ARCHIVE_PATH" -C "$TMP_DIR" lg-cli
	if [ ! -f "${TMP_DIR}/lg-cli" ]; then
		err "extracted archive did not contain lg-cli binary"
		exit 1
	fi

	TMP_BIN="$(mktemp "${LG_INSTALL_DIR%/}/.lg-cli.tmp.XXXXXX")"
	cp "${TMP_DIR}/lg-cli" "$TMP_BIN"
	chmod 0755 "$TMP_BIN"
	mv -f "$TMP_BIN" "$TARGET_BIN"
	TMP_BIN=""

	log "Installed lg-cli ${TAG} to ${TARGET_BIN}"
	print_path_hint "${LG_INSTALL_DIR%/}"
}

main "$@"
