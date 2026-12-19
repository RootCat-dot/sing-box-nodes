"""Create a slim manual SSH deployment archive; never installs it.

The archive only carries the management program (both Linux arches),
scripts, docs, licenses and this tool's source. The sing-box core is
downloaded by install.sh at install time from the official SagerNet
release and verified against the pinned SHA256 digests below, which
keeps the archive at a few MB instead of ~57MB.

Usage: python3 build.py [--go PATH_TO_GO] [--output-dir DIR]
       [--fetch-only | --check-only]
Default output dir is ../dist relative to this repo (i.e. the dist/
folder next to the repo checkout); pass --output-dir to build elsewhere
(e.g. a temp dir) without touching the formal release package.
The build is reproducible: tar/gzip timestamps come from
SOURCE_DATE_EPOCH (default 0), so identical inputs produce an
identical Sing-box.tar.gz. release.json records the Go version used.
"""

import argparse
import concurrent.futures
import gzip
import hashlib
import io
import json
import os
import re
import shutil
import subprocess
import tarfile
import tempfile
import time
import urllib.error
import urllib.request
from pathlib import Path

ROOT = Path(__file__).resolve().parent
VERSION = "1.0.9"
CORE = "1.14.4"
# Official release archive digests, verified by install.sh after download.
ASSETS = {
    "linux-amd64": "699a1b510aa4396b2176d32d1181920399ebf1e267835da6f3b598d0f7c24968",
    "linux-arm64": "436441f76ee2f7fe21b5b2d426d3cb261a480455a704865789ad533e4273ec26",
}
# Digests of the sing-box binary inside those archives; the Go program
# re-verifies the downloaded core against the same values (config.go).
CORE_BINARY_SHA256 = {
    "linux-amd64": "1264361b5f8868c8768f7555d3e77e20118bf503c41ac08bb290a0d99056aa3a",
    "linux-arm64": "d953af885f11d6b547c21a3c0ffe70796963afc802fab959d548311002b4908a",
}
SOURCES = [
    "go.mod",
    "config.go",
    "main.go",
    "input.go",
    "manager.go",
    "install.go",
    "install_test.go",
    "transaction.go",
    "upgrade.go",
    "uninstall.go",
    "cleanup.go",
    "status.go",
    "signals.go",
    "platform_linux.go",
    "platform_windows.go",
    "config_test.go",
    "input_test.go",
    "manager_test.go",
    "audit_test.go",
    "upgrade_test.go",
    "uninstall_test.go",
    "cleanup_test.go",
    "status_test.go",
    "recovery_test.go",
    "platform_linux_test.go",
    "build.py",
    "verify.py",
    "install.sh",
    "uninstall.sh",
    "教程.txt",
    "README.md",
    "AUDIT.md",
    "LICENSE",
]
# Top-level repo files that must be packaged as source. Anything new
# matching these rules that is not added to SOURCES fails the build
# instead of being silently left out of the archive (M23).
SOURCE_SUFFIXES = {".go", ".sh", ".py", ".md", ".txt"}
SOURCE_NAMES = {"go.mod", "LICENSE"}


def check(condition, message):
    """Explicit check that survives python -O (unlike assert)."""
    if not condition:
        raise RuntimeError(message)


def source_date_epoch():
    raw = os.environ.get("SOURCE_DATE_EPOCH", "0")
    try:
        epoch = int(raw)
    except ValueError:
        raise RuntimeError(f"SOURCE_DATE_EPOCH is not an integer: {raw!r}")
    check(epoch >= 0, f"SOURCE_DATE_EPOCH must be >= 0: {epoch}")
    return epoch


def check_sources():
    check(
        len(SOURCES) == len(set(SOURCES)),
        "SOURCES contains duplicates: "
        + ", ".join(sorted({n for n in SOURCES if SOURCES.count(n) > 1})),
    )
    on_disk = {
        path.name
        for path in ROOT.iterdir()
        if path.is_file()
        and not path.name.startswith(".")
        and (path.suffix in SOURCE_SUFFIXES or path.name in SOURCE_NAMES)
    }
    missing = sorted(on_disk - set(SOURCES))
    check(
        not missing,
        "Source files not listed in build.py SOURCES (add them or the "
        "archive would silently omit them): " + ", ".join(missing),
    )
    stale = sorted(set(SOURCES) - on_disk)
    check(
        not stale,
        "SOURCES entries with no matching file in the repo root: "
        + ", ".join(stale),
    )


def check_sync():
    """Verify version/core/digests agree across build.py, config.go and
    install.sh, with each digest bound to its architecture so an
    amd64/arm64 swap is caught (M22)."""
    config = (ROOT / "config.go").read_text(encoding="utf-8")
    match = re.search(r'const version = "([^"]+)"', config)
    check(match is not None, "config.go: const version not found")
    check(
        match.group(1) == VERSION,
        f"config.go version {match.group(1)} != build.py VERSION {VERSION}",
    )
    match = re.search(r'const coreVersion = "([^"]+)"', config)
    check(match is not None, "config.go: const coreVersion not found")
    check(
        match.group(1) == CORE,
        f"config.go coreVersion {match.group(1)} != build.py CORE {CORE}",
    )
    for platform, digest in CORE_BINARY_SHA256.items():
        arch = platform.split("-")[1]
        match = re.search(
            r'"' + arch + r'":\s*"([0-9a-f]{64})"', config
        )
        check(
            match is not None,
            f"config.go: coreBinarySHA256[{arch!r}] not found",
        )
        check(
            match.group(1) == digest,
            f"config.go coreBinarySHA256[{arch!r}] {match.group(1)} "
            f"!= build.py {digest}",
        )

    install = (ROOT / "install.sh").read_text(encoding="utf-8")
    match = re.search(r'core_version="([^"]+)"', install)
    check(match is not None, "install.sh: core_version not found")
    check(
        match.group(1) == CORE,
        f"install.sh core_version {match.group(1)} != build.py CORE {CORE}",
    )
    for platform in ASSETS:
        arch = platform.split("-")[1]
        match = re.search(
            r"(?m)^\s*" + arch + r"\)\s*\n"
            r'\s*archive_sha256="([0-9a-f]{64})"\s*\n'
            r'\s*binary_sha256="([0-9a-f]{64})"',
            install,
        )
        check(
            match is not None,
            f"install.sh: {arch} archive_sha256/binary_sha256 block not found",
        )
        check(
            match.group(1) == ASSETS[platform],
            f"install.sh {arch} archive_sha256 {match.group(1)} "
            f"!= build.py {ASSETS[platform]}",
        )
        check(
            match.group(2) == CORE_BINARY_SHA256[platform],
            f"install.sh {arch} binary_sha256 {match.group(2)} "
            f"!= build.py {CORE_BINARY_SHA256[platform]}",
        )

    # Docs that carry the version in their title line must not drift.
    for name in ("教程.txt", "AUDIT.md"):
        first = (ROOT / name).read_text(encoding="utf-8").splitlines()[0]
        check(
            VERSION in first,
            f"{name} title line does not mention version {VERSION}: {first}",
        )


def atomic_write(path, data):
    fd, name = tempfile.mkstemp(prefix="." + path.name + "-", dir=path.parent)
    try:
        with os.fdopen(fd, "wb") as handle:
            handle.write(data)
        os.chmod(name, 0o644)
        os.replace(name, path)
    except BaseException:
        Path(name).unlink(missing_ok=True)
        raise


def fetch(url, target, digest=None, attempts=3):
    if target.exists() and (
        digest is None or hashlib.sha256(target.read_bytes()).hexdigest() == digest
    ):
        return target
    last_error = None
    for attempt in range(attempts):
        if attempt:
            time.sleep(2**attempt)
        try:
            req = urllib.request.Request(
                url, headers={"User-Agent": "Sing-box-Packager/1.0"}
            )
            with urllib.request.urlopen(req, timeout=120) as response:
                data = response.read()
        except (OSError, urllib.error.URLError) as error:
            last_error = error
            continue
        if digest and hashlib.sha256(data).hexdigest() != digest:
            last_error = RuntimeError("Upstream SHA256 mismatch: " + target.name)
            continue
        atomic_write(target, data)
        return target
    raise RuntimeError(f"Failed to fetch {url} after {attempts} attempts: {last_error}")


def main():
    parser = argparse.ArgumentParser(
        description="Build the Sing-box deployment archive (never installs it).",
        epilog="Default --output-dir is ../dist next to this repo; "
        "pass --output-dir to avoid overwriting the formal package there.",
    )
    parser.add_argument("--go", default="go")
    parser.add_argument("--fetch-only", action="store_true")
    parser.add_argument(
        "--check-only",
        action="store_true",
        help="Only verify SOURCES completeness and version/digest sync "
        "across build.py, config.go and install.sh; no network, no build.",
    )
    parser.add_argument("--output-dir", type=Path, default=ROOT.parent / "dist")
    args = parser.parse_args()
    epoch = source_date_epoch()

    check_sources()
    check_sync()
    if args.check_only:
        print("PASS: SOURCES complete; version/core/digests in sync.")
        return

    cache = (
        Path(os.environ.get("TEMP") or os.environ.get("TMPDIR") or "/tmp")
        / f"sing-box-nodes-assets-{CORE}"
    )
    cache.mkdir(exist_ok=True)

    # The core is downloaded at install time, not packaged. Build still
    # fetches the official archives once to verify the pinned digests
    # (archive and inner binary) and to take the upstream LICENSE.
    def asset(platform):
        name = f"sing-box-{CORE}-{platform}.tar.gz"
        return fetch(
            f"https://github.com/SagerNet/sing-box/releases/download/v{CORE}/{name}",
            cache / name,
            ASSETS[platform],
        )

    with concurrent.futures.ThreadPoolExecutor(max_workers=2) as pool:
        assets = dict(zip(ASSETS, pool.map(asset, ASSETS)))
    print("Verified upstream archives:", ", ".join(assets), flush=True)
    if args.fetch_only:
        return

    # Drop staging dirs from older versions so release/ does not
    # accumulate stale packages that could be shipped by mistake.
    release_root = ROOT / "release"
    if release_root.is_dir():
        for stale in release_root.glob("Sing-box-*"):
            if stale.is_dir() and stale.name != f"Sing-box-{VERSION}":
                shutil.rmtree(stale)
    stage = release_root / f"Sing-box-{VERSION}"
    if stage.exists():
        shutil.rmtree(stage)
    stage.mkdir(parents=True)
    (stage / "licenses").mkdir(exist_ok=True)
    (stage / "source").mkdir(exist_ok=True)
    for platform in ("linux-amd64", "linux-arm64"):
        folder = stage / "bin" / platform
        folder.mkdir(parents=True, exist_ok=True)
        with tarfile.open(assets[platform], "r:gz") as archive:
            members = [
                member
                for member in archive.getmembers()
                if member.isfile() and Path(member.name).name == "sing-box"
            ]
            check(
                len(members) == 1,
                f"{platform} upstream archive has {len(members)} sing-box "
                "binaries, expected exactly 1",
            )
            extracted = archive.extractfile(members[0])
            check(extracted is not None, f"{platform} sing-box binary unreadable")
            data = extracted.read()
            check(data[:4] == b"\x7fELF", f"{platform} sing-box is not an ELF binary")
            # Verify only; the binary itself is not packaged.
            check(
                hashlib.sha256(data).hexdigest() == CORE_BINARY_SHA256[platform],
                f"{platform} sing-box binary SHA256 mismatch",
            )
        env = os.environ.copy()
        env.update(
            GOOS="linux",
            GOARCH=platform.split("-")[1],
            CGO_ENABLED="0",
            GOTOOLCHAIN="local",
        )
        subprocess.run(
            [
                args.go,
                "build",
                "-trimpath",
                "-buildvcs=false",
                "-ldflags=-s -w -buildid=",
                "-o",
                str(folder / "nodes"),
                ".",
            ],
            cwd=ROOT,
            env=env,
            check=True,
            timeout=600,
        )
    with tarfile.open(assets["linux-amd64"], "r:gz") as archive:
        license_members = [
            member
            for member in archive.getmembers()
            if member.isfile() and Path(member.name).name == "LICENSE"
        ]
        check(
            len(license_members) == 1,
            "Upstream archive LICENSE not found exactly once",
        )
        extracted = archive.extractfile(license_members[0])
        check(extracted is not None, "Upstream LICENSE unreadable")
        (stage / "licenses/sing-box-LICENSE.txt").write_bytes(extracted.read())
    # Licenses accompany the package; the upstream source itself is not
    # packaged, release.json records where it lives.
    shutil.copyfile(ROOT / "LICENSE", stage / "licenses/GPL-3.0.txt")
    go_root = subprocess.check_output(
        [args.go, "env", "GOROOT"], text=True, timeout=60
    ).strip()
    go_version = subprocess.check_output(
        [args.go, "version"], text=True, timeout=60
    ).strip()
    shutil.copyfile(Path(go_root) / "LICENSE", stage / "licenses/Go-LICENSE.txt")
    for name in SOURCES:
        shutil.copyfile(ROOT / name, stage / "source" / name)
    for name in ("install.sh", "uninstall.sh", "教程.txt", "README.md"):
        shutil.copyfile(ROOT / name, stage / name)
    manifest = {
        "version": VERSION,
        "core_version": CORE,
        "go_version": go_version,
        "source_date_epoch": epoch,
        "upstream": "https://github.com/SagerNet/sing-box/releases/tag/v" + CORE,
        "upstream_source": "https://github.com/SagerNet/sing-box/tree/v" + CORE,
        "upstream_archive_sha256": ASSETS,
        "core_binary_sha256": CORE_BINARY_SHA256,
        "core_download": "install.sh downloads the official core archive at install time and verifies its SHA256; the core is not inside this package",
    }
    (stage / "release.json").write_text(
        json.dumps(manifest, indent=2) + "\n", encoding="utf-8"
    )
    expected = {
        "install.sh",
        "uninstall.sh",
        "教程.txt",
        "README.md",
        "release.json",
        "licenses/sing-box-LICENSE.txt",
        "licenses/GPL-3.0.txt",
        "licenses/Go-LICENSE.txt",
    }
    expected.update("source/" + name for name in SOURCES)
    expected.update(
        f"bin/{platform}/nodes" for platform in ("linux-amd64", "linux-arm64")
    )
    allowed_dirs = {
        parent.as_posix()
        for name in expected
        for parent in Path(name).parents
        if parent.as_posix() != "."
    }
    for path in stage.rglob("*"):
        rel = path.relative_to(stage).as_posix()
        if (
            path.is_symlink()
            or not (path.is_dir() or path.is_file())
            or (path.is_dir() and rel not in allowed_dirs)
            or (path.is_file() and rel not in expected | {"SHA256SUMS"})
        ):
            raise RuntimeError("Unexpected staging content: " + rel)
    files = [stage / name for name in sorted(expected)]
    checksums = "".join(
        hashlib.sha256(path.read_bytes()).hexdigest()
        + "  "
        + path.relative_to(stage).as_posix()
        + "\n"
        for path in files
    )
    (stage / "SHA256SUMS").write_text(checksums, encoding="utf-8", newline="\n")
    args.output_dir.mkdir(parents=True, exist_ok=True)
    output = args.output_dir / "Sing-box.tar.gz"
    with tempfile.NamedTemporaryFile(
        prefix=".sing-box-build-", suffix=".tar.gz", dir=args.output_dir, delete=False
    ) as pending:
        temporary = Path(pending.name)
    try:
        # Fixed mtime in both the gzip header and every tar entry makes
        # the archive byte-for-byte reproducible for identical inputs.
        with open(temporary, "wb") as raw:
            with gzip.GzipFile(
                filename="", mode="wb", compresslevel=9, mtime=epoch, fileobj=raw
            ) as gz:
                with tarfile.open(fileobj=gz, mode="w") as archive:
                    for path in sorted(stage.rglob("*")):
                        info = archive.gettarinfo(
                            str(path),
                            arcname="Sing-box/" + path.relative_to(stage).as_posix(),
                        )
                        info.uid = info.gid = 0
                        info.uname = info.gname = "root"
                        info.mtime = epoch
                        info.mode = (
                            0o755
                            if path.is_dir()
                            or path.name in ("install.sh", "uninstall.sh", "nodes")
                            else 0o644
                        )
                        archive.addfile(
                            info,
                            io.BytesIO(path.read_bytes()) if path.is_file() else None,
                        )
        digest = hashlib.sha256(temporary.read_bytes()).hexdigest()
        os.chmod(temporary, 0o644)
        os.replace(temporary, output)
    finally:
        temporary.unlink(missing_ok=True)
    atomic_write(
        output.with_name(output.name + ".sha256"),
        (digest + "  " + output.name + "\n").encode("utf-8"),
    )
    atomic_write(
        output.with_name("Sing-box-教程.txt"),
        (ROOT / "教程.txt").read_bytes(),
    )
    print(f"Built {output} ({output.stat().st_size:,} bytes)\nSHA256 {digest}")


if __name__ == "__main__":
    main()
