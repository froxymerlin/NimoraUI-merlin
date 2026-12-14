#!/usr/bin/env bash
set -euo pipefail
cd /mnt/c/Users/Froxy/Documents/Codex/2026-12-13/i/work/nimora-os
NIMORA_KERNEL_IMAGE=/mnt/c/Users/Froxy/Documents/Codex/2026-12-13/i/work/nimora-os/current-unpacked/kernel
NIMORA_DTB_IMAGE=/mnt/c/Users/Froxy/Documents/Codex/2026-12-13/i/work/nimora-os/current-unpacked/dtb
NIMORA_OS_PATCH_LEVEL=2022-12
NIMORA_KERNEL_CMDLINE='bootopt=64S3,32N2,64N2 buildvariant=user androidboot.selinux=permissive'
export NIMORA_KERNEL_IMAGE NIMORA_DTB_IMAGE NIMORA_OS_PATCH_LEVEL NIMORA_KERNEL_CMDLINE
./build.sh