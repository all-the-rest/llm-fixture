"""Fetch the pinned official compiler archive with a verified release digest."""
import hashlib
import os
from pathlib import Path
import shutil
import sys
import tarfile
import urllib.request
import zipfile

VERSION = "0.0.30"
ASSETS = {
    "linux-x86_64": ("tar.gz", "634709a5df3dcea0b6922ad6d48c426cfe92987f1457c4a13e678ab4915cf1ab"),
    "linux-arm64": ("tar.gz", "db755c912a1de54152ba1cb7bebcc0cf7266356416df4f29e650df3bae96a387"),
    "macos-arm64": ("tar.gz", "302e8fa1c7cdf15822870f8c4577eb7fd1f4796f06beedba6f545f2ac55007ed"),
    "windows-x86_64": ("zip", "cd2afe5aeeb4a63d72cf7800b27bb349a99b069ddbae7592852778dbf9fddbec"),
}

def main():
    key = sys.argv[1]
    extension, expected = ASSETS[key]
    dest = Path(sys.argv[2]).resolve()
    dest.mkdir(parents=True, exist_ok=False)
    filename = f"blood-{VERSION}-{key}.{extension}"
    archive = dest / filename
    url = f"https://github.com/anomalyco/blood/releases/download/v{VERSION}/{filename}"
    with urllib.request.urlopen(url, timeout=120) as source, archive.open("wb") as target:
        shutil.copyfileobj(source, target, 1024 * 1024)
    with archive.open("rb") as source:
        actual = hashlib.file_digest(source, "sha256").hexdigest()
    if actual != expected:
        raise SystemExit("official archive SHA-256 mismatch")
    root = dest / "toolchain"
    root.mkdir()
    if extension == "zip":
        with zipfile.ZipFile(archive) as z:
            for info in z.infolist():
                target = (root / info.filename).resolve()
                if not target.is_relative_to(root):
                    raise SystemExit("unsafe archive entry")
            z.extractall(root)
    else:
        with tarfile.open(archive, "r:gz") as t:
            t.extractall(root, filter="data")
    binary = "blood.exe" if key.startswith("windows") else "blood"
    candidates = [p for p in root.rglob(binary) if p.is_file()]
    if len(candidates) != 1:
        raise SystemExit("unexpected compiler archive layout")
    bin_dir = str(candidates[0].parent)
    if os.environ.get("GITHUB_PATH"):
        with open(os.environ["GITHUB_PATH"], "a", encoding="utf-8") as path:
            print(bin_dir, file=path)
    print(bin_dir)

if __name__ == "__main__":
    main()
