#!/bin/sh
set -eu

base="https://github.com/nightwolf2908/deepseek-cli/releases/latest/download"
dir="$HOME/.local/bin"

[ "$(uname -s)" = "Linux" ] || { echo "Only Linux is supported." >&2; exit 1; }
case "$(uname -m)" in
  x86_64) file="deepseek-linux-amd64" ;;
  aarch64 | arm64) file="deepseek-linux-arm64" ;;
  *) echo "Unsupported processor: $(uname -m)" >&2; exit 1 ;;
esac

tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
echo "Downloading $file..."
curl -fsSL -o "$file" "$base/$file"
curl -fsSL -o SHA256SUMS "$base/SHA256SUMS"
grep " $file\$" SHA256SUMS | sha256sum -c - >/dev/null

mkdir -p "$dir"
install -m 755 "$file" "$dir/deepseek"
echo "Installed: $("$dir/deepseek" -version)"

command -v rg >/dev/null || echo "Install ripgrep too: DeepSeek CLI needs it to search files."
case ":$PATH:" in
  *":$dir:"*) echo "Run: deepseek" ;;
  *) echo "Add $dir to your PATH, then run: deepseek" ;;
esac
