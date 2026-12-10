"""Behavior tests for the producer/publisher trust boundary and immutable storage."""

import copy
import contextlib
import importlib.util
import os
import sys
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "linux-packages"))
import common
import build

spec = importlib.util.spec_from_file_location(
    "linux_publish", Path(__file__).resolve().parents[1] / "linux-packages/publish.py"
)
assert spec is not None and spec.loader is not None
publish = importlib.util.module_from_spec(spec)
spec.loader.exec_module(publish)


def manifest(path):
    package = path / "example_1.2.3-1_amd64.deb"
    package.write_bytes(b"package contents")
    return {
        "schema": 1,
        "repository": "example/product",
        "tag": "v1.2.3",
        "commit": "a" * 40,
        "run_id": 42,
        "revision": "1",
        "cli_binary": "example",
        "desktop_binary": "example-tray",
        "files": [
            {
                "name": "example",
                "arch": "amd64",
                "format": "deb",
                "file": package.name,
                "sha256": common.digest(package),
            }
        ],
    }


class Contracts(unittest.TestCase):
    def test_source_copy_preserves_internal_links_and_rejects_host_links(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            source = root / "source"
            source.mkdir()
            (source / "data").write_text("safe")
            (source / "link").symlink_to("data")
            build.copy_source(source, root / "copy")
            self.assertTrue((root / "copy/link").is_symlink())
            self.assertEqual((root / "copy/link").read_text(), "safe")
            (source / "host").symlink_to("../../host-credentials")
            with self.assertRaisesRegex(ValueError, "escapes checkout"):
                build.copy_source(source, root / "rejected")
            self.assertFalse((root / "rejected").exists())

    def test_format_specific_scripts_and_signatures_are_rejected(self):
        for definition in (
            {"rpm": {"scripts": {"pretrans": "script.sh"}}},
            {"overrides": {"deb": {"scripts": {"postinstall": "script.sh"}}}},
            {"rpm": {"signature": {"key_file": "private-key"}}},
        ):
            with (
                self.subTest(definition=definition),
                self.assertRaisesRegex(ValueError, "scripts and signatures"),
            ):
                build.validate_definition(definition)
        build.validate_definition({"rpm": {"scripts": {}}, "contents": []})

    def test_paginated_artifacts_include_later_pages(self):
        import json

        pages = [{"artifacts": [{"id": i} for i in range(100)]}, {"artifacts": [{"id": 100}]}]
        with patch.object(publish, "run", return_value=json.dumps(pages)) as invoke:
            results = publish.github(
                "repos/example/product/actions/runs/42/artifacts?per_page=100",
                pages=True,
                collection="artifacts",
            )
        self.assertEqual([a["id"] for a in results], list(range(101)))
        self.assertIn("--paginate", invoke.call_args.args)

    def test_unavailable_release_still_refreshes_committed_indexes(self):
        from unittest.mock import Mock

        spec = {
            "repository": "example/product",
            "packages": ["example"],
            "signer_digest": "a" * 40,
            "since": "2026-01-01T00:00:00Z",
            "producer_workflow": "ci.yml",
        }
        config = {
            "repositories": [spec],
            "bucket": "package-repository",
            "endpoint": "https://" + "a" * 32 + ".r2.cloudflarestorage.com",
            "public_url": "https://packages.example.test",
            "fingerprint": "A" * 40,
        }
        release = {
            "tag_name": "v1.2.3",
            "draft": False,
            "prerelease": False,
            "published_at": "2026-02-01T00:00:00Z",
        }
        for failure in (
            ValueError("expired artifact"),
            zipfile.BadZipFile("corrupt artifact"),
            FileNotFoundError("missing manifest"),
            KeyError("malformed manifest"),
        ):
            with self.subTest(failure=type(failure).__name__):
                store, signer = Mock(), Mock()
                store.keys.return_value = ["inventory/example/product/v1.2.2.json"]
                store.head.return_value = None
                with (
                    patch.object(publish, "Store", return_value=store),
                    patch.object(publish, "github", side_effect=[{"private": False}, [release]]),
                    patch.object(publish, "signing", return_value=contextlib.nullcontext(signer)),
                    patch.object(publish, "source_bundles", side_effect=failure),
                    patch.object(publish, "indexes") as indexes,
                ):
                    with self.assertRaisesRegex(
                        RuntimeError, "remain unpublished.*" + type(failure).__name__
                    ):
                        publish.reconcile(config, Path("key"), Path("passphrase"))
                    indexes.assert_called_once()
                store.put.assert_not_called()

    def test_private_source_is_rejected_before_storage_or_signing(self):
        spec = {
            "repository": "example/private",
            "signer_digest": "a" * 40,
            "since": "2026-01-01T00:00:00Z",
            "producer_workflow": "ci.yml",
        }
        with (
            patch.object(publish, "github", return_value={"private": True}),
            patch.object(publish, "Store") as storage,
        ):
            with self.assertRaisesRegex(ValueError, "only public source"):
                publish.reconcile({"repositories": [spec]}, Path("key"), Path("passphrase"))
            storage.assert_not_called()

    def test_unmanaged_repository_roots_are_preserved(self):
        from unittest.mock import Mock

        config = {
            "bucket": "package-repository",
            "endpoint": "https://" + "a" * 32 + ".r2.cloudflarestorage.com",
            "public_url": "https://packages.example.test",
            "repositories": [],
        }
        store = Mock()
        store.keys.return_value = []
        store.head.return_value = {}
        with (
            patch.object(publish, "Store", return_value=store),
            patch.object(publish, "signing") as signing,
        ):
            with self.assertRaisesRegex(ValueError, "inventory migration"):
                publish.reconcile(config, Path("unused-key"), Path("unused-passphrase"))
            signing.assert_not_called()
        store.put.assert_not_called()

    def test_build_command_and_dependencies_are_package_specific(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            command = ["make", "-C", "project", "build"]
            common.write_json(
                root / "config.json",
                {
                    "schema": 1,
                    "build_command": command,
                    "binaries": ["first", "second"],
                    "cli_binary": "first",
                    "desktop_binary": "second",
                    "packages": ["first.json", "second.json"],
                },
            )
            for name in ("first", "second"):
                common.write_json(
                    root / (name + ".json"),
                    {
                        "name": name,
                        "version": "${PACKAGE_VERSION}",
                        "arch": "${GOARCH}",
                        "shared_library_dependencies": True,
                        "contents": [{"src": "${BINARY_DIR}/" + name, "dst": "/usr/bin/" + name}],
                    },
                )
            output = root / "dist"
            rendered = []

            def invoke(*args):
                if args[:3] == ("go", "env", "GOROOT"):
                    return "/sdk"
                if args[:3] == ("go", "env", "GOARCH"):
                    return "arm64"
                if args[:2] == ("docker", "image"):
                    return "sha256:" + "a" * 64
                if args[:2] == ("git", "log"):
                    return "1"
                if args[:2] == ("git", "rev-parse"):
                    return "a" * 40
                if args[:2] == ("docker", "run"):
                    self.assertEqual(
                        list(args[-len(command) :]),
                        command,
                        "the product build argument array was changed",
                    )
                    for name in ("first", "second"):
                        (output / "binaries" / name).write_bytes(b"fixture")
                        (output / "dependencies" / name).write_text("shlibs:Depends=lib-" + name)
                if args[:2] == ("nfpm", "package"):
                    package = common.read_json(Path(args[args.index("--config") + 1]))
                    rendered.append(package)
                    Path(args[args.index("--target") + 1]).write_bytes(b"package")
                return ""

            with (
                patch.object(build.Path, "cwd", return_value=root),
                patch.object(build, "run", side_effect=invoke),
                patch.dict(
                    os.environ, {"GITHUB_REPOSITORY": "example/product", "GITHUB_RUN_ID": "42"}
                ),
            ):
                build.build("config.json", "deb", "arm64", "1.2.3", output)
            for package in rendered:
                self.assertEqual(package["depends"], ["lib-" + package["name"]])
            common.verify_bundle(output, common.read_json(output / "manifest.json"))

    def test_library_requirements_follow_each_package_contents(self):
        definitions = {
            "first": {
                "shared_library_dependencies": True,
                "contents": [{"src": "${BINARY_DIR}/first"}],
            },
            "second": {
                "shared_library_dependencies": True,
                "contents": [{"src": "${BINARY_DIR}/second"}],
            },
            "both": {"shared_library_dependencies": True, "contents": [{"src": "${BINARY_DIR}/*"}]},
            "data": {"contents": [{"src": "${SOURCE_DIR}/README.md"}]},
        }
        self.assertEqual(
            build.dependency_targets(definitions, ["first", "second"]),
            {"first": ["first"], "second": ["second"], "both": ["first", "second"]},
        )

    def test_invalid_user_state_is_rejected(self):
        for paths in ([], ["."], [".."], ["/etc"], ["a/../b"], "text"):
            with self.subTest(paths=paths), self.assertRaises(ValueError):
                common.state_directories({"cli_binary": "example", "state_directories": paths})

    def test_bundle_integrity_and_containment(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            data = manifest(root)
            common.write_json(root / "manifest.json", data)
            common.verify_bundle(root, data)
            (root / data["files"][0]["file"]).write_bytes(b"tampered")
            with self.assertRaisesRegex(ValueError, "digest mismatch"):
                common.verify_bundle(root, data)
            for field, value in (("tag", "v1.2.3-rc.1"), ("commit", "main"), ("revision", "0")):
                invalid = copy.deepcopy(data)
                invalid[field] = value
                with self.assertRaises(ValueError):
                    common.validate_manifest(invalid)
            data["files"][0]["file"] = "../escape.deb"
            with self.assertRaises(ValueError):
                common.validate_manifest(data)

    def test_symlink_escape(self):
        with tempfile.TemporaryDirectory() as temp, tempfile.TemporaryDirectory() as outside:
            root = Path(temp)
            target = Path(outside) / "payload"
            target.write_text("outside")
            (root / "link").symlink_to(target)
            with self.assertRaises(ValueError):
                common.contained(root, "link")

    def test_zip_members(self):
        for filename in ("../escape", "/absolute", "nested/file"):
            with self.subTest(filename=filename), tempfile.TemporaryDirectory() as temp:
                root = Path(temp)
                archive = root / "artifact.zip"
                with zipfile.ZipFile(archive, "w") as bundle:
                    bundle.writestr(filename, "bad")
                with self.assertRaises(ValueError):
                    publish.unpack(archive, root / "output")
                self.assertFalse((root / "output").exists())
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            archive = root / "artifact.zip"
            with zipfile.ZipFile(archive, "w") as bundle:
                symlink = zipfile.ZipInfo("link")
                symlink.create_system = 3
                symlink.external_attr = 0o120777 << 16
                bundle.writestr(symlink, "target")
            with self.assertRaisesRegex(ValueError, "non-regular"):
                publish.unpack(archive, root / "output")

    def test_store_conflicts_fail_without_put(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            payload = root / "payload"
            payload.write_text("new")
            store = publish.Store(
                "package-repository", "https://" + "a" * 32 + ".r2.cloudflarestorage.com"
            )
            with patch.object(store, "head", return_value={}), patch.object(store, "get") as get:
                get.side_effect = lambda key, path: path.write_text("old")
                with patch.object(store, "call") as call:
                    with self.assertRaisesRegex(ValueError, "overwrite"):
                        store.put("immutable", payload)
                    call.assert_not_called()
                get.side_effect = lambda key, path: path.write_text("new")
                with patch.object(store, "call") as call:
                    store.put("immutable", payload)
                    call.assert_not_called()

    def test_credentials_errors_are_not_missing_objects(self):
        store = publish.Store(
            "package-repository", "https://" + "a" * 32 + ".r2.cloudflarestorage.com"
        )
        for message in ("(AccessDenied)", "(500)"):
            with patch.object(publish.subprocess, "run") as run:
                run.return_value.returncode = 1
                run.return_value.stderr = message
                with self.assertRaises(RuntimeError):
                    store.head("key")
        with patch.object(publish.subprocess, "run") as run:
            run.return_value.returncode = 1
            run.return_value.stderr = "(404)"
            self.assertIsNone(store.head("key"))

    def test_source_run_requires_tag_and_all_artifacts(self):
        spec = {"repository": "example/product", "producer_workflow": "ci.yml"}
        with tempfile.TemporaryDirectory() as temp:
            with patch.object(
                publish,
                "github",
                side_effect=[
                    {"sha": "a" * 40},
                    [{"id": 42, "head_branch": "main"}],
                ],
            ):
                with self.assertRaisesRegex(ValueError, "stable-tag"):
                    publish.source_bundles(spec, {"tag_name": "v1.2.3"}, Path(temp))
            with patch.object(
                publish,
                "github",
                side_effect=[
                    {"sha": "a" * 40},
                    [{"id": 42, "head_branch": "v1.2.3"}],
                    [{"name": "linux-packages-deb-amd64", "expired": True}],
                ],
            ):
                with self.assertRaisesRegex(ValueError, "expired"):
                    publish.source_bundles(spec, {"tag_name": "v1.2.3"}, Path(temp))

    def test_stage_never_commits_an_incomplete_inventory(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            data = manifest(root)
            common.write_json(root / "manifest.json", data)
            with patch.object(
                publish, "package_fields", return_value=("example", "1.2.3-1", "amd64")
            ):
                from unittest.mock import Mock

                store, signer = Mock(), Mock()
                store.head.return_value = None
                store.put.side_effect = RuntimeError("interrupted upload")
                with self.assertRaisesRegex(RuntimeError, "interrupted"):
                    publish.stage(store, signer, [root], root)
                self.assertEqual(store.put.call_count, 1)
                self.assertFalse(store.put.call_args.args[0].startswith("inventory/"))

    def test_reused_object_cannot_change_under_valid_source_metadata(self):
        from unittest.mock import Mock

        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            data = manifest(root)
            common.write_json(root / "manifest.json", data)
            store, signer = Mock(), Mock()
            original = data["files"][0]["sha256"]
            store.head.return_value = {"Metadata": {"source-sha256": original, "sha256": original}}
            store.get.side_effect = lambda key, path: path.write_bytes(b"changed")
            with patch.object(
                publish, "package_fields", return_value=("example", "1.2.3-1", "amd64")
            ):
                with self.assertRaisesRegex(ValueError, "stored package digest"):
                    publish.stage(store, signer, [root], root)
            store.put.assert_not_called()

    def test_inventory_is_authenticated_before_indexing(self):
        from unittest.mock import Mock

        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            data = manifest(root)
            store, signer = Mock(), Mock()
            store.keys.return_value = ["inventory/example/product/v1.2.3.json"]
            store.get.side_effect = lambda key, path: common.write_json(path, data)
            store.head.return_value = {"Metadata": {"binding": "forged"}}
            signer.binding.side_effect = ValueError("bad signature")
            with self.assertRaisesRegex(ValueError, "bad signature"):
                publish.indexes(
                    store,
                    signer,
                    root,
                    [{"repository": "example/product", "packages": ["example"]}],
                )
            store.put.assert_not_called()
            self.assertEqual(store.get.call_count, 1)

    def test_root_failure_rolls_back_previous_pair(self):
        from unittest.mock import Mock

        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            files = []
            for name in ("repomd.xml.asc", "repomd.xml"):
                target = root / name
                target.write_text("new " + name)
                files.append((name, target))
            store = Mock()
            state = {name: "old " + name for name, _ in files}
            store.head.return_value = {}
            store.get.side_effect = lambda name, target: target.write_text(state[name])

            def put(name, source, immutable):
                text = source.read_text()
                if name == "repomd.xml" and text.startswith("new"):
                    raise RuntimeError("interrupted root upload")
                state[name] = text

            store.put.side_effect = put
            with self.assertRaisesRegex(RuntimeError, "interrupted"):
                publish.advance_roots(store, files, root)
            self.assertEqual(state, {name: "old " + name for name, _ in files})

    def test_initial_root_failure_removes_partial_roots(self):
        from unittest.mock import Mock

        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            source = root / "new"
            source.write_text("new")
            state = {}
            store = Mock()
            store.head.return_value = None

            def put(key, path, immutable):
                if key == "repomd.xml":
                    raise RuntimeError("interrupted")
                state[key] = path.read_text()

            store.put.side_effect = put
            store.get.side_effect = lambda key, path: path.write_text(state[key])
            store.delete_root.side_effect = lambda key: state.pop(key, None)
            with self.assertRaisesRegex(RuntimeError, "interrupted"):
                publish.advance_roots(
                    store, [("repomd.xml.asc", source), ("repomd.xml", source)], root
                )
            self.assertEqual(state, {})

    def test_public_failure_rolls_back_and_attempts_every_root(self):
        from unittest.mock import Mock

        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            files = []
            state = {name: "old " + name for name in ("one", "two", "three")}
            for name in state:
                path = root / name
                path.write_text("new " + name)
                files.append((name, path))
            store = Mock()
            store.head.return_value = {}
            store.get.side_effect = lambda key, path: path.write_text(state[key])

            def put(key, path, immutable):
                if key == "two" and path.read_text().startswith("old"):
                    raise RuntimeError("restore unavailable")
                state[key] = path.read_text()

            store.put.side_effect = put

            def verify():
                raise ValueError("public root stale")

            with self.assertRaisesRegex(RuntimeError, "public root stale; rollback failures: two"):
                publish.advance_roots(store, files, root, verify)
            self.assertEqual(state, {"one": "old one", "two": "new two", "three": "old three"})
            self.assertEqual(
                sum(
                    call.args[0] == "two" and call.args[1].name.startswith("previous-root")
                    for call in store.put.call_args_list
                ),
                3,
            )

    def test_rollback_cannot_delete_packages(self):
        store = publish.Store(
            "package-repository", "https://" + "a" * 32 + ".r2.cloudflarestorage.com"
        )
        with patch.object(store, "call") as call:
            with self.assertRaises(ValueError):
                store.delete_root("apt/pool/package.deb")
            call.assert_not_called()


if __name__ == "__main__":
    unittest.main()
