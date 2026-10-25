"""Verify reviewed AI contracts without importing, executing or writing AI code."""

import argparse
import hashlib
import json
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]


def verify_references(node, document):
    if isinstance(node, dict):
        if "$ref" in node:
            reference = node["$ref"]
            if not reference.startswith("#/"):
                raise ValueError(f"Unreviewed external reference: {reference}")
            value = document
            for part in reference[2:].split("/"):
                value = value[part.replace("~1", "/").replace("~0", "~")]
        for value in node.values():
            verify_references(value, document)
    elif isinstance(node, list):
        for value in node:
            verify_references(value, document)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--ai-root",
        type=Path,
        help="Optional immutable AI checkout to compare with reviewed snapshots",
    )
    args = parser.parse_args()
    manifest = json.loads(
        (ROOT / "docs/openapi/upstream/provenance.json").read_text(encoding="utf-8")
    )
    count = 0
    for contract in manifest["contracts"]:
        snapshot = ROOT / contract["snapshot"]
        data = snapshot.read_bytes()
        assert hashlib.sha256(data).hexdigest() == contract["sha256"], (
            f"Snapshot drift: {snapshot}"
        )
        if args.ai_root:
            assert data == (args.ai_root / contract["source"]).read_bytes(), (
                f"AI contract changed: {contract['service']}. Review before updating."
            )
        document = json.loads(data)
        verify_references(document, document)
        ids = [op["operation_id"] for op in contract["operations"]]
        assert all(ids) and len(ids) == len(set(ids)), (
            "Missing or duplicate operation IDs"
        )
        if contract["service"] == "backend_service":
            embedded = (
                ROOT
                / "cmd/ai-connector-service/internal/runtimeops/contracts/backend.openapi.json"
            )
            assert data == embedded.read_bytes(), (
                "Embedded operator catalog does not match reviewed backend snapshot"
            )
        count += len(ids)
    print(
        f"PASS: {len(manifest['contracts'])} schemas, {count} operations, local references and embedded catalog match."
    )


if __name__ == "__main__":
    main()
