"""Build the dual-adapter Windows mod and an update for existing installations."""
import argparse
import hashlib
import json
import struct
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
MOD = "AlphaDefectAdvisor"
SP = ROOT / "spirenet"


def digest(path):
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


RUNTIME = ("runtime.pack", "runtime.sha256")


def payload(archive):
    """Code updates intentionally retain the installed, compatible runtime."""
    hashes = {}
    for entry in archive.infolist():
        name = entry.filename
        if entry.is_dir() or name in (MOD + "/" + n for n in RUNTIME):
            continue
        if name in hashes or not name.startswith(MOD + "/") or ".." in name or "\\" in name:
            raise ValueError(f"Unexpected release entry {name}")
        with archive.open(entry) as stream:
            hashes[name] = hashlib.file_digest(stream, "sha256").digest()
    return hashes


def delta(previous, current, destination):
    with zipfile.ZipFile(previous) as old, zipfile.ZipFile(current) as new:
        before, after = payload(old), payload(new)
        if before.keys() - after.keys():
            raise ValueError("An overlay cannot remove obsolete files")
        temp = destination.with_suffix(".partial")
        with zipfile.ZipFile(temp, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as out:
            for name, checksum in after.items():
                if before.get(name) != checksum or name == f"{MOD}/{MOD}.json":
                    out.writestr(name, new.read(name))
        with zipfile.ZipFile(temp) as patch:
            if (before | payload(patch)) != after:
                raise ValueError("Incomplete update")
        temp.replace(destination)
        print(destination.name, destination.stat().st_size)


def settings(template):
    # Preserve the game's PCK format and engine version from the existing loader package.
    data = bytearray(template.read_bytes()[:128])
    if data[:4] != b"GDPC" or struct.unpack_from("<Q", data, 24)[0] != 128:
        raise ValueError("Expected an unencrypted game PCK with file base 128")
    index = struct.pack("<I", 3)
    for lang in ("zhs", "zht", "eng"):
        rel = f"localization/{lang}/settings_ui.json"
        raw = (ROOT / rel).read_bytes()
        json.loads(raw)
        name = f"{MOD}/{rel}".encode()
        name += bytes(-len(name) % 4)
        index += struct.pack("<I", len(name)) + name
        index += struct.pack("<QQ", len(data)-128, len(raw)) + hashlib.md5(raw).digest() + bytes(4)
        data += raw + bytes(-len(raw) % 32)
    struct.pack_into("<Q", data, 32, len(data))
    return bytes(data + index)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("base", type=Path, help="Installed dual-version loader directory with Windows runtime")
    parser.add_argument("stable", type=Path, help="Compiled v0.111.1 adapter DLL")
    parser.add_argument("output", type=Path)
    parser.add_argument("--runtime", type=Path, help="Directory with the verified runtime.pack and runtime.sha256")
    parser.add_argument("--delta", nargs=2, action="append", default=[], type=Path,
                        metavar=("PREVIOUS_FULL_ZIP", "OUTPUT_ZIP"))
    args = parser.parse_args()
    base = args.base
    runtime = args.runtime or base
    manifest = json.loads((ROOT/(MOD+".json")).read_text(encoding="utf-8"))
    version = manifest["version"]
    manifest.update(min_game_version="0.111.1", extra_dlls=[MOD+"-0.115.0.dll"])
    files = {
        MOD+".dll": ROOT/"distribution/workshop/bin/Release/net9.0/WorkshopLoader.dll",
        MOD+".pck": settings(base/(MOD+".pck")),
        MOD+".json": (json.dumps(manifest, ensure_ascii=False, indent=2)+"\n").encode(),
        MOD+"-0.115.0.dll": ROOT/"bin/Release/net9.0/AlphaDefectAdvisor.dll",
        MOD+"-0.111.1.bin": args.stable,
        "worker.py": ROOT/"worker.py", "vocab.txt": ROOT/"vocab.txt",
    }
    for name in ("LICENSE", "LICENSE-AlphaDefect.txt", "NOTICE-AlphaDefect.md"):
        files["licenses/"+name] = ROOT/name
    for folder in ("assets", "licenses", "probes", "cardstats", "spirenet/probes"):
        for path in (ROOT/folder).rglob("*"):
            if path.is_file() and "__pycache__" not in path.parts and path.suffix != ".pyc":
                files[path.relative_to(ROOT).as_posix()] = path
    for path in (SP/"spire").glob("*.py"):
        files["spirenet/spire/"+path.name] = path
    for name in ("LICENSE", "LICENSE-SpireAdvisor.txt", "NOTICE.txt", "policy.py", "vocab.json",
                 "catalog.table", "removal-ratings.table", "fair-localization-eng.table", "models/SHA256SUMS"):
        files["spirenet/"+name] = SP/name
    rows = (SP/"models/SHA256SUMS").read_text(encoding="ascii").splitlines()
    if len(rows) != 6:
        raise ValueError("Expected six standard checkpoints")
    for row in rows:
        sha, name = row.split()
        path = SP/"models"/name
        if Path(name).name != name or digest(path) != sha:
            raise ValueError(name)
        files["spirenet/models/"+name] = path
    if digest(runtime/"runtime.pack") != (runtime/"runtime.sha256").read_text().strip().lower():
        raise ValueError("Runtime checksum mismatch")
    args.output.mkdir(parents=True, exist_ok=True)
    for kind in ("Update", "Windows-x64"):
        if kind == "Windows-x64":
            for name in RUNTIME:
                files[name] = runtime/name
        dest = args.output/f"AIAdvisor-{version}-{kind}.zip"
        tmp = dest.with_suffix(".partial")
        with zipfile.ZipFile(tmp, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as archive:
            for rel, value in sorted(files.items()):
                name = MOD+"/"+rel
                if isinstance(value, bytes):
                    archive.writestr(name, value)
                else:
                    archive.write(value, name, compress_type=zipfile.ZIP_STORED if rel.endswith(".pack") else zipfile.ZIP_DEFLATED)
        with zipfile.ZipFile(tmp) as archive:
            if (bad := archive.testzip()) is not None:
                raise ValueError(bad)
        tmp.replace(dest)
        print(kind, len(files), dest.stat().st_size, digest(dest))
    for previous, destination in args.delta:
        delta(previous, dest, destination)


if __name__ == "__main__":
    main()
