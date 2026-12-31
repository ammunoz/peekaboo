#!/usr/bin/env python3
"""Verify that a staged release folder is complete and matches release.json."""

import hashlib
import json
import os
import re
import sys
import unicodedata


def fail(message):
    print(f"verify-release: {message}", file=sys.stderr)
    raise SystemExit(1)


def main():
    if len(sys.argv) != 2:
        fail("usage: verify-release.py RELEASE_DIR")
    release_dir = sys.argv[1]
    manifest_path = os.path.join(release_dir, "release.json")
    try:
        with open(manifest_path, "rb") as f:
            manifest = json.load(f)
    except (OSError, ValueError) as exc:
        fail(f"read release.json: {exc}")
    if not isinstance(manifest, dict) or set(manifest) != {
        "schema",
        "commit",
        "metadata",
        "files",
    }:
        fail("release.json has unexpected keys")
    if manifest["schema"] != 1:
        fail("release.json schema is not 1")
    commit = manifest["commit"]
    if not isinstance(commit, str) or not (
        commit == "unknown" or re.fullmatch(r"[0-9A-Fa-f]{7,64}", commit)
    ):
        fail("release.json commit is invalid")
    metadata = manifest["metadata"]
    if not isinstance(metadata, str):
        fail("release.json metadata is invalid")
    try:
        metadata_bytes = metadata.encode("utf-8")
    except UnicodeEncodeError:
        fail("release.json metadata is not valid UTF-8")
    if len(metadata_bytes) > 1024:
        fail("release.json metadata is invalid")
    if any(unicodedata.category(ch) == "Cc" for ch in metadata):
        fail("release.json metadata contains control characters")
    files = manifest["files"]
    if not isinstance(files, dict) or not files:
        fail("release.json files is empty")
    expected = set()
    for name, digest in files.items():
        if not isinstance(name, str) or not re.fullmatch(
            r"(server|web)/[A-Za-z0-9_-][A-Za-z0-9._-]*(/[A-Za-z0-9_-][A-Za-z0-9._-]*){0,6}",
            name,
        ):
            fail(f"bad manifest path {name!r}")
        if not isinstance(digest, str) or not re.fullmatch(r"[0-9a-f]{64}", digest):
            fail(f"bad hash for {name}")
        if name.split("/", 1)[0] not in ("server", "web"):
            fail(f"bad path prefix for {name}")
        expected.add(name)
    if "web/index.html" not in expected:
        fail("release has no web/index.html")
    if not any(name.startswith("server/") for name in expected):
        fail("release has no server file")

    actual = set()
    for top in ("server", "web"):
        root = os.path.join(release_dir, top)
        if not os.path.isdir(root) or os.path.islink(root):
            fail(f"missing {top} directory")
        for base, dirs, names in os.walk(root):
            for name in dirs:
                path = os.path.join(base, name)
                if os.path.islink(path):
                    fail(f"symlink directory {path}")
            for name in names:
                path = os.path.join(base, name)
                rel = os.path.relpath(path, release_dir).replace(os.sep, "/")
                if os.path.islink(path) or not os.path.isfile(path):
                    fail(f"not a regular file: {rel}")
                actual.add(rel)
    if actual != expected:
        missing = sorted(expected - actual)
        extra = sorted(actual - expected)
        fail(f"file list mismatch (missing={missing}, extra={extra})")
    for name in sorted(expected):
        path = os.path.join(release_dir, name)
        h = hashlib.sha256()
        with open(path, "rb") as f:
            for chunk in iter(lambda: f.read(65536), b""):
                h.update(chunk)
        if h.hexdigest() != files[name]:
            fail(f"hash mismatch for {name}")
    print(f"ok {os.path.basename(release_dir.rstrip('/'))} {commit}")


if __name__ == "__main__":
    main()
