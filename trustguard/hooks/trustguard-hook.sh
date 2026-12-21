#!/bin/sh
# Bootstrap for the TrustGuard Claude Code plugin (macOS/Linux).
#
# Claude Code invokes this script on each hook event. It executes trustguard-claude-code
# from the PATH when present (manual/MDM installs win); otherwise it installs
# the pinned release for this OS/arch into ~/.trustguard/bin, verifying its
# SHA-256 against the table below. SessionStart passes --install-now and waits
# for the install, so the session's first prompt is evaluated: this is what
# installs the binary where no MDM does (claude.ai managed settings, Claude
# Code on the web). Any other event installs in the background and evaluates
# from the next event on. Every bootstrap failure fails open (Claude Code must
# never brick) with a warning on stderr.
#
# The VERSION and SHA256_* table are updated per release.
set -u

VERSION="0.1.28-dev.1"
BASE_URL="${TRUSTGUARD_CLAUDE_CODE_DOWNLOAD_BASE:-https://github.com/NeuralTrust/trustguard-claude-code-plugin/releases/download}"
BIN_DIR="${TRUSTGUARD_CLAUDE_CODE_BIN_DIR:-$HOME/.trustguard/bin}"
# --install-now (SessionStart): install in the foreground, within the hook's
# timeout in hooks.json, instead of in the background.
INSTALL_NOW=0
if [ "${1:-}" = "--install-now" ]; then
    INSTALL_NOW=1
fi

# Per-platform SHA-256 of the release binaries (filled per release).
SHA256_darwin_amd64="aa071263f1fa7966eb5df2347e4222e4188e3c2988ee3eb64e74e2ec92deaf2e"
SHA256_darwin_arm64="4c9a3a39d1495d53ec7f9311d8ebf9fd1d8b36765144b991bb1635a723081964"
SHA256_linux_amd64="176df45d3a1d0f76955bc70ece957f340cf17e91e46561c7fc3abae4b66048dd"
SHA256_linux_arm64="82797507f1361e40e0e3eac15a7bc8b4d7d671b45d3c59f96030a4864ca34315"
SHA256_windows_amd64="c16fbe518286a1818abef2ccdb9d0ec98a5869320f7e7b94d7e3532e20aee84f"
SHA256_windows_arm64="ef371a4b05232688b1742a392f9ea202e1a69f957d52c3e8be1d2e8d19125b5d"

fail_open() {
    echo "trustguard-claude-code bootstrap: $1 — allowing without evaluation" >&2
    # Empty allow: Claude Code continues when stdout is empty / exit 0.
    printf '{}\n'
    exit 0
}

EXT=""
case "$(uname -s)" in
    Darwin) OS="darwin" ;;
    Linux) OS="linux" ;;
    MINGW* | MSYS* | CYGWIN*) OS="windows" EXT=".exe" ;;
    *) OS="" ;;
esac

# MDM (Kandji) first — org binary must win over any developer PATH copy.
MDM_BIN="/Library/Application Support/TrustGuard/bin/trustguard-claude-code$EXT"
if [ -x "$MDM_BIN" ]; then
    exec "$MDM_BIN" hook
fi

if command -v trustguard-claude-code >/dev/null 2>&1; then
    exec trustguard-claude-code hook
fi

# Local install (make install-local) drops an unversioned binary here.
LOCAL_BIN="$BIN_DIR/trustguard-claude-code$EXT"
if [ -x "$LOCAL_BIN" ]; then
    exec "$LOCAL_BIN" hook
fi

BIN="$BIN_DIR/trustguard-claude-code-$VERSION$EXT"
if [ -x "$BIN" ]; then
    exec "$BIN" hook
fi

if [ -z "$OS" ]; then
    fail_open "unsupported OS $(uname -s); install trustguard-claude-code manually"
fi
case "$(uname -m)" in
    x86_64 | amd64) ARCH="amd64" ;;
    arm64 | aarch64) ARCH="arm64" ;;
    *) fail_open "unsupported arch $(uname -m); install trustguard-claude-code manually" ;;
esac

WANT_SHA=$(eval "printf '%s' \"\${SHA256_${OS}_${ARCH}:-}\"")
if [ -z "$WANT_SHA" ]; then
    fail_open "no pinned checksum for ${OS}/${ARCH} (release ${VERSION} not published yet?); install trustguard-claude-code manually"
fi

URL="$BASE_URL/v$VERSION/trustguard-claude-code_${VERSION}_${OS}_${ARCH}${EXT}"
mkdir -p "$BIN_DIR" 2>/dev/null || fail_open "cannot create $BIN_DIR"

# install_binary downloads within $1 seconds.
install_binary() {
    TMP="$BIN.download.$$"
    if command -v curl >/dev/null 2>&1; then
        curl -fsSL --connect-timeout 5 --max-time "$1" -o "$TMP" "$URL" || { rm -f "$TMP"; return 1; }
    elif command -v wget >/dev/null 2>&1; then
        wget -q -T "$1" -O "$TMP" "$URL" || { rm -f "$TMP"; return 1; }
    else
        return 1
    fi

    if command -v sha256sum >/dev/null 2>&1; then
        GOT_SHA=$(sha256sum "$TMP" | cut -d' ' -f1)
    elif command -v shasum >/dev/null 2>&1; then
        GOT_SHA=$(shasum -a 256 "$TMP" | cut -d' ' -f1)
    else
        rm -f "$TMP"
        return 1
    fi
    if [ "$GOT_SHA" != "$WANT_SHA" ]; then
        rm -f "$TMP"
        return 1
    fi

    chmod 0755 "$TMP" || { rm -f "$TMP"; return 1; }
    mv -f "$TMP" "$BIN" || { rm -f "$TMP"; return 1; }
}

LOCK="$BIN_DIR/install-claude-code-$VERSION.lock"
if [ -d "$LOCK" ] && [ -n "$(find "$LOCK" -maxdepth 0 -mmin +10 2>/dev/null)" ]; then
    rmdir "$LOCK" 2>/dev/null || :
fi
if [ "$INSTALL_NOW" = 1 ]; then
    # Waiting and downloading take at most 40 s, which leaves room within
    # SessionStart's 60 s for the binary's own start-of-session work.
    waited=0
    while [ ! -x "$BIN" ] && [ "$waited" -lt 30 ]; do
        if mkdir "$LOCK" 2>/dev/null; then
            install_binary $((40 - waited))
            rmdir "$LOCK" 2>/dev/null || :
            break
        fi
        # Another hook is installing it: wait for that install.
        sleep 1
        waited=$((waited + 1))
    done
    if [ -x "$BIN" ]; then
        exec "$BIN" hook
    fi
    fail_open "could not install trustguard-claude-code $VERSION from $URL"
fi
if mkdir "$LOCK" 2>/dev/null; then
    ( install_binary 300; rmdir "$LOCK" 2>/dev/null ) >/dev/null 2>&1 &
fi
fail_open "trustguard-claude-code $VERSION not installed yet; fetching it in the background"
