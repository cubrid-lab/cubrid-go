"""Guards for historical Release body repair; every GitHub API effect is mocked."""

from __future__ import annotations

import argparse
import copy
import importlib.util
import json
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

SPEC = importlib.util.spec_from_file_location(
    "reconcile_historical_release_bodies",
    Path(__file__).resolve().with_name("reconcile_historical_release_bodies.py"),
)
assert SPEC and SPEC.loader
MODULE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(MODULE)

TAG = "v0.1.0"
RELEASE_ID = 297003537
OTHER_LATEST_ID = 999
LATEST = f"repos/{MODULE.REPO}/releases/latest"
NOTE = f"""## {TAG} (2026-03-14)

A reviewed summary of this historical release for readers.

### Features

- Add a reviewed feature description ([abc1234](https://github.com/{MODULE.REPO}/commit/abc1234)) by @reviewed-human

**Full Changelog:** [{TAG} commits](https://github.com/{MODULE.REPO}/commits/{TAG})
"""


def release(body: str = "old") -> dict:
    return {
        "id": RELEASE_ID,
        "tag_name": TAG,
        "name": f"{MODULE.PROJECT} {TAG}",
        "body": body,
        "draft": False,
        "prerelease": False,
        "published_at": "2026-03-14T13:28:23Z",
        "created_at": "2026-03-13T04:20:51Z",
        "updated_at": "2026-11-07T22:06:57Z",
        "target_commitish": "main",
        "assets": [
            {
                "id": 12,
                "name": "original.zip",
                "label": None,
                "size": 55,
                "state": "uploaded",
                "content_type": "application/zip",
            }
        ],
    }


class Guards(unittest.TestCase):
    def setUp(self) -> None:
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.tmp = Path(directory.name)
        self.patch("source_is_merged", lambda sha: True)
        self.patch("tag_ref", lambda tag: "f" * 40)

    def patch(self, name: str, value) -> None:
        patcher = mock.patch.object(MODULE, name, value)
        patcher.start()
        self.addCleanup(patcher.stop)

    def args(self, **changes) -> argparse.Namespace:
        options = {
            "tag": TAG,
            "apply": True,
            "approved_body_only": True,
            "exclusive_edit_window": True,
            "source_sha": "a" * 40,
            "expected_release_id": RELEASE_ID,
            "expected_remote_sha256": MODULE.digest("old"),
            "expected_canonical_sha256": MODULE.digest("new"),
            "backup_dir": self.tmp,
        }
        options.update(changes)
        return argparse.Namespace(**options)

    def approved_checkout(self) -> None:
        self.patch("canonical_body", lambda tag: "new")
        self.patch("source_head", lambda: "a" * 40)
        self.patch("source_is_clean", lambda: True)

    def no_api(self) -> None:
        self.patch("api", lambda *a, **k: self.fail("no API access is allowed"))

    def fake_apply(self, public=None, remote=None, patch_error=None) -> list:
        """``public`` is the reviewed Release, ``remote`` the re-read one."""
        self.approved_checkout()
        calls = []

        def api(path, body=None):
            if path == LATEST:
                return {"id": OTHER_LATEST_ID}
            calls.append((path, body))
            if body is not None:
                if patch_error:
                    raise patch_error
                return release("new")
            if len(calls) == 1:
                return public or release("old")
            return remote or release("old")

        self.patch("api", api)
        return calls

    def fake_github(self, latest_ids: list) -> list:
        """One successful apply; latest_ids are returned by successive Latest reads."""
        self.approved_checkout()
        state = {"body": "old"}
        patches = []

        def api(path, body=None):
            if path == LATEST:
                return {"id": latest_ids.pop(0)}
            if body is not None:
                patches.append(body)
                state["body"] = body["body"]
            return release(state["body"])

        self.patch("api", api)
        return patches

    def backups(self) -> list:
        return list(self.tmp.iterdir())

    # Validation before any network access.

    def test_rejects_non_stable_tag_before_any_source_read(self) -> None:
        self.patch("canonical_body", lambda tag: self.fail("must not read the source"))
        with self.assertRaisesRegex(ValueError, "stable vX"):
            MODULE.run(self.args(tag="v0.2.1-rc.1", apply=False))

    def test_apply_without_explicit_approval_aborts(self) -> None:
        self.no_api()
        with self.assertRaisesRegex(ValueError, "apply requires"):
            MODULE.run(self.args(approved_body_only=False))

    def test_apply_without_each_pin_aborts(self) -> None:
        self.no_api()
        for change in (
            {"expected_canonical_sha256": None},
            {"expected_remote_sha256": None},
            {"source_sha": None},
            {"backup_dir": None},
            {"exclusive_edit_window": False},
            {"expected_release_id": None},
            {"expected_release_id": 0},
        ):
            with self.subTest(change=change), self.assertRaisesRegex(ValueError, "apply requires"):
                MODULE.run(self.args(**change))

    def test_wrong_head_aborts_before_network(self) -> None:
        self.patch("source_head", lambda: "b" * 40)
        self.patch("source_is_clean", lambda: True)
        self.no_api()
        with self.assertRaisesRegex(ValueError, "clean checkout at the approved SHA"):
            MODULE.run(self.args())

    def test_dirty_checkout_aborts_before_network(self) -> None:
        self.patch("source_head", lambda: "a" * 40)
        self.patch("source_is_clean", lambda: False)
        self.no_api()
        with self.assertRaisesRegex(ValueError, "clean checkout at the approved SHA"):
            MODULE.run(self.args())

    def test_unmerged_source_sha_aborts_before_network(self) -> None:
        patches = self.fake_github([])
        self.patch("source_is_merged", lambda sha: False)
        with self.assertRaisesRegex(ValueError, "not contained in origin/main"):
            MODULE.run(self.args())
        self.assertEqual([], patches)

    def test_canonical_digest_mismatch_aborts_before_network(self) -> None:
        self.approved_checkout()
        self.patch("canonical_body", lambda tag: "unreviewed")
        self.no_api()
        with self.assertRaisesRegex(ValueError, "canonical body differs"):
            MODULE.run(self.args())
        self.assertEqual([], self.backups())

    # Canonical source.

    def test_canonical_body_is_the_exact_versioned_note(self) -> None:
        (self.tmp / "docs" / "releases").mkdir(parents=True)
        (self.tmp / "docs" / "releases" / f"{TAG}.md").write_text(NOTE, encoding="utf-8")
        self.patch("ROOT", self.tmp)
        self.assertEqual(NOTE, MODULE.canonical_body(TAG))

    def test_canonical_body_failing_quality_is_refused(self) -> None:
        (self.tmp / "docs" / "releases").mkdir(parents=True)
        bad = NOTE.replace(" by @reviewed-human", "")
        (self.tmp / "docs" / "releases" / f"{TAG}.md").write_text(bad, encoding="utf-8")
        self.patch("ROOT", self.tmp)
        with self.assertRaisesRegex(ValueError, "release note quality"):
            MODULE.canonical_body(TAG)

    def test_missing_canonical_note_is_an_error(self) -> None:
        self.patch("ROOT", self.tmp)
        with self.assertRaises(FileNotFoundError):
            MODULE.canonical_body("v9.9.9")

    # Release identity checks.

    def test_identity_includes_assets_but_excludes_body(self) -> None:
        original, changed = release(), release("new")
        self.assertEqual(MODULE.identity(original), MODULE.identity(changed))
        changed["assets"][0]["size"] = 56
        self.assertNotEqual(MODULE.identity(original), MODULE.identity(changed))

    def test_refuses_unpublished_draft_wrong_tag_or_title(self) -> None:
        MODULE.check_public(release(), TAG)
        for change in (
            {"draft": True},
            {"prerelease": True},
            {"tag_name": "v0.2.0"},
            {"name": TAG},
            {"published_at": None},
        ):
            with self.subTest(change=change), self.assertRaisesRegex(
                ValueError, "published stable Release"
            ):
                MODULE.check_public({**release(), **change}, TAG)

    def test_unexpected_release_state_aborts_before_backup(self) -> None:
        for change in ({"name": "Release v0.1.0"}, {"prerelease": True}, {"draft": True}):
            with self.subTest(change=change):
                calls = self.fake_apply(public={**release("old"), **change})
                with self.assertRaisesRegex(ValueError, "published stable Release"):
                    MODULE.run(self.args())
                self.assertEqual([], self.backups())
                self.assertEqual(1, len(calls))

    def test_wrong_release_id_aborts_before_backup(self) -> None:
        self.fake_apply()
        with self.assertRaisesRegex(ValueError, "Release ID differs"):
            MODULE.run(self.args(expected_release_id=1))
        self.assertEqual([], self.backups())

    def test_remote_body_differing_from_reviewed_digest_aborts(self) -> None:
        self.fake_apply()
        with mock.patch("builtins.print"), self.assertRaisesRegex(
            ValueError, "Published body differs"
        ):
            MODULE.run(self.args(expected_remote_sha256=MODULE.digest("something else")))
        self.assertEqual([], self.backups())

    def test_drift_to_proposed_body_aborts_apply(self) -> None:
        self.approved_checkout()
        self.patch("api", lambda path: release("new"))
        with mock.patch("builtins.print"), self.assertRaisesRegex(
            ValueError, "Published body differs"
        ):
            MODULE.run(self.args())

    def test_equal_body_dry_run_writes_nothing(self) -> None:
        self.approved_checkout()
        calls = []
        self.patch("api", lambda path, body=None: calls.append(body) or release("new"))
        with mock.patch("builtins.print") as printed:
            MODULE.run(self.args(apply=False))
        self.assertEqual([None], calls)
        self.assertIn("Already equal", " ".join(str(c) for c in printed.call_args_list))

    def test_dry_run_never_writes_or_backs_up(self) -> None:
        calls = self.fake_apply()
        with mock.patch("builtins.print"):
            MODULE.run(self.args(apply=False))
        self.assertEqual([None], [body for _, body in calls])
        self.assertEqual([], self.backups())

    # Backup.

    def test_backup_cannot_overwrite_and_round_trips(self) -> None:
        path = MODULE.save_backup(release(), TAG, self.tmp)
        self.assertEqual(release(), json.loads(path.read_text(encoding="utf-8")))
        with self.assertRaises(FileExistsError):
            MODULE.save_backup(release(), TAG, self.tmp)

    def test_backup_is_synced_to_disk(self) -> None:
        synced = []
        with mock.patch.object(MODULE.os, "fsync", synced.append):
            MODULE.save_backup(release(), TAG, self.tmp)
        self.assertEqual(1, len(synced))

    # Drift and write.

    def test_remote_drift_aborts_before_patch(self) -> None:
        self.approved_checkout()
        requests = []

        def api(path, body=None):
            if path == LATEST:
                return {"id": OTHER_LATEST_ID}
            requests.append((path, body))
            return release("old") if len(requests) == 1 else release("other")

        self.patch("api", api)
        with mock.patch("builtins.print"), self.assertRaisesRegex(ValueError, "drifted"):
            MODULE.run(self.args())
        self.assertEqual(2, len(requests))
        self.assertTrue(all(payload is None for _, payload in requests))
        self.assertEqual(1, len(list(self.tmp.glob("*-original.json"))))

    def test_updated_at_drift_aborts_before_patch(self) -> None:
        calls = self.fake_apply(remote={**release("old"), "updated_at": "2026-12-01T00:00:00Z"})
        with mock.patch("builtins.print"), self.assertRaisesRegex(ValueError, "drifted"):
            MODULE.run(self.args())
        self.assertTrue(all(payload is None for _, payload in calls))

    def test_patch_changes_body_only_and_reads_back(self) -> None:
        self.approved_checkout()
        requests = []

        def api(path, body=None):
            if path == LATEST:
                return {"id": OTHER_LATEST_ID}
            requests.append((path, body))
            if body is not None:
                return release("new")
            return release("old") if len(requests) <= 2 else release("new")

        self.patch("api", api)
        with mock.patch("builtins.print"):
            MODULE.run(self.args())
        self.assertEqual(
            [{"body": "new", "make_latest": "false"}],
            [payload for _, payload in requests if payload is not None],
        )
        self.assertEqual(4, len(requests))
        backup = next(self.tmp.glob("*-original.json"))
        self.assertEqual(release("old"), json.loads(backup.read_text(encoding="utf-8")))

    def test_patching_the_latest_release_does_not_demote_it(self) -> None:
        patches = self.fake_github([RELEASE_ID, RELEASE_ID])
        with mock.patch("builtins.print"):
            MODULE.run(self.args())
        self.assertEqual([{"body": "new"}], patches)

    def test_changed_latest_designation_is_reported(self) -> None:
        self.fake_github([OTHER_LATEST_ID, RELEASE_ID])
        with mock.patch("builtins.print"), self.assertRaisesRegex(
            ValueError, "Latest release designation changed"
        ):
            MODULE.run(self.args())

    def test_moved_tag_ref_is_reported(self) -> None:
        self.fake_github([OTHER_LATEST_ID, OTHER_LATEST_ID])
        refs = ["f" * 40, "e" * 40]
        self.patch("tag_ref", lambda tag: refs.pop(0))
        with mock.patch("builtins.print"), self.assertRaisesRegex(ValueError, "Tag ref changed"):
            MODULE.run(self.args())

    def test_metadata_change_after_patch_is_reported(self) -> None:
        self.approved_checkout()
        count = 0

        def api(path, body=None):
            nonlocal count
            if path == LATEST:
                return {"id": OTHER_LATEST_ID}
            count += 1
            response = release("new" if count >= 3 else "old")
            if count == 4:
                response = copy.deepcopy(response)
                response["name"] = "unexpectedly changed"
            return response

        self.patch("api", api)
        with mock.patch("builtins.print"), self.assertRaisesRegex(
            ValueError, "Post-write verification"
        ):
            MODULE.run(self.args())

    def test_failed_patch_warns_that_it_may_have_been_applied(self) -> None:
        error = subprocess.CalledProcessError(1, ["gh"], stderr="HTTP 502")
        self.fake_apply(patch_error=error)
        with mock.patch("builtins.print"), self.assertRaisesRegex(
            ValueError, "may already have applied it.*HTTP 502"
        ):
            MODULE.run(self.args())

    # Command plumbing.

    def test_api_uses_patch_with_json_on_stdin_only_for_writes(self) -> None:
        seen = []

        def fake_run(command, **kwargs):
            seen.append((command, kwargs.get("input"), kwargs.get("timeout")))
            return subprocess.CompletedProcess(command, 0, stdout="{}", stderr="")

        with mock.patch.object(MODULE.subprocess, "run", fake_run):
            MODULE.api("repos/x/releases/1")
            MODULE.api("repos/x/releases/1", {"body": "b"})
        self.assertEqual((["gh", "api", "repos/x/releases/1"], None, 120), seen[0])
        self.assertEqual(
            ["gh", "api", "--method", "PATCH", "--input", "-", "repos/x/releases/1"], seen[1][0]
        )
        self.assertEqual({"body": "b"}, json.loads(seen[1][1]))

    def test_failed_command_stderr_is_printed(self) -> None:
        def fail(parsed):
            raise subprocess.CalledProcessError(1, ["gh"], stderr="HTTP 403: denied")

        self.patch("run", fail)
        with mock.patch.object(MODULE.sys, "argv", ["reconcile", "--tag", TAG]), mock.patch(
            "builtins.print"
        ) as printed:
            self.assertEqual(1, MODULE.main())
        self.assertIn("HTTP 403: denied", " ".join(str(c) for c in printed.call_args_list))

    def test_timed_out_command_is_reported_without_a_traceback(self) -> None:
        def time_out(parsed):
            raise subprocess.TimeoutExpired(["gh"], 120)

        self.patch("run", time_out)
        with mock.patch.object(MODULE.sys, "argv", ["reconcile", "--tag", TAG]), mock.patch(
            "builtins.print"
        ) as printed:
            self.assertEqual(1, MODULE.main())
        self.assertIn("ERROR:", " ".join(str(c) for c in printed.call_args_list))

    def test_source_checks_use_the_repository_root_not_the_cwd(self) -> None:
        def git(*args, cwd):
            return subprocess.run(
                ["git", "-c", "user.name=t", "-c", "user.email=t@example.com", *args],
                cwd=cwd,
                check=True,
                capture_output=True,
                text=True,
            ).stdout.strip()

        origin = self.tmp / "origin"
        origin.mkdir()
        git("init", "-q", "-b", "main", cwd=origin)
        (origin / "f").write_text("1")
        git("add", "f", cwd=origin)
        git("commit", "-qm", "one", cwd=origin)
        clone = self.tmp / "clone"
        git("clone", "-q", str(origin), str(clone), cwd=self.tmp)
        merged = git("rev-parse", "HEAD", cwd=clone)
        (clone / "f").write_text("2")
        git("commit", "-qam", "unmerged", cwd=clone)
        unmerged = git("rev-parse", "HEAD", cwd=clone)

        mock.patch.stopall()
        self.patch("ROOT", clone)
        self.assertEqual(unmerged, MODULE.source_head())
        self.assertTrue(MODULE.source_is_clean())
        self.assertTrue(MODULE.source_is_merged(merged))
        self.assertFalse(MODULE.source_is_merged(unmerged))
        (clone / "f").write_text("dirty")
        self.assertFalse(MODULE.source_is_clean())


if __name__ == "__main__":
    unittest.main()
