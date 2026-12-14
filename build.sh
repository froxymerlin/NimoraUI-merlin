#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
OUT="$ROOT/build"
ROOTFS="$OUT/rootfs"
IMAGE_OUT="${NIMORA_OUTPUT_DIR:-$ROOT/../../outputs/Nimora OS}"
KERNEL_IMAGE="${NIMORA_KERNEL_IMAGE:-$ROOT/base-unpacked/kernel}"
DTB_IMAGE="${NIMORA_DTB_IMAGE:-$ROOT/base-unpacked/dtb}"
OS_PATCH_LEVEL="${NIMORA_OS_PATCH_LEVEL:-2022-06}"
KERNEL_CMDLINE="${NIMORA_KERNEL_CMDLINE:-bootopt=64S3,32N2,64N2 buildvariant=user}"

mkdir -p "$OUT" "$IMAGE_OUT"
cd "$ROOT"

echo "[1/4] Building ARM64 Nimora init and UI"
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 GOTOOLCHAIN=local \
  go build -mod=vendor -trimpath -ldflags='-s -w' -o "$OUT/init-arm64" .

echo "[2/4] Assembling RAM-only initramfs"
mkdir -p "$ROOTFS/dev" "$ROOTFS/proc" "$ROOTFS/sys" "$ROOTFS/run" "$ROOTFS/tmp" "$ROOTFS/mnt" "$ROOTFS/etc" "$ROOTFS/lib/firmware"
install -m 0755 "$OUT/init-arm64" "$ROOTFS/init"

# Touch controller firmware. The FocalTech FT8719 is a firmware-download part:
# the built-in fts driver request_firmware()s this file from /lib/firmware at
# boot. The initramfs rootfs is unpacked before the driver probes, so the file
# is present when the firmware load is attempted.
if [ -f "$ROOT/firmware/focaltech_ts_fw_xinli.bin" ]; then
  install -m 0644 "$ROOT/firmware/focaltech_ts_fw_xinli.bin" "$ROOTFS/lib/firmware/focaltech_ts_fw_xinli.bin"
fi
cat > "$ROOTFS/etc/os-release" <<'EOF'
NAME="Nimora UI 1"
ID=nimora
VERSION="1.0"
PRETTY_NAME="Nimora UI 1 (merlin RAM boot)"
EOF
cat > "$ROOTFS/etc/nimora-ramboot" <<'EOF'
This image runs entirely from its boot ramdisk.
It does not mount userdata, data, system, vendor, or any other block partition.
EOF
(
  cd "$ROOTFS"
  find . -print0 | sort -z | cpio --null -o --format=newc --owner=0:0 2>/dev/null | gzip -9n > "$OUT/nimora-initramfs.cpio.gz"
)

echo "[3/4] Packing Android boot image v2 for merlin"
test -s "$KERNEL_IMAGE"
test -s "$DTB_IMAGE"
PYTHONPATH="$ROOT/compat${PYTHONPATH:+:$PYTHONPATH}" mkbootimg \
  --header_version 2 \
  --os_version 12.0.0 \
  --os_patch_level "$OS_PATCH_LEVEL" \
  --kernel "$KERNEL_IMAGE" \
  --ramdisk "$OUT/nimora-initramfs.cpio.gz" \
  --dtb "$DTB_IMAGE" \
  --pagesize 2048 \
  --base 0x00000000 \
  --kernel_offset 0x40080000 \
  --ramdisk_offset 0x47c80000 \
  --second_offset 0x00000000 \
  --tags_offset 0x4bc80000 \
  --dtb_offset 0x4bc80000 \
  --board '' \
  --cmdline "$KERNEL_CMDLINE" \
  --output "$IMAGE_OUT/Nimora-merlin-v0.1-ramboot.img"

echo "[4/4] Done"
ls -lh "$IMAGE_OUT/Nimora-merlin-v0.1-ramboot.img"
