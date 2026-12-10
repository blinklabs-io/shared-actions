"""Exercise real package signatures, indexes, and package-manager verification."""

import importlib.util
import os
import platform
import shutil
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "linux-packages"))
from common import digest, read_json, run, write_json

spec = importlib.util.spec_from_file_location(
    "linux_publish", Path(__file__).resolve().parents[1] / "linux-packages/publish.py"
)
assert spec is not None and spec.loader is not None
publish = importlib.util.module_from_spec(spec)
spec.loader.exec_module(publish)


class FilesystemStore:
    def __init__(self, root):
        self.root = root
        self.metadata = {}
        self.writes = []

    def keys(self, prefix):
        return [
            str(p.relative_to(self.root))
            for p in self.root.rglob("*")
            if p.is_file() and str(p.relative_to(self.root)).startswith(prefix)
        ]

    def head(self, key):
        path = self.root / key
        return (
            {"Metadata": self.metadata.get(key, {}), "ContentLength": path.stat().st_size}
            if path.exists()
            else None
        )

    def get(self, key, target):
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(self.root / key, target)

    def put(self, key, source, immutable=True, metadata=None):
        target = self.root / key
        if immutable and target.exists():
            if digest(source) != digest(target):
                raise ValueError("immutable conflict")
            return
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(source, target)
        self.metadata[key] = metadata or {}
        self.writes.append(key)

    def delete_root(self, key):
        (self.root / key).unlink(missing_ok=True)
        self.metadata.pop(key, None)


class RepositoryIntegration(unittest.TestCase):
    def test_signed_clients_and_reconciliation(self):
        for tool in (
            "nfpm",
            "rpm",
            "rpmsign",
            "rpmkeys",
            "gpg",
            "gpgconf",
            "apt-ftparchive",
            "dnf",
        ):
            self.assertIsNotNone(shutil.which(tool), "required integration tool: " + tool)
        with tempfile.TemporaryDirectory(prefix="linux-repository-integration-") as temp:
            root = Path(temp)
            root.chmod(0o755)
            original = root / "original-key"
            original.mkdir(mode=0o700)
            passphrase = root / "passphrase"
            passphrase.write_text("fixture passphrase")
            run(
                "gpg",
                "--homedir",
                str(original),
                "--batch",
                "--pinentry-mode",
                "loopback",
                "--passphrase-file",
                str(passphrase),
                "--quick-generate-key",
                "Repository fixture <fixture@example.test>",
                "rsa2048",
                "cert",
                "1d",
            )
            fingerprint = next(
                line.split(":")[9]
                for line in run(
                    "gpg", "--homedir", str(original), "--with-colons", "--list-keys"
                ).splitlines()
                if line.startswith("fpr:")
            )
            private = root / "private.asc"
            run(
                "gpg",
                "--homedir",
                str(original),
                "--batch",
                "--pinentry-mode",
                "loopback",
                "--passphrase-file",
                str(passphrase),
                "--quick-add-key",
                fingerprint,
                "rsa2048",
                "sign",
                "1d",
            )
            private.write_text(
                run(
                    "gpg",
                    "--homedir",
                    str(original),
                    "--batch",
                    "--pinentry-mode",
                    "loopback",
                    "--passphrase-file",
                    str(passphrase),
                    "--armor",
                    "--export-secret-subkeys",
                    fingerprint,
                )
            )
            run("gpgconf", "--homedir", str(original), "--kill", "gpg-agent")
            binary = root / "signed-example"
            binary.write_text("#!/bin/sh\necho signed-example\n")
            binary.chmod(0o755)
            bundles = []
            # RPM signing must unlock a cold agent rather than reuse a passphrase
            # cached by a preceding inventory or DEB binding signature.
            for fmt in ("rpm", "deb"):
                for arch in ("amd64", "arm64"):
                    folder = root / (fmt + arch)
                    folder.mkdir()
                    filename = f"signed-example_1.2.3-1_{arch}.{fmt}"
                    config = root / "package.json"
                    write_json(
                        config,
                        {
                            "name": "signed-example",
                            "version": "1.2.3",
                            "release": "1",
                            "arch": arch,
                            "maintainer": "Fixture <fixture@example.test>",
                            "description": "signed package integration fixture",
                            "license": "MIT",
                            "contents": [{"src": str(binary), "dst": "/usr/bin/signed-example"}],
                        },
                    )
                    run(
                        "nfpm",
                        "package",
                        "--config",
                        str(config),
                        "--packager",
                        fmt,
                        "--target",
                        str(folder / filename),
                    )
                    write_json(
                        folder / "manifest.json",
                        {
                            "schema": 1,
                            "repository": "example/product",
                            "tag": "v1.2.3",
                            "commit": "a" * 40,
                            "run_id": 42,
                            "revision": "1",
                            "cli_binary": "signed-example",
                            "desktop_binary": "signed-example-tray",
                            "files": [
                                {
                                    "name": "signed-example",
                                    "file": filename,
                                    "arch": arch,
                                    "format": fmt,
                                    "sha256": digest(folder / filename),
                                }
                            ],
                        },
                    )
                    bundles.append(folder)
            store = FilesystemStore(root / "store")
            allowed = [{"repository": "example/product", "packages": ["signed-example"]}]
            with publish.signing(root, private, fingerprint, passphrase) as signer:
                publish.stage(store, signer, bundles, root)
                first = root / "first"
                first.mkdir()
                publish.indexes(store, signer, first, allowed)
                self.assertFalse(list((first / "repository").rglob("*.rpm")))
                self.assertFalse(list((first / "repository").rglob("*.deb")))
                self.assertLess(
                    store.writes.index("keys/blinklabs-packages.asc"),
                    store.writes.index("apt/dists/stable/InRelease"),
                )
                self.assertIn(
                    "Acquire-By-Hash: yes", (store.root / "apt/dists/stable/Release").read_text()
                )
                self.assertIn("Valid-Until:", (store.root / "apt/dists/stable/Release").read_text())
                run("gpg", "--verify", str(store.root / "apt/dists/stable/InRelease"))
                run(
                    "gpg",
                    "--verify",
                    str(store.root / "apt/dists/stable/Release.gpg"),
                    str(store.root / "apt/dists/stable/Release"),
                )
                for arch in ("x86_64", "aarch64"):
                    metadata = store.root / "yum/stable" / arch / "repodata/repomd.xml"
                    run("gpg", "--verify", str(metadata) + ".asc", str(metadata))
                # A retry must reuse final RPM bytes and preserve historical metadata.
                before = {
                    key: digest(store.root / key)
                    for key in store.keys("yum/")
                    if key.endswith(".rpm")
                }
                old_metadata = {
                    key: digest(store.root / key)
                    for key in store.keys("")
                    if "/by-hash/" in key or ("/repodata/" in key and "/repomd.xml" not in key)
                }
                publish.stage(store, signer, bundles, root)
                second = root / "second"
                second.mkdir()
                publish.indexes(store, signer, second, allowed)
                self.assertEqual(
                    before,
                    {
                        key: digest(store.root / key)
                        for key in store.keys("yum/")
                        if key.endswith(".rpm")
                    },
                )
                self.assertEqual(
                    old_metadata, {key: digest(store.root / key) for key in old_metadata}
                )
                self.apt_client(root, store, signer)
                self.rpm_client(root, store, signer)
                inventory = store.keys("inventory/")[0]
                altered = read_json(store.root / inventory)
                altered["commit"] = "b" * 40
                write_json(store.root / inventory, altered)
                third = root / "third"
                third.mkdir()
                with self.assertRaises(RuntimeError):
                    publish.indexes(store, signer, third, allowed)

    def apt_client(self, root, store, signer):
        sources = root / "fixture.list"
        sources.write_text(f"deb [signed-by={signer.public}] file:{store.root}/apt stable main\n")
        lists, cache = root / "lists", root / "archives"
        status = root / "dpkg/status"
        status.parent.mkdir()
        status.write_text("")
        (lists / "partial").mkdir(parents=True)
        (cache / "partial").mkdir(parents=True)
        args = [
            "apt-get",
            "-o",
            f"Dir::Etc::sourcelist={sources}",
            "-o",
            "Dir::Etc::sourceparts=-",
            "-o",
            f"Dir::State::lists={lists}",
            "-o",
            f"Dir::Cache::archives={cache}",
            "-o",
            f"Dir::State::status={status}",
            "-o",
            f"Dir::State::extended_states={root / 'extended-states'}",
            "-o",
            f"APT::Sandbox::User={os.getuid()}",
        ]
        run(*args, "update")
        run(*args, "--download-only", "-y", "install", "signed-example=1.2.3-1")

    def rpm_client(self, root, store, signer):
        arch = "aarch64" if platform.machine() in ("aarch64", "arm64") else "x86_64"
        install = root / "rpm-install"
        repos = root / "repos"
        repos.mkdir()
        (repos / "fixture.repo").write_text(
            f"[fixture]\nname=Fixture\nbaseurl=file://{store.root}/yum/stable/{arch}\n"
            f"enabled=1\ngpgcheck=1\nrepo_gpgcheck=1\ngpgkey=file://{signer.public}\n"
        )
        run(
            "dnf",
            "-y",
            "--installroot",
            str(install),
            "--releasever",
            "9",
            "--setopt=reposdir=" + str(repos),
            "--setopt=plugins=0",
            "install",
            "signed-example",
        )
        self.assertEqual(
            (install / "usr/bin/signed-example").read_text(), "#!/bin/sh\necho signed-example\n"
        )


if __name__ == "__main__":
    unittest.main()
