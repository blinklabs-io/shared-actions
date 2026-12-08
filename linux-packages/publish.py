"""Reconcile verified stable package artifacts into signed static repositories."""

import argparse
import base64
import contextlib
import datetime
import json
import os
import re
import shutil
import subprocess
import tempfile
import urllib.parse
import zipfile
from pathlib import Path
from collections.abc import Callable
from typing import Any

from common import (
    HASH,
    SHA,
    TAG,
    digest,
    read_json,
    run,
    validate_manifest,
    verify_bundle,
    write_json,
)


def github(path: str, pages: bool = False, collection: str | None = None) -> Any:
    args = ["gh", "api", path]
    if pages:
        args += ["--paginate", "--slurp"]
    result = json.loads(run(*args))
    return (
        [item for page in result for item in (page[collection] if collection else page)]
        if pages
        else result
    )


def unpack(archive: Path, target: Path) -> None:
    with zipfile.ZipFile(archive) as bundle:
        entries = bundle.infolist()
        if sum(x.file_size for x in entries) > 1024**3:
            raise ValueError("artifact exceeds 1 GiB")
        for entry in entries:
            if (
                not re.fullmatch(r"[A-Za-z0-9_.+-]+", entry.filename)
                or entry.is_dir()
                or (entry.external_attr >> 16) & 0o170000 == 0o120000
            ):
                raise ValueError("artifact contains a non-regular or nested entry")
        if len({x.filename for x in entries}) != len(entries):
            raise ValueError("duplicate artifact member")
        target.mkdir()
        bundle.extractall(target)


class Store:
    def __init__(self, bucket: str, endpoint: str):
        if not re.fullmatch(r"[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]", bucket):
            raise ValueError("invalid bucket")
        if not re.fullmatch(r"https://[a-f0-9]{32}\.r2\.cloudflarestorage\.com", endpoint):
            raise ValueError("expected an R2 S3 endpoint")
        self.args = ["aws", "--endpoint-url", endpoint, "--region", "auto", "s3api"]
        self.bucket = bucket

    def call(self, *args: str) -> str:
        return run(*self.args, *args, "--bucket", self.bucket)

    def keys(self, prefix: str) -> list[str]:
        result = json.loads(self.call("list-objects-v2", "--prefix", prefix))
        return [x["Key"] for x in result.get("Contents", [])]

    def head(self, key: str) -> dict[str, Any] | None:
        result = subprocess.run(
            [*self.args, "head-object", "--bucket", self.bucket, "--key", key],
            capture_output=True,
            text=True,
            check=False,
        )
        if result.returncode == 0:
            return json.loads(result.stdout)
        if "(404)" in result.stderr or "(NotFound)" in result.stderr:
            return None
        raise RuntimeError("R2 object lookup failed: " + result.stderr)

    def get(self, key: str, target: Path) -> None:
        target.parent.mkdir(parents=True, exist_ok=True)
        self.call("get-object", "--key", key, str(target))

    def put(
        self, key: str, source: Path, immutable: bool = True, metadata: dict[str, str] | None = None
    ) -> None:
        existing = self.head(key) if immutable else None
        if existing is not None:
            with tempfile.TemporaryDirectory() as temp:
                previous = Path(temp) / "object"
                self.get(key, previous)
                if digest(previous) != digest(source):
                    raise ValueError("refusing to overwrite published contents: " + key)
            return
        args = [
            "put-object",
            "--key",
            key,
            "--body",
            str(source),
            "--cache-control",
            "public,max-age=31536000,immutable"
            if immutable
            else "no-cache,max-age=0,must-revalidate",
        ]
        if immutable:
            args += ["--if-none-match", "*"]
        if metadata:
            args += ["--metadata", json.dumps(metadata)]
        self.call(*args)

    def delete_root(self, key: str) -> None:
        allowed = {"apt/dists/stable/" + name for name in ("Release", "Release.gpg", "InRelease")}
        allowed.update(
            "apt/dists/stable/main/binary-" + arch + "/" + name
            for arch in ("amd64", "arm64")
            for name in ("Packages", "Packages.gz")
        )
        allowed.update(
            "yum/stable/" + arch + "/repodata/" + name
            for arch in ("x86_64", "aarch64")
            for name in ("repomd.xml", "repomd.xml.asc")
        )
        if key not in allowed:
            raise ValueError("rollback may delete only mutable repository roots")
        self.call("delete-object", "--key", key)


def advance_roots(
    store: Store,
    files: list[tuple[str, Path]],
    root: Path,
    verify_public: Callable[[], None] | None = None,
) -> None:
    """Restore the last valid roots if a multi-object publication is interrupted."""
    previous: list[tuple[str, Path | None]] = []
    for index, (key, _) in enumerate(files):
        if store.head(key) is not None:
            saved = root / f"previous-root-{index}"
            store.get(key, saved)
            previous.append((key, saved))
        else:
            previous.append((key, None))
    try:
        for key, source in files:
            for attempt in range(3):
                try:
                    store.put(key, source, immutable=False)
                    check = root / "root-readback"
                    store.get(key, check)
                    if digest(check) != digest(source):
                        raise ValueError("published root differs from its source")
                    break
                except (RuntimeError, ValueError):
                    if attempt == 2:
                        raise
        if verify_public is not None:
            verify_public()
    except (RuntimeError, ValueError) as failure:
        failed_restores = []
        for key, previous_source in previous:
            for attempt in range(3):
                try:
                    if previous_source is None:
                        store.delete_root(key)
                        if store.head(key) is not None:
                            raise ValueError("new root still exists after rollback")
                    else:
                        store.put(key, previous_source, immutable=False)
                        check = root / "rollback-readback"
                        store.get(key, check)
                        if digest(check) != digest(previous_source):
                            raise ValueError("restored root differs from its saved contents")
                    break
                except (RuntimeError, ValueError) as restore_error:
                    if attempt == 2:
                        failed_restores.append(key + ": " + str(restore_error))
        if failed_restores:
            raise RuntimeError(
                str(failure) + "; rollback failures: " + "; ".join(failed_restores)
            ) from failure
        raise


def source_bundles(spec: dict[str, Any], release: dict[str, Any], root: Path) -> list[Path]:
    repo, tag = spec["repository"], release["tag_name"]
    ref = github(f"repos/{repo}/commits/{urllib.parse.quote(tag, safe='')}")
    commit = ref["sha"]
    runs = github(
        f"repos/{repo}/actions/workflows/{spec['producer_workflow']}/runs"
        f"?head_sha={commit}&event=push&status=success&per_page=100",
        pages=True,
        collection="workflow_runs",
    )
    candidates = [r for r in runs if r["head_branch"] == tag]
    if not candidates:
        raise ValueError("no successful stable-tag package producer for " + tag)
    producer = max(candidates, key=lambda r: r["id"])
    artifacts = github(
        f"repos/{repo}/actions/runs/{producer['id']}/artifacts?per_page=100",
        pages=True,
        collection="artifacts",
    )
    paths = []
    for fmt in ("deb", "rpm"):
        for arch in ("amd64", "arm64"):
            name = f"linux-packages-{fmt}-{arch}"
            matches = [a for a in artifacts if a["name"] == name and not a["expired"]]
            if len(matches) != 1:
                raise ValueError("missing, ambiguous, or expired package artifact: " + name)
            artifact = matches[0]
            archive = root / (name + ".zip")
            with archive.open("wb") as stream:
                subprocess.run(
                    ["gh", "api", f"repos/{repo}/actions/artifacts/{artifact['id']}/zip"],
                    stdout=stream,
                    check=True,
                )
            bundle = root / name
            unpack(archive, bundle)
            archive.unlink()
            manifest = read_json(bundle / "manifest.json")
            verify_bundle(bundle, manifest)
            if (
                manifest["repository"],
                manifest["tag"],
                manifest["commit"],
                manifest["run_id"],
            ) != (repo, tag, commit, producer["id"]):
                raise ValueError("package manifest source does not match the release run")
            expected = {(p, arch, fmt) for p in spec["packages"]}
            if {(p["name"], p["arch"], p["format"]) for p in manifest["files"]} != expected:
                raise ValueError("package set does not match the publication allowlist")
            for entry in ["manifest.json"] + [p["file"] for p in manifest["files"]]:
                run(
                    "gh",
                    "attestation",
                    "verify",
                    str(bundle / entry),
                    "--repo",
                    repo,
                    "--signer-workflow",
                    spec["signer_workflow"],
                    "--signer-digest",
                    spec["signer_digest"],
                    "--source-digest",
                    commit,
                    "--source-ref",
                    "refs/tags/" + tag,
                    "--deny-self-hosted-runners",
                )
            paths.append(bundle)
    return paths


def package_fields(path: Path, fmt: str) -> tuple[str, str, str]:
    if fmt == "deb":
        fields = tuple(
            run("dpkg-deb", "-f", str(path), field)
            for field in ("Package", "Version", "Architecture")
        )
        with tempfile.TemporaryDirectory() as temp:
            run("dpkg-deb", "--control", str(path), temp)
            if {p.name for p in Path(temp).iterdir()} - {"control", "md5sums", "conffiles"}:
                raise ValueError("maintainer scripts are not permitted")
        return fields  # type: ignore[return-value]
    scripts = run("rpm", "-qp", "--scripts", "--triggers", str(path))
    if scripts:
        raise ValueError("RPM scripts are not permitted")
    return tuple(
        run("rpm", "-qp", "--qf", field, str(path))
        for field in ("%{NAME}", "%{VERSION}-%{RELEASE}", "%{ARCH}")
    )  # type: ignore[return-value]


class Signer:
    def __init__(self, root: Path, key: Path, fingerprint: str, passphrase: Path):
        if not re.fullmatch(r"[A-F0-9]{40}", fingerprint):
            raise ValueError("expected the full signing fingerprint")
        self.home = root / "gnupg"
        self.home.mkdir(mode=0o700)
        os.environ["GNUPGHOME"] = str(self.home)
        self.fingerprint, self.passphrase = fingerprint, passphrase
        run("gpg", "--batch", "--import", str(key))
        self.public = root / "blinklabs-packages.asc"
        self.public.write_text(run("gpg", "--armor", "--export", fingerprint) + "\n")
        if "BEGIN PGP PUBLIC KEY" not in self.public.read_text():
            raise ValueError("signing fingerprint is not present in the keyring")
        self.rpmdb = root / "rpmdb"
        run("rpm", "--dbpath", str(self.rpmdb), "--initdb")
        run("rpm", "--dbpath", str(self.rpmdb), "--import", str(self.public))

    def sign(self, source: Path, clear: bool = False) -> Path:
        target = source.with_name("InRelease" if clear else source.name + ".asc")
        run(
            "gpg",
            "--batch",
            "--yes",
            "--pinentry-mode",
            "loopback",
            "--passphrase-file",
            str(self.passphrase),
            "--local-user",
            self.fingerprint,
            "--digest-algo",
            "SHA256",
            "--armor",
            "--output",
            str(target),
            "--clearsign" if clear else "--detach-sign",
            str(source),
        )
        if clear:
            run("gpg", "--batch", "--verify", str(target))
        else:
            run("gpg", "--batch", "--verify", str(target), str(source))
        return target

    def rpm(self, path: Path) -> None:
        run(
            "rpmsign",
            "--define",
            "_signature gpg",
            "--define",
            "_gpg_name " + self.fingerprint,
            "--define",
            "_gpg_digest_algo sha256",
            "--define",
            "__gpg /usr/bin/gpg",
            "--define",
            "_gpg_sign_cmd_extra_args --batch --pinentry-mode loopback --passphrase-file "
            + str(self.passphrase),
            "--addsign",
            str(path),
        )
        self.verify_rpm(path)

    def verify_rpm(self, path: Path) -> None:
        result = run("rpmkeys", "--dbpath", str(self.rpmdb), "--checksig", str(path))
        if "digests signatures OK" not in result:
            raise ValueError("RPM signature verification failed")

    def binding(self, statement: dict[str, str], signature: str | None = None) -> str:
        with tempfile.TemporaryDirectory(dir=self.home) as temp:
            source = Path(temp) / "binding.json"
            write_json(source, statement)
            if signature is None:
                return base64.b64encode(self.sign(source).read_bytes()).decode("ascii")
            signed = source.with_suffix(".asc")
            signed.write_bytes(base64.b64decode(signature, validate=True))
            status = run("gpg", "--batch", "--status-fd", "1", "--verify", str(signed), str(source))
            valid = [
                line.split()
                for line in status.splitlines()
                if line.startswith("[GNUPG:] VALIDSIG ")
            ]
            if not any(self.fingerprint in (line[2], line[-1]) for line in valid):
                raise ValueError("package binding was not signed by the configured key")
            return signature


@contextlib.contextmanager
def signing(root: Path, key: Path, fingerprint: str, passphrase: Path):
    try:
        yield Signer(root, key, fingerprint, passphrase)
    finally:
        run("gpgconf", "--homedir", str(root / "gnupg"), "--kill", "gpg-agent")


def stage(store: Store, signer: Signer, bundles: list[Path], root: Path) -> None:
    inventory: dict[str, Any] = {}
    packages = []
    for bundle in bundles:
        manifest = read_json(bundle / "manifest.json")
        inventory.update(
            {
                k: manifest[k]
                for k in (
                    "schema",
                    "repository",
                    "tag",
                    "commit",
                    "run_id",
                    "revision",
                    "cli_binary",
                    "desktop_binary",
                )
            }
        )
        for item in manifest["files"]:
            path = bundle / item["file"]
            expected_arch = (
                item["arch"]
                if item["format"] == "deb"
                else {"amd64": "x86_64", "arm64": "aarch64"}[item["arch"]]
            )
            if package_fields(path, item["format"]) != (
                item["name"],
                manifest["tag"][1:] + "-" + manifest["revision"],
                expected_arch,
            ):
                raise ValueError("package metadata differs from manifest")
            prefix = (
                "apt/pool/" if item["format"] == "deb" else f"yum/stable/{expected_arch}/Packages/"
            )
            key = prefix + item["file"]
            existing = store.head(key)
            if existing is not None:
                metadata = existing.get("Metadata", {})
                if metadata.get("source-sha256") != item["sha256"]:
                    raise ValueError("published package conflicts with source artifact")
                store.get(key, path)
                if (
                    not HASH.fullmatch(metadata.get("sha256", ""))
                    or digest(path) != metadata["sha256"]
                ):
                    raise ValueError("stored package digest mismatch")
                signer.binding(
                    {
                        "key": key,
                        "repository": manifest["repository"],
                        "commit": manifest["commit"],
                        "source_sha256": item["sha256"],
                        "sha256": digest(path),
                    },
                    metadata["binding"],
                )
                if item["format"] == "deb" and digest(path) != item["sha256"]:
                    raise ValueError("stored DEB differs from the verified producer artifact")
                if item["format"] == "rpm":
                    signer.verify_rpm(path)
            else:
                if item["format"] == "rpm":
                    signer.rpm(path)
                metadata = {"source-sha256": item["sha256"], "sha256": digest(path)}
                metadata["binding"] = signer.binding(
                    {
                        "key": key,
                        "repository": manifest["repository"],
                        "commit": manifest["commit"],
                        "source_sha256": item["sha256"],
                        "sha256": digest(path),
                    }
                )
                store.put(key, path, metadata=metadata)
            packages.append(
                {**item, "key": key, "sha256": digest(path), "size": path.stat().st_size}
            )
    inventory["files"] = packages
    record = root / "inventory.json"
    write_json(record, inventory)
    key = f"inventory/{inventory['repository']}/{inventory['tag']}.json"
    store.put(
        key, record, metadata={"binding": signer.binding({"key": key, "sha256": digest(record)})}
    )


def indexes(
    store: Store,
    signer: Signer,
    root: Path,
    specs: list[dict[str, Any]],
    public_url: str | None = None,
) -> None:
    tree = root / "repository"
    tree.mkdir()
    entries: dict[str, dict[str, Any]] = {}
    for number, key in enumerate(store.keys("inventory/")):
        if not re.fullmatch(r"inventory/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/v[0-9.]+\.json", key):
            raise ValueError("unexpected inventory key")
        record = root / f"inventory-{number}.json"
        store.get(key, record)
        metadata = store.head(key)
        if metadata is None:
            raise ValueError("inventory disappeared during reconciliation")
        signer.binding({"key": key, "sha256": digest(record)}, metadata["Metadata"]["binding"])
        data = read_json(record)
        validate_manifest(data)
        allowed = next((s for s in specs if s["repository"] == data["repository"]), None)
        if allowed is None or key != f"inventory/{data['repository']}/{data['tag']}.json":
            raise ValueError("inventory source is not allowlisted")
        expected_packages = {
            (p, a, f)
            for p in allowed["packages"]
            for a in ("amd64", "arm64")
            for f in ("deb", "rpm")
        }
        if {(p["name"], p["arch"], p["format"]) for p in data["files"]} != expected_packages:
            raise ValueError("inventory package set differs from the source allowlist")
        for item in data["files"]:
            arch = {"amd64": "x86_64", "arm64": "aarch64"}[item["arch"]]
            expected = (
                "apt/pool/" if item["format"] == "deb" else f"yum/stable/{arch}/Packages/"
            ) + item["file"]
            if item["key"] != expected:
                raise ValueError("invalid inventory package key")
            if not isinstance(item.get("size"), int) or not 0 < item["size"] <= 1024**3:
                raise ValueError("invalid authenticated package size")
            if expected in entries:
                raise ValueError("package occurs in multiple release inventories")
            entries[expected] = item
    if not entries:
        return
    apt = tree / "apt"
    stable = apt / "dists/stable"

    def download_group(fmt: str, arch: str) -> None:
        selected = [p for p in entries.values() if p["format"] == fmt and p["arch"] == arch]
        # Retain one format/architecture at a time, reserving room for generated
        # metadata and rollback snapshots. Large repositories need a larger runner.
        budget = shutil.disk_usage(root).free * 3 // 4
        if sum(p["size"] for p in selected) > budget:
            raise ValueError(
                "index group exceeds scratch budget; provision a larger publisher runner"
            )
        for item in selected:
            metadata = store.head(item["key"])
            if metadata is None or metadata.get("ContentLength") != item["size"]:
                raise ValueError("stored package size differs from authenticated inventory")
            target = tree / item["key"]
            store.get(item["key"], target)
            if target.stat().st_size != item["size"] or digest(target) != item["sha256"]:
                raise ValueError("stored package digest mismatch")
            if fmt == "rpm":
                signer.verify_rpm(target)

    for arch in ("amd64", "arm64"):
        download_group("deb", arch)
        folder = stable / "main" / ("binary-" + arch)
        folder.mkdir(parents=True)
        contents = run("apt-ftparchive", "-a", arch, "packages", "pool", cwd=apt) + "\n"
        packages = folder / "Packages"
        packages.write_text(contents)
        with (folder / "Packages.gz").open("wb") as stream:
            subprocess.run(["gzip", "-n", "-c", str(packages)], stdout=stream, check=True)
        for path in (packages, folder / "Packages.gz"):
            by_hash = folder / "by-hash/SHA256" / digest(path)
            by_hash.parent.mkdir(parents=True, exist_ok=True)
            shutil.copyfile(path, by_hash)
        shutil.rmtree(apt / "pool")
    expiry = (datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(days=7)).strftime(
        "%a, %d %b %Y %H:%M:%S +0000"
    )
    release = stable / "Release"
    release.write_text(
        "Valid-Until: "
        + expiry
        + "\n"
        + run(
            "apt-ftparchive",
            "-o",
            "APT::FTPArchive::Release::Origin=Blink Labs",
            "-o",
            "APT::FTPArchive::Release::Suite=stable",
            "-o",
            "APT::FTPArchive::Release::Codename=stable",
            "-o",
            "APT::FTPArchive::Release::Architectures=amd64 arm64",
            "-o",
            "APT::FTPArchive::Release::Components=main",
            "-o",
            "APT::FTPArchive::Release::Acquire-By-Hash=yes",
            "release",
            "dists/stable",
            cwd=apt,
        )
        + "\n"
    )
    signer.sign(release, clear=True)
    detached = signer.sign(release)
    detached.rename(release.with_suffix(".gpg"))
    for arch, rpm_arch in (("amd64", "x86_64"), ("arm64", "aarch64")):
        download_group("rpm", arch)
        repo = tree / "yum/stable" / rpm_arch
        if repo.exists():
            run("createrepo_c", "--checksum", "sha256", "--unique-md-filenames", str(repo))
            signer.sign(repo / "repodata/repomd.xml")
            shutil.rmtree(repo / "Packages")
    # Preserve every previous metadata object. Only roots and non-hash indexes change.
    mutable = []
    for path in sorted(tree.rglob("*")):
        if not path.is_file() or "/pool/" in str(path) or "/Packages/" in str(path):
            continue
        key = str(path.relative_to(tree))
        if "by-hash/" in key or ("repodata/" in key and not path.name.startswith("repomd.xml")):
            store.put(key, path)
        else:
            mutable.append((key, path))
    order = {
        "Packages": 0,
        "Packages.gz": 0,
        "Release": 1,
        "Release.gpg": 2,
        "repomd.xml.asc": 2,
        "repomd.xml": 3,
        "InRelease": 4,
    }
    store.put("keys/blinklabs-packages.asc", signer.public, immutable=False)

    def verify_public() -> None:
        if public_url is None:
            return
        for _, path in mutable:
            if path.name not in (
                "InRelease",
                "Release",
                "Release.gpg",
                "repomd.xml",
                "repomd.xml.asc",
            ):
                continue
            key = str(path.relative_to(tree))
            received = root / "public-readback"
            for attempt in range(3):
                run(
                    "curl",
                    "--proto",
                    "=https",
                    "--fail",
                    "--silent",
                    "--show-error",
                    "--max-time",
                    "30",
                    "--retry",
                    "2",
                    "--retry-all-errors",
                    "--output",
                    str(received),
                    public_url + "/" + key,
                )
                if digest(received) == digest(path):
                    break
                if attempt == 2:
                    raise ValueError("public repository root is stale or differs from publication")

    advance_roots(
        store, sorted(mutable, key=lambda p: order.get(p[1].name, 0)), root, verify_public
    )


def reconcile(config: dict[str, Any], key: Path, passphrase: Path) -> None:
    specs = config["repositories"]
    for spec in specs:
        if not re.fullmatch(r"[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+", spec["repository"]):
            raise ValueError("invalid repository allowlist")
        if not SHA.fullmatch(spec["signer_digest"]):
            raise ValueError("signer_digest must pin a reviewed workflow commit")
        parsed_since = datetime.datetime.strptime(spec["since"], "%Y-%m-%dT%H:%M:%SZ")
        if parsed_since.strftime("%Y-%m-%dT%H:%M:%SZ") != spec["since"]:
            raise ValueError("since must be a canonical UTC timestamp")
        if not re.fullmatch(r"[A-Za-z0-9_.-]+\.ya?ml", spec["producer_workflow"]):
            raise ValueError("producer_workflow must be a workflow filename")
        if github(f"repos/{spec['repository']}").get("private") is not False:
            raise ValueError("public package repositories accept only public source repositories")
    if not re.fullmatch(r"https://[A-Za-z0-9.-]+", config["public_url"]):
        raise ValueError("public_url must be an HTTPS origin without a path")
    store = Store(config["bucket"], config["endpoint"])
    if not store.keys("inventory/"):
        roots = ["apt/dists/stable/InRelease", "apt/dists/stable/Release"] + [
            "yum/stable/" + arch + "/repodata/repomd.xml" for arch in ("x86_64", "aarch64")
        ]
        if any(store.head(root) is not None for root in roots):
            raise ValueError(
                "existing repository roots require an authenticated inventory migration"
            )
    with tempfile.TemporaryDirectory(prefix="linux-repository-") as temp:
        root = Path(temp)
        with signing(root, key, config["fingerprint"], passphrase) as signer:
            failures = []
            for spec in specs:
                try:
                    releases = github(
                        f"repos/{spec['repository']}/releases?per_page=100", pages=True
                    )
                except (RuntimeError, ValueError) as error:
                    failures.append(spec["repository"] + ": " + str(error))
                    continue
                for release in sorted(releases, key=lambda x: x["published_at"] or ""):
                    if (
                        release["draft"]
                        or release["prerelease"]
                        or not TAG.fullmatch(release["tag_name"])
                    ):
                        continue
                    if release["published_at"] < spec["since"]:
                        continue
                    inventory = f"inventory/{spec['repository']}/{release['tag_name']}.json"
                    if store.head(inventory) is not None:
                        continue
                    try:
                        with tempfile.TemporaryDirectory(dir=root, prefix="release-") as work:
                            stage(
                                store, signer, source_bundles(spec, release, Path(work)), Path(work)
                            )
                    except Exception as error:
                        # Report any failed new input after refreshing committed
                        # releases; index authentication/publication still fail closed.
                        failures.append(
                            spec["repository"]
                            + " "
                            + release["tag_name"]
                            + ": "
                            + type(error).__name__
                            + ": "
                            + str(error)
                        )
            indexes(store, signer, root, specs, config["public_url"])
            if failures:
                raise RuntimeError("new releases remain unpublished: " + "; ".join(failures))


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("config", type=Path)
    parser.add_argument("key", type=Path)
    parser.add_argument("passphrase", type=Path)
    args = parser.parse_args()
    reconcile(read_json(args.config), args.key, args.passphrase)
