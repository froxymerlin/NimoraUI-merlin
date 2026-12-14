# Nimora UI

Nimora is a non-Android Linux userspace shell for the **Xiaomi Redmi Note 9 (`merlin`)**. It boots from an Android boot-image container with a small initramfs and renders its own UI straight to the phone's MediaTek framebuffer. It does not start the Android runtime or framework, does not run a network service, and never mounts the userdata partition.

The image is **RAM-only**: its init mounts only `proc`, `sysfs` and `tmpfs`, and opens its own device nodes for the display, touch panel and power key (this kernel has no `devtmpfs`). Nothing on the phone's flash is written by the shell itself.

---

## Supported devices

| Device | Codename | SoC | Status |
| --- | --- | --- | --- |
| Xiaomi Redmi Note 9 (M2003J15SC) | `merlin` | MediaTek Helio G85 (mt6768) | **Supported** |

Nimora is currently built and tested against **`merlin` only**. The boot image bundles the exact kernel + DTB read from that phone's own HyperOS `boot` partition, which is what carries the working display, touch and power drivers. Other devices would need:

- their own kernel + DTB (`current-unpacked/kernel`, `current-unpacked/dtb`),
- the correct touch-controller firmware in `firmware/`,
- matching framebuffer geometry and touch-input geometry, and
- a boot-image layout/pagesize that matches the device.

In practice that means porting is essentially "bring up a new device"; `merlin` is the only one wired up right now.

---

## What works today

- Boot presentation: the `JabulSplash.bmp` mark, then startup logs.
- Lockscreen with a live clock, swipe-up/tap to unlock.
- Home screen with app grid, dock widgets, and iOS-inspired styling.
- Always-On Display (AOD): with the screen off, the panel stays dimly lit showing only the clock.
- iOS/HyperOS-style app open/close zoom animation between Home and apps.
- Settings: wallpaper, display, sound, notifications, battery, storage, privacy, and a HyperOS-style **About** page.
- Clock app with local time, alarms, stopwatch and timer.
- Calculator (real arithmetic), Files (read-only initramfs browser), Photos (procedural samples), Notes (on-screen keyboard, RAM-only).
- Screen power: power key sleeps/wakes, tap-to-wake, and a fade for sleep/wake.
- Bottom gesture bar: swipe up = Home, swipe up and hold = Recents, edge swipe inward = Back.
- Restart control returns to the Android boot entry.

Camera, Calendar and system sound are placeholder/UI-only: there is no camera service, speaker service, or networking. Alarms/timer are volatile (RAM only).

---

## Project layout

```
work/nimora-os/
├─ main.go              the entire Nimora shell (init + framebuffer UI) in Go
├─ JabulSplash.bmp      embedded boot splash
├─ build.sh             builds the ARM64 init, assembles initramfs, packs the boot image
├─ build-current.sh     sets kernel/DTB/patch-level/cmdline, then calls build.sh
├─ go.mod / go.sum      Go module (golang.org/x/image)
├─ vendor/              vendored Go deps (built with -mod=vendor)
├─ firmware/            focaltech_ts_fw_xinli.bin (touch controller firmware, loaded at boot)
├─ current-unpacked/    kernel + dtb currently used for builds (from the phone's boot image)
├─ base-unpacked/       alternate kernel + dtb
├─ base-ramdisk/        reference ramdisk from the stock boot image
├─ compat/gki/          GKI certificate helper used by mkbootimg
├─ _debug/              leftover framebuffer-debug C helpers (outside the Go package)
└─ build/               build output (init-arm64, initramfs, rootfs)
```

Boot images are written to the repo-level `outputs/Nimora OS/` directory.

---

## Build requirements

- **Go 1.22+** (used with `GOTOOLCHAIN=local`)
- **Android `mkbootimg`** on `PATH` (from AOSP, or `pip install mkbootimg`)
- **Python 3** (mkbootimg is a Python script)
- **`cpio`** and **`gzip`**
- Linux or WSL (the scripts are bash). On this project's setup the build runs in **WSL (Ubuntu-24.04)**.

The userland binary is a statically linked ARM64 Linux executable
(`CGO_ENABLED=0 GOOS=linux GOARCH=arm64`), so no cross-toolchain is needed beyond Go.

---

## Build

From the `work/nimora-os` directory:

```sh
./build-current.sh
```

`build-current.sh` selects the kernel/DTB and parameters and then calls `build.sh`, which:

1. builds `build/init-arm64` from `main.go`,
2. assembles the RAM-only initramfs (`build/nimora-initramfs.cpio.gz`) with the touch firmware and standard `dev/proc/sys/...` dirs,
3. packs an **Android boot image v2** (pagesize 2048, mt6768 offsets) to
   `outputs/Nimora OS/Nimora-merlin-v0.1-ramboot.img`.

On Windows, run it through WSL, e.g.:

```powershell
wsl -d Ubuntu-24.04 -- bash -lc "cd /mnt/c/Users/Froxy/Documents/Codex/2026-12-13/i/work/nimora-os && ./build-current.sh"
```

### Build knobs

`build.sh` reads these environment variables (all optional):

| Variable | Default | Meaning |
| --- | --- | --- |
| `NIMORA_KERNEL_IMAGE` | `base-unpacked/kernel` | kernel to pack |
| `NIMORA_DTB_IMAGE` | `base-unpacked/dtb` | DTB to pack |
| `NIMORA_OS_PATCH_LEVEL` | `2022-06` | boot image OS patch level |
| `NIMORA_KERNEL_CMDLINE` | `bootopt=64S3,32N2,64N2 buildvariant=user` | kernel cmdline |
| `NIMORA_OUTPUT_DIR` | `../../outputs/Nimora OS` | output directory |

`build-current.sh` overrides several of these (uses `current-unpacked/*`, patch level `2022-12`, and adds `androidboot.selinux=permissive`).

---

## Flash / run

The phone must have an **unlocked bootloader** and be in **fastboot mode**.

> **Keep a stock boot image to return to.**
> dump the stock `boot` partition (e.g. from a matching HyperOS firmware / `adb` root shell) before flashing.

Enter fastboot (power + volume-down, or `adb reboot bootloader`), confirm the device is seen, then flash:

```sh
fastboot devices
fastboot flash boot "outputs/Nimora OS/Nimora-merlin-v0.1-ramboot.img"
fastboot reboot
```

This writes **only the `boot` partition** — it does not erase or format userdata.

### Restore Android

Return to fastboot and flash the backup back to `boot`:

```sh
fastboot flash boot "YOUR PHONE'S STOCK BOOT IMAGE"
fastboot reboot
```

Nimora never mounts or decrypts userdata, so your Android data stays on its partition untouched while Nimora runs; it simply isn't accessible from Nimora.

### Controlled restart

The in-UI **Restart** control returns control to the normal Android boot entry.

---

## Using Nimora

- **Unlock**: swipe up on the lockscreen, or tap.
- **Home**: swipe up from the bottom gesture bar.
- **Recents**: swipe up from the bottom and pause/hold.
- **Back**: swipe inward from the left or right screen edge.
- **Sleep / wake**: power key, or tap to wake.
- **AOD**: with the screen off, the panel stays dim and shows only the clock.
- **App open/close**: tapping an icon zooms the app out of the icon; going Home zooms it back.

---

## Versioning

Builds are copied from `Nimora-merlin-v0.1-ramboot.img` to descriptive, dated names in `outputs/Nimora OS/`, for example:

- `Nimora-merlin-v1.8-about-hyperos.img`
- `Nimora-merlin-v27-A_E65-lockclock.img`
- `Nimora-merlin-v27-A_E65-aod-clockonly.img`

The UI's displayed version is **Nimora UI 27 (Build A_E65)**.

---

## Troubleshooting

- **`Fetching super ... FAILED (unknown command)`** during `fastboot flash boot` — harmless. `merlin` has no `super` partition; the `boot` write still reports `OKAY`.
- **`fastboot devices` shows nothing while Nimora is running** — expected. The RAM-only image ships no USB data gadget, so `adb`/`fastboot` are unavailable while Nimora is booted. You can only enter fastboot from the bootloader (power + volume-down). The same reason means boot logging cannot be captured over USB; only an external camera can record the boot.
- **No touch after boot** — touch needs `firmware/focaltech_ts_fw_xinli.bin` in the initramfs; the build installs it automatically if present.
- **Blank or wrong-scale UI** — the layout is authored on a 440×954 grid and mapped to the panel's 1080×2340; a device with different geometry needs its scale and touch geometry adjusted in `main.go`.

---

## Device-specific note

The bundled kernel is **Linux 4.14.186** taken from the phone's current `merlin` firmware, not a mainline kernel. This is deliberate for hardware bring-up: it already contains the display, touch, and power drivers. A custom kernel can replace it once its display and touch support are proven on `merlin`.
