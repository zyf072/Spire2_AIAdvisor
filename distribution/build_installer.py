"""Build full and weightless installers from a verified dual-branch payload."""
import argparse
from concurrent.futures import ThreadPoolExecutor
from hashlib import sha256
from pathlib import Path
import json
import os
import shutil
import subprocess
import tempfile
import zipfile

ROOT = Path(__file__).resolve().parents[1]
SOURCE = ROOT / "distribution/installer"
RESOURCE = "安装资源/"
ADVISOR = "AlphaDefectAdvisor"
BASELIB = "BaseLib"
PLATFORMS = (("windows", "amd64", "Windows-x64"), ("darwin", "arm64", "macOS-Apple-Silicon"))
BRANCHES = (("Stable", "0.111.1"), ("Beta", "0.115.0"))


def entry(name, executable=False):
    info = zipfile.ZipInfo(name)
    info.create_system = 3
    info.external_attr = (0o100755 if executable else 0o100644) << 16
    info.compress_type = zipfile.ZIP_STORED if name.endswith((".pack", ".gz")) else zipfile.ZIP_DEFLATED
    return info


def encode_weights(data):
    for offset in range(0, len(data), 1 << 20):
        block = data[offset:offset + (1 << 20)]
        for lane in range(4):
            yield block[lane::4]


def adapter_name(game):
    return f"{ADVISOR}-{game}." + ("bin" if game == "0.111.1" else "dll")


def include(name, windows, game):
    if name.startswith(ADVISOR + "-") and name.endswith((".bin", ".dll")):
        return name == adapter_name(game)
    if name.startswith("runtime"):
        return name.startswith("runtime." if windows else "runtime-osx-arm64.")
    if windows and name.startswith("licenses/CPython-macOS/"):
        return False
    return game != "0.111.1" or not name.startswith(("spirenet/models/FOOL-", "spirenet/probes/FOOL/"))


def build(args, platform, arch, label, branch, game, payload, update):
    windows = platform == "windows"
    manifest = json.loads((ROOT / (ADVISOR + ".json")).read_bytes())
    manifest["min_game_version"] = game
    if branch == "Beta":
        manifest["extra_dlls"] = [adapter_name(game)]
    base_version = json.loads((args.baselib / "BaseLib.json").read_bytes())["version"]
    required = next(d["min_version"] for d in manifest["dependencies"] if d["id"] == BASELIB)
    if base_version.lstrip("v") != required:
        raise ValueError(f"Expected BaseLib {required}, got {base_version}")
    version = manifest["version"]
    suffix = "-Update" if update else ""
    target = args.output / f"AIAdvisor-{version}-{branch}-v{game}-{label}{suffix}.zip"
    files = {ADVISOR: {}, BASELIB: {}}
    index = dict(Version=version, GameVersion=game, BaseVersion=base_version, Platform=platform, Files=files)
    if update:
        index["ReuseWeights"] = True
    backups = {}
    temp = target.with_suffix(".partial")
    with zipfile.ZipFile(temp, "w") as out:
        def add(mod, name, data):
            files[mod][name] = sha256(data).hexdigest()
            if name.endswith((".json", ".sha256", "/SHA256SUMS")) and len(data) < 65536:
                backups[mod + "/" + name] = data.decode("utf8")
            path = RESOURCE + mod + "/" + name
            # An extracted installer is sometimes placed directly inside mods.
            # Only the installed copy should be discoverable by the game.
            if name in {ADVISOR + ".json", BASELIB + ".json", "BaseLibCompatibilityHelper.json"}:
                out.writestr(entry(path + ".install"), data)
            elif name.endswith(".pt"):
                if update:
                    # Keep the exact installed hashes in both manifests.
                    return
                with out.open(entry(path + ".planes"), "w") as dst:
                    for chunk in encode_weights(data):
                        dst.write(chunk)
            else:
                out.writestr(entry(path), data)

        for name, expected in sorted(payload.items()):
            if not include(name, windows, game):
                continue
            data = (args.workshop / "content" / name).read_bytes()
            if sha256(data).hexdigest() != expected:
                raise ValueError(f"Payload mismatch: {name}")
            if name == ADVISOR + ".json":
                data = (json.dumps(manifest, ensure_ascii=False, indent=2) + "\n").encode()
            if name == "spirenet/models/SHA256SUMS":
                weights = [line for line in data.splitlines(keepends=True)
                           if include("spirenet/models/" + line.split()[1].decode(), windows, game)]
                data = b"".join(weights)
            add(ADVISOR, name, data)
        installed = files[ADVISOR]
        runtime = "runtime" if windows else "runtime-osx-arm64"
        required_files = [ADVISOR + ext for ext in (".dll", ".json", ".pck")] + [adapter_name(game)]
        if not all(name in installed for name in required_files + [runtime + ".pack", runtime + ".sha256"]):
            raise ValueError("Incomplete runtime or game adapter")
        if len(weights) != (5 if branch == "Stable" else 6):
            raise ValueError("Unexpected model count")
        for line in weights:
            digest, name = line.decode().split()
            if installed["spirenet/models/" + name] != digest:
                raise ValueError(name)
        for name in ("BaseLib.dll", "BaseLib.pck", "BaseLib.json",
                     "BaseLibCompatibilityHelper.dll", "BaseLibCompatibilityHelper.json"):
            add(BASELIB, name, (args.baselib / name).read_bytes())
        for name in ("Go.txt", "BaseLib.txt"):
            out.writestr(entry(RESOURCE + "许可/" + name), (args.licenses / name).read_bytes())
        out.writestr(entry(RESOURCE + "清单.json"), json.dumps(index, ensure_ascii=False, indent=2))
        guide = (SOURCE / "安装与使用.md").read_text(encoding="utf8")
        title = "正式版" if branch == "Stable" else "测试版"
        if update:
            guide = ("**更新包不含模型权重。请保留旧安装，直接选择「安装或更新」。** "
                     "安装器会校验并复用已有权重，只补下缺失或损坏的角色文件。首次安装建议下载完整包。\n\n" + guide)
        out.writestr(entry(RESOURCE + "安装与使用.md"), f"**本包适用于{title} v{game}，{label}。**\n\n" + guide)
        # Each executable carries its own branch/platform index. A damaged
        # external index must never supply the hashes used for recovery.
        embedded = json.dumps(dict(Index=index, Backups=backups), ensure_ascii=False, separators=(",", ":"))
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            for name in ("main.go", "SpireNet-v2.2.sha256"):
                shutil.copyfile(SOURCE / name, work / name)
            # Some bundled JSON starts with a UTF-8 BOM. Preserve its bytes for
            # exact recovery without inserting a literal BOM into Go source.
            literal = json.dumps(embedded, ensure_ascii=False).replace("\ufeff", "\\ufeff")
            (work / "catalog.go").write_text("package main\nfunc init() { embeddedPackage = " +
                literal + " }\n", encoding="utf8")
            env = dict(os.environ, GOOS=platform, GOARCH=arch, CGO_ENABLED="0")
            subprocess.run([str(args.go), "build", "-trimpath", "-ldflags", "-s -w",
                            "-o", "installer", "main.go", "catalog.go"], cwd=work, env=env, check=True)
            out.writestr(entry("安装或卸载.exe" if windows else RESOURCE + "安装程序", True),
                         (work / "installer").read_bytes())
        if not windows:
            launcher = '#!/bin/sh\ncd -P -- "$(dirname -- "$0")" || exit 1\nexec "./安装资源/安装程序"\n'
            out.writestr(entry("安装或卸载.command", True), launcher)
    temp.replace(target)
    print(target, flush=True)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--kind", choices=("full", "update", "both"), default="both")
    for option in ("go", "workshop", "baselib", "licenses", "output"):
        parser.add_argument("--" + option, required=True, type=lambda value: Path(value).resolve())
    args = parser.parse_args()
    catalog = (ROOT / "spirenet/models/SHA256SUMS").read_text(encoding="utf8").split()
    embedded = (SOURCE / "SpireNet-v2.2.sha256").read_text(encoding="utf8").split()
    packaged = (args.workshop / "content/spirenet/models/SHA256SUMS").read_text(encoding="utf8").split()
    if not (catalog == embedded == packaged):
        raise ValueError("Installer, game adapter and packaged SpireNet catalogs must match")
    payload = json.loads((args.workshop / "payload.json").read_text(encoding="utf-8-sig"))
    descriptions = "spirenet/fair-localization-eng.table"
    if payload.get(descriptions) != sha256((ROOT / descriptions).read_bytes()).hexdigest():
        raise ValueError("Missing or mismatched SpireNet event descriptions")
    args.output.mkdir(parents=True, exist_ok=True)
    with ThreadPoolExecutor(max_workers=4) as pool:
        jobs = []
        for platform, arch, label in PLATFORMS:
            for branch, game in BRANCHES:
                for kind in ("full", "update"):
                    if args.kind in ("both", kind):
                        jobs.append(pool.submit(build, args, platform, arch, label, branch, game, payload, kind == "update"))
        for job in jobs:
            job.result()


if __name__ == "__main__":
    main()
