"""Create a self-contained manual SSH deployment archive; never installs it."""

import argparse
import concurrent.futures
import hashlib
import io
import json
import os
import shutil
import subprocess
import tarfile
import tempfile
import urllib.request
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parent
VERSION = "1.0.7"
CORE = "1.14.4"
SOURCE_SHA256 = "0958ccd23b1ea9a141d715d15478b1e040fd04bcca19d8ff5529636b1b753e18"
ASSETS = {
    "linux-amd64": "699a1b510aa4396b2176d32d1181920399ebf1e267835da6f3b598d0f7c24968",
    "linux-arm64": "436441f76ee2f7fe21b5b2d426d3cb261a480455a704865789ad533e4273ec26",
    "windows-amd64": "99185d75d314a07dbba4a130c8ad986cbeb629a07927975636b341ca61f991df",
}
SOURCES = [
    "go.mod",
    "config.go",
    "main.go",
    "input.go",
    "manager.go",
    "install.go",
    "transaction.go",
    "upgrade.go",
    "uninstall.go",
    "cleanup.go",
    "status.go",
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
    "build.py",
    "verify.py",
    "install.sh",
    "uninstall.sh",
    "教程.txt",
    "README.md",
    "AUDIT.md",
    "LICENSE.txt",
]


def fetch(url, target, digest=None):
    if target.exists() and (
        digest is None or hashlib.sha256(target.read_bytes()).hexdigest() == digest
    ):
        return target
    req = urllib.request.Request(url, headers={"User-Agent": "Sing-box-Packager/1.0"})
    with urllib.request.urlopen(req, timeout=120) as response:
        data = response.read()
    if digest and hashlib.sha256(data).hexdigest() != digest:
        raise RuntimeError("Upstream SHA256 mismatch: " + target.name)
    target.write_bytes(data)
    return target


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--go", default="go")
    parser.add_argument("--fetch-only", action="store_true")
    parser.add_argument("--output-dir", type=Path, default=ROOT.parents[1] / "dist")
    args = parser.parse_args()
    cache = Path(os.environ.get("TEMP", "/tmp")) / "sing-box-nodes-assets-1.14.4"
    cache.mkdir(exist_ok=True)

    def asset(platform):
        ext = ".zip" if platform.startswith("windows") else ".tar.gz"
        name = f"sing-box-{CORE}-{platform}{ext}"
        return fetch(
            f"https://github.com/SagerNet/sing-box/releases/download/v{CORE}/{name}",
            cache / name,
            ASSETS[platform],
        )

    with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
        assets = dict(zip(ASSETS, pool.map(asset, ASSETS)))
    source = fetch(
        f"https://codeload.github.com/SagerNet/sing-box/tar.gz/refs/tags/v{CORE}",
        cache / f"sing-box-{CORE}-source.tar.gz",
        SOURCE_SHA256,
    )
    print("Verified upstream archives:", ", ".join(assets), flush=True)
    if args.fetch_only:
        return
    stage = ROOT / "release" / f"Sing-box-{VERSION}"
    stage.mkdir(parents=True, exist_ok=True)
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
            assert len(members) == 1
            data = archive.extractfile(members[0]).read()
            assert data[:4] == b"\x7fELF"
            (folder / "sing-box").write_bytes(data)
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
        )
    with zipfile.ZipFile(assets["windows-amd64"]) as archive:
        name = next(
            name for name in archive.namelist() if name.endswith("/sing-box.exe")
        )
        (cache / "sing-box.exe").write_bytes(archive.read(name))
    with tarfile.open(source, "r:gz") as archive:
        name = archive.getmember(f"sing-box-{CORE}/LICENSE")
        (stage / "licenses/sing-box-LICENSE.txt").write_bytes(
            archive.extractfile(name).read()
        )
    # Full GPL text and the exact tagged upstream source accompany the binaries.
    shutil.copyfile(ROOT / "LICENSE.txt", stage / "licenses/GPL-3.0.txt")
    go_root = subprocess.check_output([args.go, "env", "GOROOT"], text=True).strip()
    shutil.copyfile(Path(go_root) / "LICENSE", stage / "licenses/Go-LICENSE.txt")
    shutil.copyfile(source, stage / "source" / source.name)
    for name in SOURCES:
        shutil.copyfile(ROOT / name, stage / "source" / name)
    for name in ("install.sh", "uninstall.sh", "教程.txt", "README.md"):
        shutil.copyfile(ROOT / name, stage / name)
    manifest = {
        "version": VERSION,
        "core_version": CORE,
        "upstream": "https://github.com/SagerNet/sing-box/releases/tag/v" + CORE,
        "upstream_archive_sha256": ASSETS,
        "source_sha256": hashlib.sha256(source.read_bytes()).hexdigest(),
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
        "source/" + source.name,
    }
    expected.update("source/" + name for name in SOURCES)
    expected.update(
        f"bin/{platform}/{name}"
        for platform in ("linux-amd64", "linux-arm64")
        for name in ("nodes", "sing-box")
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
        with tarfile.open(temporary, "w:gz", compresslevel=9) as archive:
            for path in sorted(stage.rglob("*")):
                info = archive.gettarinfo(
                    str(path),
                    arcname="Sing-box/" + path.relative_to(stage).as_posix(),
                )
                info.uid = info.gid = 0
                info.uname = info.gname = "root"
                info.mode = (
                    0o755
                    if path.is_dir()
                    or path.name in ("install.sh", "uninstall.sh", "nodes", "sing-box")
                    else 0o644
                )
                archive.addfile(
                    info, io.BytesIO(path.read_bytes()) if path.is_file() else None
                )
        digest = hashlib.sha256(temporary.read_bytes()).hexdigest()
        os.replace(temporary, output)
    finally:
        temporary.unlink(missing_ok=True)
    output.with_name(output.name + ".sha256").write_text(
        digest + "  " + output.name + "\n", encoding="utf-8"
    )
    shutil.copyfile(ROOT / "教程.txt", output.with_name("Sing-box-教程.txt"))
    print(f"Built {output} ({output.stat().st_size:,} bytes)\nSHA256 {digest}")


if __name__ == "__main__":
    main()
