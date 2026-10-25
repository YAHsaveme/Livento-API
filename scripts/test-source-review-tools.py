"""Offline checks for provenance failure handling and planning calculations."""

import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch


def load(name):
    spec = importlib.util.spec_from_file_location(
        name, Path(__file__).with_name(name + ".py")
    )
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


review = load("review-skill-sources")
capacity = load("estimate-notification-capacity")


class SourceIntegrityTests(unittest.TestCase):
    def audit(self, root, directory, files):
        (root / "fixture.json").write_text(
            json.dumps(
                {
                    "skills": [{"directory": str(directory), "files": files}],
                }
            ),
            encoding="utf-8",
        )
        with patch.object(review, "MANIFESTS", ("fixture.json",)):
            return review.audit_manifests(root)[0][0]

    def test_modified_or_missing_file_is_not_a_match(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder).resolve()
            skill = root / "skill"
            skill.mkdir()
            source = skill / "SKILL.md"
            source.write_bytes(b"reviewed")
            expected = hashlib.sha256(source.read_bytes()).hexdigest()
            self.assertEqual(
                self.audit(root, skill, {"SKILL.md": expected})["status"], "match"
            )
            source.write_bytes(b"changed")
            self.assertEqual(
                self.audit(root, skill, {"SKILL.md": expected})["status"], "local_drift"
            )
            source.unlink()
            self.assertEqual(
                self.audit(root, skill, {"SKILL.md": expected})["status"], "local_drift"
            )

    def test_manifest_cannot_read_outside_skill_or_root(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder).resolve()
            for directory, relative in [
                (root / "skill", "../private.txt"),
                (root.parent / "outside", "SKILL.md"),
                (root, "SKILL.md"),
            ]:
                with self.subTest(directory=directory, relative=relative):
                    self.assertEqual(
                        self.audit(root, directory, {relative: "0" * 64})["status"],
                        "unverified",
                    )

    def test_missing_hash_or_empty_file_map_is_not_a_match(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder).resolve()
            for files in [{}, None, {"missing.md": None}, {"missing.md": "invalid"}]:
                with self.subTest(files=files):
                    self.assertEqual(
                        self.audit(root, root / "skill", files)["status"], "unverified"
                    )

    def test_truncated_tree_is_rejected(self):
        with patch.object(
            review, "public_json", return_value={"truncated": True, "tree": []}
        ):
            with self.assertRaisesRegex(ValueError, "incomplete_recursive_tree"):
                review.read_tree("affaan-m/ECC", "a" * 40)

    def test_network_error_is_never_unchanged(self):
        with patch.object(review, "public_json", side_effect=OSError("offline")):
            self.assertEqual(
                review.review_repository("affaan-m/ECC", "a" * 40)["status"],
                "unverified",
            )

    def test_additional_source_rejects_unknown_urls_without_network(self):
        with patch.object(review.subprocess, "run") as run:
            result = review.review_additional_source(
                {"repository": "https://example.com/private", "commit": "a" * 40}
            )
        self.assertEqual(result["status"], "unverified")
        run.assert_not_called()

    def test_incomplete_inventory_cannot_silently_pass(self):
        with self.assertRaises(ValueError):
            review.additional_snapshots({"repositories": []})

    def test_failed_prior_check_does_not_replace_verified_baseline(self):
        records = [
            {
                "repository": "https://github.com/affaan-m/ECC",
                "head_commit": "b" * 40,
                "tree_complete": True,
                "status": "changed",
            },
            {
                "repository": "https://github.com/Kritt-ai/open-kritt",
                "head_commit": "c" * 40,
                "tree_complete": False,
                "status": "unverified",
            },
        ]
        self.assertEqual(
            review.prior_review_heads({"repositories": records}),
            {"affaan-m/ECC": "b" * 40},
        )

    def test_identical_commit_reuses_complete_tree_evidence(self):
        sha = "a" * 40
        snapshot = {
            "repository": "https://github.com/addyosmani/agent-skills",
            "commit": sha,
            "status": "verified",
            "tree_complete": True,
        }
        with (
            patch.object(
                review.subprocess,
                "run",
                return_value=SimpleNamespace(returncode=0, stdout=sha + "\tHEAD\n"),
            ),
            patch.object(review, "read_tree") as tree,
        ):
            result = review.review_additional_source(snapshot)
        self.assertEqual(result["status"], "unchanged")
        self.assertEqual(
            result["tree_evidence"], "previous_complete_tree_at_identical_commit"
        )
        tree.assert_not_called()

    def test_complete_diff_includes_removed_and_added_files(self):
        head = "b" * 40
        latest = [{"sha": head, "commit": {"committer": {"date": "2026-09-21"}}}]
        with (
            patch.object(review, "public_json", return_value=latest),
            patch.object(
                review,
                "read_tree",
                side_effect=[{"new": "2", "same": "1"}, {"old": "3", "same": "1"}],
            ),
        ):
            result = review.review_repository("affaan-m/ECC", "a" * 40)
        self.assertEqual(result["status"], "changed")
        self.assertEqual(
            result["changed_files"],
            [{"path": "new", "status": "added"}, {"path": "old", "status": "removed"}],
        )


class CapacityTests(unittest.TestCase):
    def test_retry_work_is_included_in_backlog_drain(self):
        result = capacity.estimate()
        self.assertAlmostEqual(result["average_deliveries_per_second"], 2314.8148148)
        self.assertAlmostEqual(result["planned_attempts_per_second"], 12500)
        self.assertAlmostEqual(
            result["drain_minutes_at_peak_with_retry_factor"], 23.3333333
        )
        self.assertEqual(result["raw_retained_payload_tb"], 36)
        self.assertFalse(result["is_benchmark"])

    def test_invalid_or_impossible_assumptions_fail(self):
        for values in [
            dict(target_utilization=1),
            dict(target_utilization=0),
            dict(attempts_per_delivery=0.5),
            dict(peak_per_minute=1),
            dict(mean_latency_ms=float("nan")),
            dict(retention_days=float("inf")),
            dict(replicas=-1),
            dict(retention_days=1e308),
        ]:
            with self.subTest(values=values), self.assertRaises(ValueError):
                capacity.estimate(**values)


if __name__ == "__main__":
    unittest.main()
