"""Exercise package transactions and a real tray window on disposable Linux hosts."""

import argparse
import contextlib
import uuid
from pathlib import Path

from common import read_json, run, state_directories, verify_bundle

TARGETS = {
    "deb": ["debian:12", "debian:13", "ubuntu:24.04", "ubuntu:26.04"],
    "rpm": ["rockylinux:9", "rockylinux:10", "fedora:44", "fedora:45"],
}


@contextlib.contextmanager
def display_helper(image: str):
    if image != "rockylinux:10":
        yield []
        return
    # Rocky 10 supplies Xwayland clients but no Xvfb. Only the display server and
    # window observer run in Debian; the package and its entire process run in Rocky.
    # A Docker-owned volume keeps Xvfb's root-owned socket and sticky-directory
    # permissions off the unprivileged runner's filesystem.
    shared = "package-display-" + uuid.uuid4().hex
    run(
        "docker",
        "volume",
        "create",
        "--driver",
        "local",
        "--opt",
        "type=tmpfs",
        "--opt",
        "device=tmpfs",
        "--opt",
        "o=size=1m,mode=1777",
        shared,
    )
    helper = ""
    try:
        helper = run(
            "docker",
            "run",
            "--detach",
            "--security-opt=no-new-privileges",
            "--mount",
            f"type=volume,src={shared},dst=/tmp/.X11-unix",
            "--mount",
            f"type=volume,src={shared},dst=/display",
            "debian:12-slim",
            "bash",
            "-euc",
            "apt-get update && apt-get install -y --no-install-recommends xvfb xdotool "
            "&& exec Xvfb :99 -screen 0 1280x800x24 -ac -nolisten tcp",
        )
        run(
            "docker",
            "exec",
            helper,
            "timeout",
            "180",
            "bash",
            "-euc",
            "until test -S /tmp/.X11-unix/X99; do sleep 0.2; done",
        )
        run(
            "docker",
            "exec",
            "--detach",
            helper,
            "bash",
            "-euc",
            "until test -s /display/desktop-pid; do sleep 0.1; done; "
            "DISPLAY=:99 timeout 60 xdotool search --sync --pid "
            '"$(cat /display/desktop-pid)" && touch /display/window-found',
        )
        yield [
            "--mount",
            f"type=volume,src={shared},dst=/tmp/.X11-unix",
            "--mount",
            f"type=volume,src={shared},dst=/display",
            "--env",
            "DISPLAY=:99",
            "--env",
            "EXTERNAL_DISPLAY=1",
        ]
    finally:
        try:
            if helper:
                run("docker", "rm", "--force", helper)
        finally:
            run("docker", "volume", "rm", shared)


def verify(bundle: Path, image: str) -> None:
    manifest = read_json(bundle / "manifest.json")
    verify_bundle(bundle, manifest)
    formats = {x["format"] for x in manifest["files"]}
    if len(formats) != 1:
        raise ValueError("test one package format at a time")
    fmt = formats.pop()
    if image not in TARGETS[fmt]:
        raise ValueError("unsupported verification image")
    files = " ".join("/packages/" + x["file"] for x in manifest["files"])
    older_files = " ".join("/packages/" + x["file"] for x in manifest["upgrade_packages"])
    names = " ".join(x["name"] for x in manifest["files"])
    cli, desktop = manifest["cli_binary"], manifest["desktop_binary"]
    states = ["/home/packagecheck/" + p for p in state_directories(manifest)]
    seed = " && ".join(f"mkdir -p {p} && echo keep > {p}/package-test" for p in states)
    preserved = " && ".join(f'test "$(cat {p}/package-test)" = keep' for p in states)
    if not older_files:
        raise ValueError("missing upgrade test packages")
    if fmt == "deb":
        setup = (
            "apt-get update && apt-get install -y --no-install-recommends "
            "ca-certificates xvfb xauth xdotool dbus-x11 libgl1-mesa-dri procps "
            "&& apt-get install -y " + older_files
        )
        upgrade = "apt-get install -y " + files
        reinstall = "apt-get install -y --reinstall " + files
        remove = "apt-get remove -y " + names
    else:
        display_tools = (
            "" if image == "rockylinux:10" else "xorg-x11-server-Xvfb xorg-x11-xauth xdotool "
        )
        setup = ("dnf install -y epel-release && " if image.startswith("rockylinux:") else "") + (
            "dnf install -y "
            + display_tools
            + "dbus-daemon mesa-dri-drivers procps-ng shadow-utils && "
            "dnf install -y --nogpgcheck " + older_files
        )
        upgrade = "dnf upgrade -y --nogpgcheck " + files
        reinstall = "dnf reinstall -y --nogpgcheck " + files
        remove = "dnf remove -y " + names
    test = (
        setup
        + " && useradd -m packagecheck && "
        + seed
        + " "
        + "&& chown -R packagecheck:packagecheck /home/packagecheck "
        + "&& "
        + upgrade
        + " "
        + f"&& {cli} --version && ! ldd /usr/bin/{desktop} | grep 'not found' "
        + "&& su -s /bin/bash packagecheck -c "
        + "'dbus-run-session -- "
        + ("" if image == "rockylinux:10" else "xvfb-run -a ")
        + "bash /checks/desktop-smoke.sh' && "
        + reinstall
        + " && "
        + remove
        + f" && test ! -e /usr/bin/{cli} && test ! -e /usr/bin/{desktop} "
        + "&& "
        + preserved
    )
    with display_helper(image) as display_args:
        run(
            "docker",
            "run",
            "--rm",
            "--security-opt=no-new-privileges",
            "--mount",
            f"type=bind,src={bundle.resolve()},dst=/packages,readonly",
            "--mount",
            f"type=bind,src={Path(__file__).parent},dst=/checks,readonly",
            "--env",
            "DEBIAN_FRONTEND=noninteractive",
            "--env",
            "LIBGL_ALWAYS_SOFTWARE=1",
            "--env",
            "DESKTOP_BINARY=" + desktop,
            "--env",
            "CLI_BINARY=" + cli,
            *display_args,
            image,
            "bash",
            "-euo",
            "pipefail",
            "-c",
            test,
        )


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("bundle", type=Path)
    parser.add_argument("image")
    args = parser.parse_args()
    verify(args.bundle, args.image)
