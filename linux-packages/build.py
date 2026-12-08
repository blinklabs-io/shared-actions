"""Build unsigned nFPM packages in native, minimum-supported Linux environments."""

import argparse
import datetime
import fnmatch
import json
import os
import shutil
import tempfile
from pathlib import Path
from typing import Any

from common import ARCHES, NAME, TAG, contained, digest, run, state_directories, write_json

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


def copy_source(source: Path, target: Path) -> None:
    source = source.resolve()
    ignored = shutil.ignore_patterns(".git", "dist")
    for folder, directories, files in os.walk(source, followlinks=False):
        base = Path(folder)
        excluded = ignored(folder, directories + files)
        directories[:] = [name for name in directories if name not in excluded]
        for name in directories + files:
            path = base / name
            if name not in excluded and path.is_symlink():
                if os.path.isabs(os.readlink(path)):
                    raise ValueError("source symlinks must be checkout-relative")
                if not path.resolve().is_relative_to(source):
                    raise ValueError("source symlink escapes checkout")
    # Never dereference links while copying host data into the build context.
    shutil.copytree(source, target, symlinks=True, ignore=ignored)


def validate_definition(value: Any) -> None:
    if isinstance(value, dict):
        for key, item in value.items():
            if key in ("scripts", "triggers", "signature", "sign") and item:
                raise ValueError("package scripts and signatures are not supported")
            validate_definition(item)
    elif isinstance(value, list):
        for item in value:
            validate_definition(item)


def dependency_targets(definitions: dict[str, Any], binaries: list[str]) -> dict[str, list[str]]:
    result = {}
    for path, definition in definitions.items():
        if not definition.get("shared_library_dependencies", False):
            continue
        patterns = [item.get("src", "") for item in definition.get("contents", [])]
        selected = [
            binary
            for binary in binaries
            if any(fnmatch.fnmatchcase("${BINARY_DIR}/" + binary, pattern) for pattern in patterns)
        ]
        if not selected:
            raise ValueError("shared-library packages must include declared build binaries")
        result[path] = selected
    return result


def build(config_path: str, fmt: str, arch: str, version: str, out: Path) -> None:
    source = Path.cwd().resolve()
    config = json.loads(contained(source, config_path).read_text())
    if config.get("schema") != 1 or not config.get("packages"):
        raise ValueError("expected schema 1 package configuration")
    if version != "0.0.0" and not TAG.fullmatch("v" + version):
        raise ValueError("expected stable package version")
    build_command = config["build_command"]
    if (
        not isinstance(build_command, list)
        or not build_command
        or not all(isinstance(x, str) for x in build_command)
    ):
        raise ValueError("build_command must be an argument array")
    binaries = config["binaries"]
    if not binaries or not all(NAME.fullmatch(x) for x in binaries):
        raise ValueError("invalid binary names")
    revision = str(config.get("revision", 1))
    if not revision.isascii() or not revision.isdigit() or int(revision) < 1:
        raise ValueError("revision must be a positive integer")
    if config["cli_binary"] not in binaries or config["desktop_binary"] not in binaries:
        raise ValueError("CLI and desktop executables must be declared binaries")
    states = state_directories(config)
    definitions = {
        path: json.loads(contained(source, path).read_text()) for path in config["packages"]
    }
    for definition in definitions.values():
        validate_definition(definition)
    targets = dependency_targets(definitions, binaries)
    dependency_binaries = sorted({binary for selected in targets.values() for binary in selected})
    out.mkdir(parents=True, exist_ok=False)
    binary_dir, dependency_dir = out / "binaries", out / "dependencies"
    binary_dir.mkdir()
    dependency_dir.mkdir()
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
        copy_source(source, work / "source")
        dependency_commands = []
        if fmt == "deb" and dependency_binaries:
            dependency_commands.append(
                "mkdir -p debian && printf 'Source: linux-package\n' > debian/control"
            )
        for binary in dependency_binaries:
            program = "/out/binaries/" + binary
            output = "/out/dependencies/" + binary
            dependency_command = (
                "dpkg-shlibdeps -O -e" + program
                if fmt == "deb"
                else "/usr/lib/rpm/rpmdeps --requires " + program
            )
            dependency_commands.append(
                "readelf -h " + program + " > /dev/null && "
                "if readelf -d "
                + program
                + " | grep -q '(NEEDED)'; then "
                + dependency_command
                + " > "
                + output
                + "; else : > "
                + output
                + "; fi"
            )
        inner = (
            SETUP[fmt]
            + " && cp -a /source /work && cd /work && "
            + '"$@" && cp -- '
            + " ".join(binaries)
            + " /out/binaries/"
            + (" && " + " && ".join(dependency_commands) if dependency_commands else "")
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
            *build_command,
        )
    dependencies = {}
    for binary in dependency_binaries:
        raw = (dependency_dir / binary).read_text().strip()
        dependencies[binary] = (
            raw.removeprefix("shlibs:Depends=").split(", ") if fmt == "deb" else raw.splitlines()
        )
    variables = {
        "PACKAGE_VERSION": version,
        "PACKAGE_RELEASE": revision,
        "GOARCH": arch,
        "BINARY_DIR": str(binary_dir.resolve()),
        "SOURCE_DIR": str(source),
    }
    files, upgrade_packages = [], []
    for path in config["packages"]:
        package = expand(definitions[path], variables)
        package["mtime"] = datetime.datetime.fromtimestamp(
            int(epoch), datetime.timezone.utc
        ).isoformat()
        if "scripts" in package or "overrides" in package or "signature" in package:
            raise ValueError("package scripts and signatures are not supported")
        package["depends"] = package.pop("dependencies", {}).get(fmt, [])
        if package.pop("shared_library_dependencies", False):
            package["depends"] += sorted({d for b in targets[path] for d in dependencies[b] if d})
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
        older = expand(definitions[path], older_variables)
        older["mtime"] = package["mtime"]
        older["depends"] = older.pop("dependencies", {}).get(fmt, [])
        if older.pop("shared_library_dependencies", False):
            older["depends"] += sorted({d for b in targets[path] for d in dependencies[b] if d})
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
    shutil.rmtree(binary_dir)
    shutil.rmtree(dependency_dir)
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
            "state_directories": states,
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
