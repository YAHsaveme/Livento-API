"""Bundle the operator spec into the self-contained Swagger document; --check is read-only."""

import argparse
from pathlib import Path
import re

ROOT = Path(__file__).resolve().parents[1] / "docs/openapi"
parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument(
    "--write",
    action="store_true",
    help="Update reviewed bundle sections after editing the source spec",
)
parser.add_argument(
    "--check", action="store_true", help="Verify generated sections (the default)"
)
args = parser.parse_args()
source = (ROOT / "runtime-operations.openapi.yaml").read_text(encoding="utf-8")
target = ROOT / "livento-local.openapi.yaml"
bundle = target.read_text(encoding="utf-8")
paths = source.split("\npaths:\n", 1)[1].split("\ncomponents:\n", 1)[0]
schemas = source.split("\n  schemas:\n", 1)[1].rstrip()
for name in ("Catalog", "Execution"):
    paths = paths.replace(
        f"#/components/schemas/{name}",
        f"#/components/schemas/AIRuntimeOperations{name}",
    )
    schemas = schemas.replace(
        f"    {name}:", f"    AIRuntimeOperations{name}:"
    ).replace(
        f"#/components/schemas/{name}",
        f"#/components/schemas/AIRuntimeOperations{name}",
    )

# Per-operation auth must survive moving out of the source document's global scope.
paths = re.sub(
    r"^(    (?:get|post):)$",
    r"\1\n      security: [{bearerAuth: []}]",
    paths,
    flags=re.M,
)


def section(content, name, body, anchor, indent):
    start = f"{indent}# BEGIN GENERATED runtime-operations {name}"
    end = f"{indent}# END GENERATED runtime-operations {name}"
    generated = start + "\n" + body + "\n" + end
    pattern = re.escape(start) + r"[\s\S]*?" + re.escape(end)
    if re.search(pattern, content):
        return re.sub(pattern, lambda _: generated, content)
    return content.replace(anchor, anchor + generated + "\n", 1)


legacy = (
    r"  /api/v1/operations/ai-runtime/(?:capabilities|execute):\n    \$ref: '[^']+'\n"
)
updated = re.sub(legacy, "", bundle)
updated = section(updated, "paths", paths, "paths:\n", "  ")
updated = section(updated, "schemas", schemas, "  schemas:\n", "    ")
if args.write:
    target.write_text(updated, encoding="utf-8", newline="\n")
    print("Updated self-contained operator OpenAPI bundle sections.")
elif bundle != updated:
    raise SystemExit(
        "Operator OpenAPI bundle is stale. Review the source spec, then run this script with --write."
    )
else:
    print("PASS: self-contained operator OpenAPI bundle matches its source spec.")
