#!/bin/sh
# quoll installer: downloads a self-contained release binary (llama.cpp
# libraries embedded) from GitHub Releases and puts it on PATH.
#
#   curl -fsSL https://raw.githubusercontent.com/kivlor/quoll/main/scripts/install.sh | sh
#
# Overrides: QUOLL_VERSION (release tag, default: latest), QUOLL_BINDIR
# (install dir, default: ~/.local/bin).
set -eu

repo=kivlor/quoll
version=${QUOLL_VERSION:-latest}
bindir=${QUOLL_BINDIR:-$HOME/.local/bin}

case $(uname -s) in
Darwin) os=darwin ;;
Linux) os=linux ;;
*)
	echo "unsupported OS: $(uname -s) — releases exist for macOS and Linux" >&2
	exit 1
	;;
esac

case $(uname -m) in
arm64 | aarch64) arch=arm64 ;;
x86_64 | amd64) arch=amd64 ;;
*)
	echo "unsupported architecture: $(uname -m)" >&2
	exit 1
	;;
esac

if [ "$os" = linux ] && [ "$arch" = arm64 ]; then
	echo "no linux/arm64 release yet — build from source with yzma + make build" >&2
	exit 1
fi
if [ "$os" = darwin ] && [ "$arch" = amd64 ]; then
	echo "no darwin/amd64 release yet — build from source with yzma + make build" >&2
	exit 1
fi

asset=quoll-$os-$arch.tar.gz
url=https://github.com/$repo/releases/download/$version/$asset
if [ "$version" = latest ]; then
	url=https://github.com/$repo/releases/latest/download/$asset
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT INT TERM

echo "downloading $url"
if ! curl -fsSL -o "$tmp/$asset" "$url"; then
	echo "download failed — no $os/$arch asset in release '$version'?" >&2
	exit 1
fi
tar -xzf "$tmp/$asset" -C "$tmp"

mkdir -p "$bindir"
# Stage beside the target, then swap with an atomic rename: installing
# straight onto a running binary fails with ETXTBSY on some systems, and a
# crash mid-write must never leave a truncated quoll on PATH.
install -m 0755 "$tmp/quoll" "$bindir/quoll.new" &&
	mv -f "$bindir/quoll.new" "$bindir/quoll"

case :$PATH: in
*:$bindir:*) ;;
*)
	echo
	echo "note: $bindir is not on your PATH — add it to your shell profile:"
	echo "  export PATH=\"$bindir:\$PATH\""
	;;
esac

echo
echo "quoll installed: $bindir/quoll ($($bindir/quoll -version))"

# Another quoll earlier in PATH silently wins over the fresh install.
if command -v quoll >/dev/null 2>&1; then
	found=$(command -v quoll)
	if [ "$found" != "$bindir/quoll" ]; then
		echo
		echo "warning: 'quoll' resolves to $found, which shadows $bindir/quoll"
		echo "  remove the old copy or reorder PATH so $bindir comes first"
	fi
fi
