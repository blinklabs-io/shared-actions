"""Behavior tests for the producer/publisher trust boundary and immutable storage."""

import copy
import importlib.util
import sys
import tempfile
import unittest
import zipfile
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / "linux-packages"))
import common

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
                    {"workflow_runs": [{"id": 42, "head_branch": "main"}]},
                ],
            ):
                with self.assertRaisesRegex(ValueError, "stable-tag"):
                    publish.source_bundles(spec, {"tag_name": "v1.2.3"}, Path(temp))
            with patch.object(
                publish,
                "github",
                side_effect=[
                    {"sha": "a" * 40},
                    {"workflow_runs": [{"id": 42, "head_branch": "v1.2.3"}]},
                    {"artifacts": [{"name": "linux-packages-deb-amd64", "expired": True}]},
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


if __name__ == "__main__":
    unittest.main()
