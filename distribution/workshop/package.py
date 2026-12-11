"""Merge verified installer payloads and the current adapters into one Workshop item."""
import argparse
import hashlib
import json
import shutil
import zipfile
from pathlib import Path, PurePosixPath


MOD = "AlphaDefectAdvisor"
VERSIONS = ("0.111.1", "0.115.0")


def adapter_name(v):
    return f"{MOD}-{v}." + ("bin" if v == VERSIONS[0] else "dll")


def sha256(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def package(installers, adapters, loader, output):
    output.mkdir(parents=True, exist_ok=False)
    hashes = {}
    matrix = set()
    releases = set()
    checkpoints = {}
    for installer in installers:
        with zipfile.ZipFile(installer) as archive:
            prefix = "安装资源/"
            index = json.loads(archive.read(prefix + "清单.json"))
            manifest_path = prefix + MOD + "/" + MOD + ".json"
            if manifest_path + ".install" in archive.namelist():
                manifest_path += ".install"
            raw_manifest = archive.read(manifest_path)
            if hashlib.sha256(raw_manifest).hexdigest() != index["Files"][MOD][MOD + ".json"]:
                raise ValueError(f"Manifest checksum mismatch in {installer}")
            manifest = json.loads(raw_manifest)
            version = manifest["min_game_version"]
            if version not in VERSIONS or manifest["version"] != index["Version"]:
                raise ValueError(f"Unexpected manifest in {installer}")
            matrix.add((version, index["Platform"]))
            releases.add(index["Version"])
            files = index["Files"][MOD]
            for name, digest in files.items():
                if name == "spirenet/models/SHA256SUMS":
                    data = archive.read(prefix + MOD + "/" + name)
                    if hashlib.sha256(data).hexdigest() != digest:
                        raise ValueError("SpireNet manifest checksum mismatch")
                    for line in data.decode("ascii").splitlines():
                        checksum, filename = line.split()
                        if files.get("spirenet/models/" + filename) != checksum or checkpoints.setdefault(filename, checksum) != checksum:
                            raise ValueError(f"Conflicting checkpoint: {filename}")
                    continue
                if name.startswith("models/"):
                    raise ValueError(f"Unexpected bundled AlphaDefect file: {name}")
                if name in (MOD + ".dll", MOD + ".json", *(adapter_name(v) for v in VERSIONS)):
                    continue
                path = PurePosixPath(name)
                if path.is_absolute() or ".." in path.parts or "\\" in name or ":" in name:
                    raise ValueError(f"Invalid package path {name}")
                if name in hashes:
                    if hashes[name] != digest:
                        raise ValueError(f"Conflicting shared file {name}")
                    continue
                dest = output / name
                dest.parent.mkdir(exist_ok=True, parents=True)
                member = prefix + MOD + "/" + name
                if name.endswith(".pt") and member + ".planes" in archive.namelist():
                    with archive.open(member + ".planes") as src, dest.open("xb") as dst:
                        while block := src.read(1 << 20):
                            raw = bytearray(len(block))
                            start = 0
                            for lane in range(4):
                                end = start + len(range(lane, len(block), 4))
                                raw[lane::4] = block[start:end]
                                start = end
                            dst.write(raw)
                else:
                    with archive.open(member) as src, dest.open("xb") as dst:
                        shutil.copyfileobj(src, dst)
                if sha256(dest) != digest:
                    raise ValueError(f"Checksum mismatch for {name}")
                hashes[name] = digest
    if matrix != {(v, p) for v in VERSIONS for p in ("windows", "darwin")}:
        raise ValueError(f"Incomplete build matrix {matrix}")
    for pack in ("runtime", "runtime-osx-arm64"):
        if hashes[pack + ".pack"] != (output / (pack + ".sha256")).read_text().strip().lower():
            raise ValueError(f"Invalid runtime {pack}")
    for version, binary in zip(VERSIONS, adapters, strict=True):
        shutil.copyfile(binary, output / adapter_name(version))
    shutil.copyfile(loader, output / (MOD + ".dll"))
    if len(releases) != 1 or len(checkpoints) != 6:
        raise ValueError("Expected one mod version and all six SpireNet checkpoints")
    records = "".join(f"{digest}  {name}\n" for name, digest in sorted(checkpoints.items()))
    (output / "spirenet/models/SHA256SUMS").write_text(records, encoding="ascii")
    manifest["min_game_version"] = VERSIONS[0]
    manifest["extra_dlls"] = [adapter_name(VERSIONS[1])]
    manifest["name"] = "AI决策学习 | AI Decision Tutor"
    manifest["description"] = ("单人和联机均可查看本机角色的 AI 建议。联机时只有安装并启用本模组的玩家能看到自己角色的建议。"
                               "单人可用 F7/F8 切换全程或战斗接管。可在菜单中查询卡牌选取率。 "
                               "Get AI advice for your own character in solo and co-op runs. Only players with the mod enabled see their own advice. Play manually in co-op, "
                               "toggle full-run or combat control with F7/F8 in solo, and browse card pick rates.")
    (output / (MOD + ".json")).write_text(json.dumps(manifest, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--installers", nargs=4, type=Path, required=True)
    parser.add_argument("--adapters", nargs=2, type=Path, required=True, metavar=("STABLE", "BETA"))
    parser.add_argument("--loader", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    args = parser.parse_args()
    package(args.installers, args.adapters, args.loader, args.output)
