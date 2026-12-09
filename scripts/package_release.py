#!/usr/bin/env python3
"""Build a release archive from an explicitly provided, already-built binary."""

import argparse
import hashlib
import io
from pathlib import Path
import tarfile
import zipfile


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--kind", choices=("standalone", "plugin"), required=True)
    parser.add_argument("--os", choices=("linux", "darwin", "windows"), required=True)
    parser.add_argument("--arch", choices=("amd64", "arm64"), required=True)
    parser.add_argument("--version", required=True)
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--output", type=Path, default=Path("dist"))
    args = parser.parse_args()
    if not args.version or any(c not in "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-_" for c in args.version):
        parser.error("version must contain only ASCII letters, numbers, dots, underscores or hyphens")
    if not args.binary.is_file():
        parser.error("binary does not exist")
    root = Path(__file__).resolve().parents[1]
    name = "codex-turn-fold" + ("-plugin" if args.kind == "plugin" else "")
    stem = f"{name}-{args.version}-{args.os}-{args.arch}"
    extension = ".zip" if args.os == "windows" else ".tar.gz"
    args.output.mkdir(parents=True, exist_ok=True)
    archive = args.output / (stem + extension)
    # Explicit allowlist: never package .git, local configs, caches or logs.
    sources = [(args.binary, args.binary.name, 0o755)]
    for item in ("README.md", "README.en.md", "LICENSE", "THIRD_PARTY_NOTICES.md", "CHANGELOG.md"):
        sources.append((root / item, item, 0o644))
    for directory in ("docs", "examples"):
        for item in sorted((root / directory).rglob("*")):
            if item.is_file():
                sources.append((item, item.relative_to(root).as_posix(), 0o644))
    if args.os == "windows":
        with zipfile.ZipFile(archive, "w", compression=zipfile.ZIP_DEFLATED) as output:
            for source, relative, mode in sources:
                info = zipfile.ZipInfo(stem + "/" + relative)
                info.external_attr = (0o100000 | mode) << 16
                info.compress_type = zipfile.ZIP_DEFLATED
                output.writestr(info, source.read_bytes())
    else:
        with tarfile.open(archive, "w:gz") as output:
            for source, relative, mode in sources:
                content = source.read_bytes()
                info = tarfile.TarInfo(stem + "/" + relative)
                info.size, info.mode = len(content), mode
                output.addfile(info, io.BytesIO(content))
    digest = hashlib.sha256(archive.read_bytes()).hexdigest()
    archive.with_name(archive.name + ".sha256").write_text(f"{digest}  {archive.name}\n")
    print(archive)


if __name__ == "__main__":
    main()
