#!/usr/bin/env python3
"""Verify a stable arca-router GitHub release against its merged PR."""

import argparse
import hashlib
import json
import re
import subprocess
import tempfile
from pathlib import Path


def read(*args):
    return subprocess.check_output(args, text=True).strip()


def package_names(version):
    packages = {
        f"arca-router_{version}-1.{target}_amd64.deb"
        for target in ("debian12", "debian13")
    }
    if version.startswith("0."):
        packages.add(f"arca-router_{version}-1.ubuntu24.04_amd64.deb")
        packages.update(
            f"arca-router-{version}-1.el{major}.x86_64.rpm" for major in (9, 10)
        )
    return packages


def verify_files(directory, packages, assets):
    names = {path.name for path in directory.iterdir()}
    if names != packages | {"SHA256SUMS"}:
        raise ValueError(f"unexpected download contents: {sorted(names)}")
    hashes = {}
    for name in sorted(names):
        path = directory / name
        if path.is_symlink() or not path.is_file():
            raise ValueError(f"expected regular file: {name}")
        size = path.stat().st_size
        if not size or size != assets[name]["size"]:
            raise ValueError(f"incorrect download size: {name}")
        with path.open("rb") as stream:
            hashes[name] = hashlib.file_digest(stream, "sha256").hexdigest()
        if assets[name].get("digest") != "sha256:" + hashes[name]:
            raise ValueError(f"GitHub SHA256 mismatch or missing digest: {name}")

    seen = set()
    for line in (directory / "SHA256SUMS").read_text(encoding="ascii").splitlines():
        digest, name = line.split()
        if name not in packages or name in seen:
            raise ValueError(f"unexpected or duplicate checksum entry: {name}")
        if digest != hashes[name]:
            raise ValueError(f"SHA256SUMS mismatch: {name}")
        seen.add(name)
    if seen != packages:
        raise ValueError(f"missing checksums: {sorted(packages - seen)}")
    return hashes


def verify_release(tag, number):
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag):
        raise ValueError("expected a stable vMAJOR.MINOR.PATCH tag")
    pr = json.loads(
        read("gh", "pr", "view", str(number), "--json", "state,baseRefName,mergeCommit")
    )
    if pr["state"] != "MERGED" or pr["baseRefName"] != "main" or not pr["mergeCommit"]:
        raise ValueError(f"PR #{number} is not merged into main")
    commit = pr["mergeCommit"]["oid"]
    local = read("git", "rev-parse", "--verify", f"refs/tags/{tag}^{{tag}}")
    remote = read(
        "gh", "api", "repos/{owner}/{repo}/git/ref/tags/" + tag, "--jq", ".object.sha"
    )
    if local != remote:
        raise ValueError(f"tag object mismatch: local={local}, GitHub={remote}")
    target = read("git", "rev-parse", "--verify", local + "^{commit}")
    if target != commit:
        raise ValueError(f"commit mismatch: tag={target}, merge={commit}")

    release = json.loads(
        read(
            "gh",
            "release",
            "view",
            tag,
            "--json",
            "tagName,isDraft,isPrerelease,assets,url",
        )
    )
    if release["tagName"] != tag or release["isDraft"] or release["isPrerelease"]:
        raise ValueError(f"{tag} is not a published stable release")
    packages = package_names(tag[1:])
    assets = {asset["name"]: asset for asset in release["assets"]}
    if set(assets) != packages | {"SHA256SUMS"} or len(release["assets"]) != len(
        assets
    ):
        raise ValueError(f"unexpected release assets: {sorted(assets)}")
    with tempfile.TemporaryDirectory(prefix="arca-release-") as temp:
        subprocess.run(["gh", "release", "download", tag, "--dir", temp], check=True)
        hashes = verify_files(Path(temp), packages, assets)
    for name in sorted(packages):
        print("SHA256 OK", name, hashes[name])
    print(f"{tag} PR #{number} {commit}")
    print(release["url"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("tag")
    parser.add_argument(
        "--pr", required=True, type=int, help="merged release PR number"
    )
    args = parser.parse_args()
    try:
        verify_release(args.tag, args.pr)
    except (OSError, subprocess.CalledProcessError, ValueError, KeyError) as exc:
        parser.exit(1, f"Release verification failed: {exc}\n")
