#!/usr/bin/env python3
"""Tell CI whether a pull request changes only documentation.

Reads changed paths separated by NUL bytes on stdin and prints
docs_only=true or docs_only=false. Only the paths listed here count as
documentation, so a new or unknown path, a policy file or an empty list
runs every test. Pass renames as a deletion plus an addition
(git diff --no-renames), so that the old path is checked too.
"""
import re
import sys

DOCS = re.compile(r"(README|CHANGELOG|ROADMAP)\.md|docs/([\w-]+/)*[\w.-]+\.(md|png|svg)")
# These describe rules that the tests and releases rely on.
FULL = {"docs/DEVELOPMENT_SETUP.md", "docs/RELEASE_POLICY.md", "docs/RELEASE_PROCESS.md"}


def docs_only(paths):
    return bool(paths) and all(DOCS.fullmatch(p) and p not in FULL for p in paths)


if __name__ == "__main__":
    data = sys.stdin.buffer.read().decode("utf-8", "surrogateescape")
    print("docs_only=" + str(docs_only([p for p in data.split("\0") if p])).lower())
