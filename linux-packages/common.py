"""Contracts shared by Linux package producers and repository publishers."""

import hashlib
import json
import re
import subprocess
from pathlib import Path
from typing import Any

NAME = re.compile(r"[a-z0-9][a-z0-9+.-]*\Z")
TAG = re.compile(r"v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\Z")
SHA = re.compile(r"[0-9a-f]{40}\Z")
HASH = re.compile(r"[0-9a-f]{64}\Z")
ARCHES = {"amd64": ("amd64", "x86_64"), "arm64": ("arm64", "aarch64")}


def run(*args: str, cwd: Path | None = None, env: dict[str, str] | None = None) -> str:
    result = subprocess.run(
        args,
        cwd=cwd,
        env=env,
        text=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        check=False,
    )
    if result.returncode:
        details = result.stdout + result.stderr
        raise RuntimeError(f"{args[0]} failed ({result.returncode}):\n{details[-16000:]}")
    return result.stdout.strip()


def digest(path: Path) -> str:
    with path.open("rb") as stream:
        return hashlib.file_digest(stream, "sha256").hexdigest()


def read_json(path: Path) -> Any:
    return json.loads(path.read_text())


def write_json(path: Path, value: Any) -> None:
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + "\n")


def state_directories(data: dict[str, Any]) -> list[str]:
    paths = data.get("state_directories", [".config/" + data["cli_binary"]])
    if not isinstance(paths, list) or not paths:
        raise ValueError("state_directories must be a nonempty list")
    for path in paths:
        if (
            not isinstance(path, str)
            or not re.fullmatch(r"[A-Za-z0-9._/-]+", path)
            or Path(path).is_absolute()
            or not Path(path).parts
            or ".." in Path(path).parts
        ):
            raise ValueError("invalid user state directory")
    return paths


def contained(root: Path, value: str) -> Path:
    path = Path(value)
    if path.is_absolute() or ".." in path.parts:
        raise ValueError(f"path must be checkout-relative: {value}")
    result = (root / path).resolve(strict=True)
    if not result.is_relative_to(root.resolve()) or not result.is_file():
        raise ValueError(f"path escapes checkout or is not a regular file: {value}")
    return result


def validate_manifest(data: dict[str, Any]) -> None:
    if data.get("schema") != 1 or not TAG.fullmatch(data.get("tag", "")):
        raise ValueError("expected schema 1 and a stable vMAJOR.MINOR.PATCH tag")
    if not SHA.fullmatch(data.get("commit", "")) or not re.fullmatch(
        r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", data.get("repository", "")
    ):
        raise ValueError("invalid source identity")
    if not isinstance(data.get("run_id"), int) or data["run_id"] <= 0:
        raise ValueError("invalid producing run")
    if not re.fullmatch(r"[1-9][0-9]*", data.get("revision", "")):
        raise ValueError("invalid package revision")
    for field in ("cli_binary", "desktop_binary"):
        if not NAME.fullmatch(data.get(field, "")):
            raise ValueError("invalid executable name")
    state_directories(data)
    seen = set()
    files = data.get("files", [])
    if not files:
        raise ValueError("empty package manifest")
    for item in files:
        name, arch, fmt = item["name"], item["arch"], item["format"]
        if not NAME.fullmatch(name) or arch not in ARCHES or fmt not in ("deb", "rpm"):
            raise ValueError("invalid package identity")
        filename = item["file"]
        if not re.fullmatch(r"[A-Za-z0-9_.+-]+\." + fmt, filename):
            raise ValueError("invalid package filename")
        if not HASH.fullmatch(item["sha256"]):
            raise ValueError("invalid package digest")
        identity = name, arch, fmt
        if identity in seen:
            raise ValueError("duplicate package identity")
        seen.add(identity)


def verify_bundle(root: Path, data: dict[str, Any]) -> None:
    validate_manifest(data)
    expected = {"manifest.json"}
    for item in data["files"]:
        path = contained(root, item["file"])
        if digest(path) != item["sha256"]:
            raise ValueError("package digest mismatch")
        expected.add(item["file"])
    for item in data.get("upgrade_packages", []):
        filename = item["file"]
        if not re.fullmatch(r"upgrade-[A-Za-z0-9_.+-]+\.(deb|rpm)", filename):
            raise ValueError("invalid upgrade fixture filename")
        if filename in expected or digest(contained(root, filename)) != item["sha256"]:
            raise ValueError("upgrade fixture digest mismatch")
        expected.add(filename)
    if {p.name for p in root.iterdir()} != expected:
        raise ValueError("unexpected bundle contents")
