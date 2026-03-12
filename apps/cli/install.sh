#!/bin/sh
set -e

# Detect OS
OS="$(uname -s)"
case "$OS" in
    Linux)  OS="linux" ;;
    Darwin) OS="darwin" ;;
    *)      echo "Unsupported OS: $OS"; exit 1 ;;
esac

# Detect Architecture
ARCH="$(uname -m)"
case "$ARCH" in
    x86_64)  ARCH="amd64" ;;
    aarch64) ARCH="arm64" ;;
    arm64)   ARCH="arm64" ;;
    *)       echo "Unsupported Architecture: $ARCH"; exit 1 ;;
esac

# GitHub Repo
REPO="zitadel/zitadel"
BINARY="zitadel-cli"

# Fetch latest release version if not provided
if [ -z "$VERSION" ]; then
    echo "Fetching latest version from GitHub..."
    VERSION=$(curl -s "https://api.github.com/repos/$REPO/releases/latest" | grep '"tag_name":' | sed -E 's/.*"([^"]+)".*/\1/')
    if [ -z "$VERSION" ]; then
        echo "Failed to fetch latest version."
        exit 1
    fi
fi

# The artifacts in the release are like zitadel-cli-linux-amd64.tar.gz
ASSET_NAME="${BINARY}-${OS}-${ARCH}.tar.gz"
DOWNLOAD_URL="https://github.com/$REPO/releases/download/$VERSION/$ASSET_NAME"

echo "Downloading $BINARY $VERSION for $OS-$ARCH..."

# Create a temporary directory
TMP_DIR=$(mktemp -d)
trap 'rm -rf "$TMP_DIR"' EXIT

if curl -sL --fail -o "$TMP_DIR/$ASSET_NAME" "$DOWNLOAD_URL"; then
    echo "Downloaded successfully."
else
    echo "Failed to download $DOWNLOAD_URL"
    exit 1
fi

tar -xzf "$TMP_DIR/$ASSET_NAME" -C "$TMP_DIR"

# Determine install dir
INSTALL_DIR="/usr/local/bin"
if [ ! -w "$INSTALL_DIR" ]; then
    INSTALL_DIR="$HOME/.local/bin"
    mkdir -p "$INSTALL_DIR"
    echo "Installing to user-local directory $INSTALL_DIR since /usr/local/bin is not writable."
    if ! echo "$PATH" | grep -q "$INSTALL_DIR"; then
        echo "Warning: $INSTALL_DIR is not in your PATH."
    fi
else
    echo "Installing to $INSTALL_DIR..."
fi

mv "$TMP_DIR/$BINARY-${OS}-${ARCH}/${BINARY}" "$INSTALL_DIR/"

echo "$BINARY installed successfully!"
echo "Run '$BINARY --help' to get started."
