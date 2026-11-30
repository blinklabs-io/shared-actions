"""Validate governed Go CI settings and build independent stage matrices."""

from __future__ import annotations

import copy
import json
import os
import re
from pathlib import Path, PurePosixPath
from typing import Any

SCHEMA = json.loads(Path(__file__).with_name("settings.json").read_text(encoding="utf-8"))
BASELINE = {
    "run-build",
    "verify-modules",
    "run-vet",
    "run-golangci-lint",
    "run-nilaway",
    "check-format",
    "run-race-test",
    "go-versions",
}


def require_object(value: Any) -> dict[str, Any]:
    if not isinstance(value, dict) or not all(isinstance(k, str) for k in value):
        raise ValueError("Go CI configuration must contain objects with string keys")
    return value


def settings(value: Any) -> dict[str, Any]:
    result = require_object(value)
    if result.keys() - SCHEMA.keys() - {"exceptions"}:
        raise ValueError("Unknown Go CI setting; use modules for the common module inventory")
    for name, item in result.items():
        if name == "exceptions":
            continue
        kind = SCHEMA[name]["type"]
        if kind == "boolean" and type(item) is not bool:
            raise ValueError("Go CI boolean settings require JSON booleans")
        if kind == "number" and (type(item) not in (int, float) or not 1 <= item <= 360):
            raise ValueError("Go CI timeouts must be between 1 and 360 minutes")
        if kind == "string" and (not isinstance(item, str) or len(item) > 16384):
            raise ValueError("Go CI string setting is invalid or too long")
    reasons = require_object(result.get("exceptions", {}))
    if reasons.keys() - BASELINE:
        raise ValueError("Only baseline checks can have exceptions")
    if any(not isinstance(v, str) or not v.strip() for v in reasons.values()):
        raise ValueError("A baseline exception requires an explanation")
    return result


def string_array(value: str, name: str, *, empty_item: bool = False) -> list[str]:
    try:
        items = json.loads(value)
    except (TypeError, ValueError) as error:
        raise ValueError("Go CI matrix settings must be JSON arrays") from error
    if not isinstance(items, list) or not 1 <= len(items) <= 8:
        raise ValueError("Go CI matrix arrays require between one and eight entries")
    if any(not isinstance(s, str) or (not s and not empty_item) for s in items):
        raise ValueError("Go CI matrix entries must be strings")
    if len(set(items)) != len(items):
        raise ValueError("Go CI matrix entries must be unique")
    pattern = (
        r"[A-Za-z0-9_.-]+" if name != "platforms" else r"(?:ubuntu|macos|windows)-[A-Za-z0-9_.-]+"
    )
    if any(s and not re.fullmatch(pattern, s) for s in items):
        raise ValueError("Unsupported Go CI matrix entry")
    return items


def module_path(value: str) -> str:
    path = PurePosixPath(value)
    if (
        not value
        or path.is_absolute()
        or "\\" in value
        or ".." in path.parts
        or ".git" in path.parts
        or not re.fullmatch(r"[A-Za-z0-9_./-]+", value)
        or value.startswith("-")
    ):
        raise ValueError("Go module directories must be safe repository-relative paths")
    return str(path)


def matrices(config: Any) -> dict[str, list[dict[str, Any]]]:
    raw = dict(require_object(config))
    modules = raw.pop("modules", [{}])
    if not isinstance(modules, list) or not 1 <= len(modules) <= 16:
        raise ValueError("Go CI requires one to sixteen maintained modules")
    common = settings(raw)
    result: dict[str, list[dict[str, Any]]] = {"tests": [], "analysis": [], "race": []}
    seen: set[str] = set()
    for module in modules:
        override = settings(module)
        effective = {k: copy.deepcopy(v["default"]) for k, v in SCHEMA.items()}
        effective.update(common)
        effective.update(override)
        for selector in (
            "golangci-go-version",
            "nilaway-go-version",
            "golangci-platform",
            "nilaway-platform",
        ):
            effective[selector] = ""
        reasons = {**common.get("exceptions", {}), **override.get("exceptions", {})}
        for check in BASELINE:
            if not effective[check] and not reasons.get(check):
                raise ValueError("Disabling a common Go CI check requires a justified exception")
        if not effective["run-tests"] or not effective["prepare-before-build"]:
            raise ValueError("Maintained Go modules must run tests")
        if effective["check-format"] and not effective["run-golangci-lint"]:
            raise ValueError("The formatting stage requires the common lint tool installation")
        directory = module_path(effective["working-directory"])
        if directory in seen:
            raise ValueError("Go CI module directories must be unique")
        seen.add(directory)
        effective["working-directory"] = directory
        versions = string_array(effective["go-versions"], "go-versions")
        standard_versions = json.loads(SCHEMA["go-versions"]["default"])
        if versions != standard_versions and not reasons.get("go-versions"):
            raise ValueError(
                "Changing the standard Go version matrix requires a justified exception"
            )
        platforms = string_array(effective["platforms"], "platforms")
        arches = string_array(effective["go-arches"], "go-arches", empty_item=True)
        if len(versions) * len(platforms) * len(arches) > 32:
            raise ValueError("Go CI module matrix exceeds 32 jobs")
        if not re.fullmatch(r"[1-9][0-9]*", effective["max-parallel"]):
            raise ValueError("Go CI max-parallel must be a positive integer string")
        if int(effective["max-parallel"]) > 16:
            raise ValueError("Go CI max-parallel exceeds 16")
        for key in ("services", "cross-build-targets"):
            try:
                parsed = json.loads(effective[key])
            except ValueError as error:
                raise ValueError("Go CI services and cross-build targets require JSON") from error
            if not isinstance(parsed, dict if key == "services" else list):
                raise ValueError("Invalid Go CI services or cross-build target shape")
        analysis_platform = effective["analysis-platform"] or platforms[0]
        if analysis_platform not in platforms:
            raise ValueError("Go analysis platform must be included in the module platforms")
        analysis_version = effective["analysis-go-version"]
        string_array(json.dumps([analysis_version]), "go-versions")
        test = copy.deepcopy(effective)
        test.update(
            {
                "run-golangci-lint": False,
                "run-nilaway": False,
                "check-format": False,
                "run-vet": False,
                "run-race-test": False,
                "run-buf-checks": False,
                "verify-buf-generated": False,
            }
        )
        # Race coverage belongs to the independent race stage, not every matrix cell.
        test["test-flags"] = " ".join(
            s for s in test["test-flags"].split() if s != "-race" and not s.startswith("-race=")
        )
        result["tests"].append({"settings": test})
        analysis = copy.deepcopy(effective)
        analysis.update(
            {
                "go-versions": json.dumps([analysis_version]),
                "go-arches": '[""]',
                "platforms": json.dumps([analysis_platform]),
                "run-tests": False,
                "run-build": False,
                "run-race-test": False,
                "upload-coverage": False,
                "cross-build-targets": "[]",
                "services": "{}",
                "golangci-go-version": analysis_version,
                "nilaway-go-version": analysis_version,
                "golangci-platform": analysis_platform,
                "nilaway-platform": analysis_platform,
            }
        )
        result["analysis"].append({"settings": analysis})
        if effective["run-race-test"]:
            race_platform = effective["race-platform"] or next(
                (p for p in platforms if p.startswith("ubuntu-")), ""
            )
            if race_platform not in platforms or not race_platform.startswith("ubuntu-"):
                raise ValueError("The common race stage requires a configured Linux platform")
            race_version = effective["race-go-version"] or versions[-1]
            if race_version not in versions:
                raise ValueError("Go race version must be included in the test versions")
            race = copy.deepcopy(effective)
            race["test-flags"] = test["test-flags"]
            race.update(
                {
                    "go-versions": json.dumps([race_version]),
                    "go-arches": '[""]',
                    "platforms": json.dumps([race_platform]),
                    "run-tests": False,
                    "run-build": False,
                    "run-vet": False,
                    "run-golangci-lint": False,
                    "run-nilaway": False,
                    "check-format": False,
                    "check-mod-tidy": False,
                    "run-buf-checks": False,
                    "verify-buf-generated": False,
                    "upload-coverage": False,
                    "cross-build-targets": "[]",
                }
            )
            result["race"].append({"settings": race})
    return result


def main() -> None:
    try:
        config = os.environ.get("GO_CI_CONFIG", "{}")
        if len(config.encode("utf-8")) > 65536:
            raise ValueError("Go CI configuration exceeds 64 KiB")
        result = matrices(json.loads(config))
        rendered = {k: json.dumps(v, separators=(",", ":")) for k, v in result.items()}
        if sum(len(v.encode("utf-16-le")) for v in rendered.values()) > 750000:
            raise ValueError("Go CI module matrices exceed the workflow output limit")
        with Path(os.environ["GITHUB_OUTPUT"]).open("a", encoding="utf-8") as output:
            for stage, matrix in rendered.items():
                output.write(stage + "=" + matrix + "\n")
            output.write("has-race=" + str(bool(result["race"])).lower() + "\n")
    except (OSError, ValueError, KeyError) as error:
        raise SystemExit("Invalid Go CI configuration: " + str(error)) from error


if __name__ == "__main__":
    main()
