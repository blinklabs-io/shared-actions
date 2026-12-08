"""Build unsigned nFPM packages in native, minimum-supported Linux environments."""

import argparse
import datetime
import json
import os
import shutil
import tempfile
from pathlib import Path
from typing import Any

from common import ARCHES, NAME, TAG, contained, digest, run, write_json

BASES = {"deb": "debian:12-slim", "rpm": "rockylinux:9"}
SETUP = {
    "deb": "apt-get update && apt-get install -y --no-install-recommends "
    "build-essential ca-certificates git pkg-config libgl1-mesa-dev xorg-dev "
    "libwayland-dev libxkbcommon-dev wayland-protocols dpkg-dev",
    "rpm": "dnf install -y dnf-plugins-core && dnf config-manager --set-enabled crb && "
    "dnf install -y gcc gcc-c++ make git ca-certificates pkgconf-pkg-config "
    "mesa-libGL-devel libX11-devel libXcursor-devel libXrandr-devel libXinerama-devel "
    "libXi-devel libXxf86vm-devel wayland-devel wayland-protocols-devel "
    "libxkbcommon-devel rpm-build",
}


def expand(value: Any, variables: dict[str, str]) -> Any:
    if isinstance(value, str):
        for key, replacement in variables.items():
            value = value.replace("${" + key + "}", replacement)
        if "${" in value:
            raise ValueError("unknown package template variable")
        return value
    if isinstance(value, list):
        return [expand(v, variables) for v in value]
    if isinstance(value, dict):
        return {k: expand(v, variables) for k, v in value.items()}
    return value


def build(config_path: str, fmt: str, arch: str, version: str, out: Path) -> None:
    source = Path.cwd().resolve()
    config = json.loads(contained(source, config_path).read_text())
    if config.get("schema") != 1 or not config.get("packages"):
        raise ValueError("expected schema 1 package configuration")
    if version != "0.0.0" and not TAG.fullmatch("v" + version):
        raise ValueError("expected stable package version")
    command = config["build_command"]
    if not isinstance(command, list) or not command or not all(isinstance(x, str) for x in command):
        raise ValueError("build_command must be an argument array")
    binaries = config["binaries"]
    if not binaries or not all(NAME.fullmatch(x) for x in binaries):
        raise ValueError("invalid binary names")
    revision = str(config.get("revision", 1))
    if not revision.isascii() or not revision.isdigit() or int(revision) < 1:
        raise ValueError("revision must be a positive integer")
    if config["cli_binary"] not in binaries or config["desktop_binary"] not in binaries:
        raise ValueError("CLI and desktop executables must be declared binaries")
    out.mkdir(parents=True, exist_ok=False)
    sdk = run("go", "env", "GOROOT")
    if run("go", "env", "GOARCH") != arch:
        raise ValueError("CGO packages require a native architecture runner")
    image = BASES[fmt]
    run("docker", "pull", image)
    image_id = run("docker", "image", "inspect", "--format", "{{.Id}}", image)
    epoch = run("git", "log", "-1", "--format=%ct")
    commit = run("git", "rev-parse", "HEAD")
    with tempfile.TemporaryDirectory(prefix="linux-package-build-") as temp:
        work = Path(temp)
        # The container mutates only this copy; Makefiles may tidy modules.
        shutil.copytree(source, work / "source", ignore=shutil.ignore_patterns(".git", "dist"))
        inner = (
            SETUP[fmt]
            + " && cp -a /source /work && cd /work && "
            + '"$@" && cp -- '
            + " ".join(binaries)
            + " /out/ && "
            + (
                "mkdir -p debian && printf 'Source: linux-package\n' > debian/control && "
                "dpkg-shlibdeps -O -e/out/" + binaries[-1] + " > /out/dependencies.txt"
                if fmt == "deb"
                else "/usr/lib/rpm/rpmdeps --requires /out/"
                + binaries[-1]
                + " > /out/dependencies.txt"
            )
        )
        run(
            "docker",
            "run",
            "--rm",
            "--security-opt=no-new-privileges",
            "--mount",
            f"type=bind,src={work / 'source'},dst=/source,readonly",
            "--mount",
            f"type=bind,src={sdk},dst=/opt/go,readonly",
            "--mount",
            f"type=bind,src={out.resolve()},dst=/out",
            "--env",
            "PATH=/opt/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
            "--env",
            "GOTOOLCHAIN=local",
            "--env",
            f"VERSION={version}",
            "--env",
            f"COMMIT_HASH={commit[:7]}",
            "--env",
            f"SOURCE_DATE_EPOCH={epoch}",
            image_id,
            "bash",
            "-euc",
            inner,
            "build",
            *command,
        )
    raw_deps = (out / "dependencies.txt").read_text().strip()
    deps = (
        raw_deps.removeprefix("shlibs:Depends=").split(", ")
        if fmt == "deb"
        else raw_deps.splitlines()
    )
    variables = {
        "PACKAGE_VERSION": version,
        "PACKAGE_RELEASE": revision,
        "GOARCH": arch,
        "BINARY_DIR": str(out.resolve()),
        "SOURCE_DIR": str(source),
    }
    files, upgrade_packages = [], []
    for path in config["packages"]:
        package = expand(json.loads(contained(source, path).read_text()), variables)
        package["mtime"] = datetime.datetime.fromtimestamp(
            int(epoch), datetime.timezone.utc
        ).isoformat()
        if "scripts" in package or "overrides" in package or "signature" in package:
            raise ValueError("package scripts and signatures are not supported")
        package["depends"] = package.pop("dependencies", {}).get(fmt, [])
        if package.pop("shared_library_dependencies", False):
            package["depends"] += [d for d in deps if d]
        name = package["name"]
        if not NAME.fullmatch(name):
            raise ValueError("invalid package name")
        filename = f"{name}_{version}-{revision}_{ARCHES[arch][fmt == 'rpm']}.{fmt}"
        with tempfile.NamedTemporaryFile(mode="w", suffix=".json") as rendered:
            json.dump(package, rendered)
            rendered.flush()
            run(
                "nfpm",
                "package",
                "--config",
                rendered.name,
                "--packager",
                fmt,
                "--target",
                str(out / filename),
            )
        files.append(
            {
                "name": name,
                "arch": arch,
                "format": fmt,
                "file": filename,
                "sha256": digest(out / filename),
            }
        )
        older_variables = {**variables, "PACKAGE_RELEASE": str(int(revision) - 1)}
        older = expand(json.loads(contained(source, path).read_text()), older_variables)
        older["mtime"] = package["mtime"]
        older["depends"] = older.pop("dependencies", {}).get(fmt, [])
        if older.pop("shared_library_dependencies", False):
            older["depends"] += [d for d in deps if d]
        older_filename = "upgrade-" + filename
        with tempfile.NamedTemporaryFile(mode="w", suffix=".json") as rendered:
            json.dump(older, rendered)
            rendered.flush()
            run(
                "nfpm",
                "package",
                "--config",
                rendered.name,
                "--packager",
                fmt,
                "--target",
                str(out / older_filename),
            )
        upgrade_packages.append({"file": older_filename, "sha256": digest(out / older_filename)})
    for binary in binaries + ["dependencies.txt"]:
        (out / binary).unlink()
    write_json(
        out / "manifest.json",
        {
            "schema": 1,
            "repository": os.environ["GITHUB_REPOSITORY"],
            "tag": "v" + version,
            "commit": commit,
            "run_id": int(os.environ["GITHUB_RUN_ID"]),
            "files": files,
            "upgrade_packages": upgrade_packages,
            "revision": revision,
            "cli_binary": config["cli_binary"],
            "desktop_binary": config["desktop_binary"],
            "state_directories": config.get(
                "state_directories", [".config/" + config["cli_binary"]]
            ),
            "build_image": image_id,
            "source_date_epoch": int(epoch),
        },
    )


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("config")
    parser.add_argument("format", choices=("deb", "rpm"))
    parser.add_argument("architecture", choices=ARCHES)
    parser.add_argument("version")
    parser.add_argument("output", type=Path)
    args = parser.parse_args()
    build(args.config, args.format, args.architecture, args.version, args.output)
