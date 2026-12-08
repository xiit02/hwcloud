#!/bin/sh
# Check ELF headers, not executable launch alone: QEMU may hide wrong-arch files.
set -eu

if [ "$#" -lt 1 ] || [ "$#" -gt 2 ]; then
    echo "Usage: $0 <cloudgrow-binary> [playwright-node]" >&2
    exit 2
fi

arch="$(dpkg --print-architecture)"
case "$arch" in
    amd64) machine=3e00; node_arch=x64 ;;
    arm64) machine=b700; node_arch=arm64 ;;
    *) echo "Unsupported container architecture: $arch" >&2; exit 1 ;;
esac

check_elf() {
    file="$1"
    if [ ! -f "$file" ]; then
        echo "Missing executable: $file" >&2
        exit 1
    fi
    header="$(od -An -tx1 -N6 "$file" | tr -d ' \n')"
    actual="$(od -An -tx1 -j18 -N2 "$file" | tr -d ' \n')"
    if [ "$header" != 7f454c460201 ] || [ "$actual" != "$machine" ]; then
        echo "Architecture mismatch: $file is not a Linux $arch ELF binary (machine=$actual)" >&2
        exit 1
    fi
    echo "Verified $file: Linux $arch"
}

check_elf "$1"
if [ "$#" -eq 2 ]; then
    check_elf "$2"
    actual_node_arch="$("$2" -p 'process.arch')"
    if [ "$actual_node_arch" != "$node_arch" ]; then
        echo "Node architecture mismatch: expected $node_arch, got $actual_node_arch" >&2
        exit 1
    fi
fi
