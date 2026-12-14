#!/usr/bin/env python3
"""Fetch one member from a range-capable ZIP without downloading the full ROM."""
import argparse
import io
import os
import urllib.error
import urllib.request
import zipfile


class RangeFile(io.RawIOBase):
    BLOCK = 2 * 1024 * 1024

    def __init__(self, url: str):
        self.url = url
        request = urllib.request.Request(url, method="HEAD", headers={"User-Agent": "Nimora-build/0.1"})
        with urllib.request.urlopen(request, timeout=45) as response:
            self.size = int(response.headers["Content-Length"])
            self.etag = response.headers.get("ETag")
        self.pos = 0
        self.cache = {}

    def readable(self):
        return True

    def seekable(self):
        return True

    def tell(self):
        return self.pos

    def seek(self, offset, whence=os.SEEK_SET):
        if whence == os.SEEK_SET:
            new = offset
        elif whence == os.SEEK_CUR:
            new = self.pos + offset
        elif whence == os.SEEK_END:
            new = self.size + offset
        else:
            raise ValueError("invalid whence")
        if new < 0:
            raise ValueError("negative seek")
        self.pos = new
        return new

    def _block(self, index):
        if index not in self.cache:
            start = index * self.BLOCK
            end = min(self.size - 1, start + self.BLOCK - 1)
            headers = {"Range": f"bytes={start}-{end}", "User-Agent": "Nimora-build/0.1"}
            request = urllib.request.Request(self.url, headers=headers)
            with urllib.request.urlopen(request, timeout=90) as response:
                if response.status != 206:
                    raise RuntimeError(f"server ignored byte range (HTTP {response.status})")
                self.cache[index] = response.read()
        return self.cache[index]

    def read(self, size=-1):
        if size is None or size < 0:
            size = self.size - self.pos
        size = min(size, max(0, self.size - self.pos))
        out = bytearray()
        while size:
            index = self.pos // self.BLOCK
            block = self._block(index)
            within = self.pos - index * self.BLOCK
            take = min(size, len(block) - within)
            if take <= 0:
                break
            out += block[within:within + take]
            self.pos += take
            size -= take
        return bytes(out)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("url")
    parser.add_argument("output")
    parser.add_argument("--member", default="boot.img")
    args = parser.parse_args()
    source = RangeFile(args.url)
    print(f"Remote ZIP size: {source.size:,} bytes", flush=True)
    with zipfile.ZipFile(source) as archive:
        candidates = [info for info in archive.infolist() if os.path.basename(info.filename).lower() == args.member.lower()]
        for info in candidates:
            print(f"candidate: {info.filename} ({info.file_size:,} bytes; compressed {info.compress_size:,})", flush=True)
        if not candidates:
            print("No matching member. Nearby image names:", flush=True)
            for info in archive.infolist():
                if "boot" in info.filename.lower() or "kernel" in info.filename.lower():
                    print(f"  {info.filename} ({info.file_size:,} bytes)", flush=True)
            return 2
        # Prefer an exact boot.img at the archive root; otherwise take the first match.
        info = next((x for x in candidates if x.filename.lower() == args.member.lower()), candidates[0])
        with archive.open(info) as src, open(args.output, "wb") as dst:
            copied = 0
            while True:
                chunk = src.read(1024 * 1024)
                if not chunk:
                    break
                dst.write(chunk)
                copied += len(chunk)
                print(f"extracted {copied:,}/{info.file_size:,} bytes", end="\r", flush=True)
        print(f"\nSaved {args.output}", flush=True)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
