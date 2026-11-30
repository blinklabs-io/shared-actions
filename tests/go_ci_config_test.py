"""Exercise the common Go CI configuration entry point and its stage contracts."""

import importlib.util
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[1]
SPEC = importlib.util.spec_from_file_location("prepare", ROOT / "go-ci" / "prepare.py")
assert SPEC and SPEC.loader
prepare = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(prepare)


class ConfigTests(unittest.TestCase):
    def test_common_defaults_and_stage_independence(self):
        result = prepare.matrices({})
        self.assertEqual(set(result), {"tests", "analysis", "race"})
        tests = result["tests"][0]["settings"]
        analysis = result["analysis"][0]["settings"]
        race = result["race"][0]["settings"]
        self.assertEqual(json.loads(tests["go-versions"]), ["1.26.x", "1.27.x"])
        self.assertTrue(tests["run-tests"])
        self.assertTrue(tests["run-build"])
        self.assertTrue(tests["prepare-before-build"])
        self.assertFalse(tests["run-nilaway"])
        self.assertFalse(tests["run-golangci-lint"])
        self.assertFalse(analysis["run-tests"])
        for check in ["run-vet", "run-golangci-lint", "run-nilaway", "check-format"]:
            self.assertTrue(analysis[check], check)
        self.assertEqual(json.loads(analysis["go-versions"]), ["1.26.x"])
        self.assertEqual(analysis["nilaway-go-version"], "1.26.x")
        self.assertFalse(race["run-tests"])
        self.assertTrue(race["run-race-test"])
        self.assertEqual(json.loads(race["go-versions"]), ["1.27.x"])
        self.assertEqual(race["cross-build-targets"], "[]")

    def test_module_list_drives_every_stage(self):
        result = prepare.matrices(
            {"modules": [{"working-directory": "."}, {"working-directory": "openapi"}]}
        )
        for stage in result.values():
            self.assertEqual([x["settings"]["working-directory"] for x in stage], [".", "openapi"])

    def test_module_overrides_and_input_are_not_mutated(self):
        config = {
            "pre-test-command": "make prepare",
            "modules": [
                {"working-directory": "."},
                {"working-directory": "openapi", "pre-test-command": ""},
            ],
        }
        before = json.dumps(config)
        result = prepare.matrices(config)
        self.assertEqual(json.dumps(config), before)
        self.assertEqual(result["tests"][0]["settings"]["pre-test-command"], "make prepare")
        self.assertEqual(result["analysis"][1]["settings"]["pre-test-command"], "")

    def test_baseline_disables_need_explanations(self):
        for check in prepare.BASELINE - {"go-versions"}:
            with (
                self.subTest(check=check),
                self.assertRaisesRegex(ValueError, "justified exception"),
            ):
                prepare.matrices({check: False})
        result = prepare.matrices(
            {
                "run-race-test": False,
                "exceptions": {"run-race-test": "target is unsupported by race detector"},
            }
        )
        self.assertEqual(result["race"], [])

    def test_formatting_cannot_silently_skip_when_lint_is_disabled(self):
        with self.assertRaisesRegex(ValueError, "formatting stage requires"):
            prepare.matrices(
                {
                    "run-golangci-lint": False,
                    "exceptions": {"run-golangci-lint": "tool unsupported"},
                }
            )

    def test_matrix_cannot_silently_drop_go_version(self):
        with self.assertRaisesRegex(ValueError, "version matrix requires"):
            prepare.matrices({"go-versions": '["1.27.x"]'})
        result = prepare.matrices(
            {
                "go-versions": '["1.27.x"]',
                "exceptions": {"go-versions": "module requires newest toolchain"},
            }
        )
        self.assertEqual(json.loads(result["tests"][0]["settings"]["go-versions"]), ["1.27.x"])

    def test_flags_cannot_override_race_instrumentation(self):
        for flags in ["-race=false -count=1", "-race -v", "-race=true -timeout 15m"]:
            with self.subTest(flags=flags):
                result = prepare.matrices({"test-flags": flags})
                for stage in ["tests", "race"]:
                    actual = result[stage][0]["settings"]["test-flags"].split()
                    self.assertFalse(any(x == "-race" or x.startswith("-race=") for x in actual))

    def test_reject_invalid_shapes_and_unsafe_paths(self):
        cases = [
            None,
            [],
            {"unknown": True},
            {"run-nilaway": "true"},
            {"timeout-minutes": True},
            {"modules": []},
            {"modules": ["."]},
            {"modules": [{}, {}]},
            {"working-directory": "../outside"},
            {"working-directory": "/tmp"},
            {"working-directory": ".git/hooks"},
            {"working-directory": "dir\\outside"},
            {"platforms": "not json"},
            {"platforms": '["ubuntu-latest","ubuntu-latest"]'},
            {"services": "[]"},
            {"cross-build-targets": "{}"},
            {"max-parallel": "0"},
            {"run-tests": False},
            {"prepare-before-build": False},
            {"golangci-go-version": "1.27.x"},
            {"nilaway-platform": "windows-latest"},
            {"additional-module-directories": "other"},
        ]
        for config in cases:
            with self.subTest(config=config), self.assertRaises(ValueError):
                prepare.matrices(config)

    def test_race_platform_and_analysis_selection(self):
        result = prepare.matrices(
            {"platforms": '["windows-latest","ubuntu-26.04"]', "analysis-platform": "ubuntu-26.04"}
        )
        self.assertEqual(
            json.loads(result["analysis"][0]["settings"]["platforms"]), ["ubuntu-26.04"]
        )
        self.assertEqual(json.loads(result["race"][0]["settings"]["platforms"]), ["ubuntu-26.04"])
        with self.assertRaisesRegex(ValueError, "configured Linux"):
            prepare.matrices({"platforms": '["windows-latest"]'})
        with self.assertRaisesRegex(ValueError, "included in the module platforms"):
            prepare.matrices({"analysis-platform": "macos-latest"})

    def test_cli_writes_no_partial_output_on_invalid_module(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "output"
            output.write_text("sentinel\n", encoding="utf-8")
            env = dict(
                os.environ,
                GITHUB_OUTPUT=str(output),
                GO_CI_CONFIG=json.dumps({"modules": [{}, {"working-directory": ".."}]}),
            )
            process = subprocess.run(
                ["python3", str(ROOT / "go-ci" / "prepare.py")],
                env=env,
                capture_output=True,
                text=True,
                check=False,
            )
            self.assertNotEqual(process.returncode, 0)
            self.assertIn("repository-relative", process.stderr)
            self.assertEqual(output.read_text(encoding="utf-8"), "sentinel\n")

    def test_cli_exports_parseable_matrices(self):
        with tempfile.TemporaryDirectory() as directory:
            output = Path(directory) / "output"
            env = dict(os.environ, GITHUB_OUTPUT=str(output), GO_CI_CONFIG="{}")
            subprocess.run(
                ["python3", str(ROOT / "go-ci" / "prepare.py")],
                env=env,
                check=True,
                capture_output=True,
            )
            values = dict(
                line.split("=", 1) for line in output.read_text(encoding="utf-8").splitlines()
            )
            self.assertEqual(values["has-race"], "true")
            for stage in ["tests", "analysis", "race"]:
                self.assertEqual(len(json.loads(values[stage])), 1)


if __name__ == "__main__":
    unittest.main()
