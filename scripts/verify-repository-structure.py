"""Validate repository boundaries and module/migration registration without dependencies."""

from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parents[1]


def validate(root):
    errors = []
    for name in (
        "README.md",
        "CONTRIBUTING.md",
        "SECURITY.md",
        ".editorconfig",
        "docs/README.md",
        "docs/architecture/service-catalog.md",
    ):
        if not (root / name).is_file():
            errors.append(f"Missing maintained entry point: {name}")

    workspace = (root / "go.work").read_text(encoding="utf-8")
    modules = re.findall(r"^\s+\./([^\s)]+)", workspace, re.MULTILINE)
    expected = {"pkg"} | {
        p.parent.relative_to(root).as_posix() for p in (root / "cmd").glob("*/go.mod")
    }
    if set(modules) != expected or len(modules) != len(set(modules)):
        errors.append("go.work must list each pkg/cmd module exactly once")
    for module in expected:
        for name in ("go.mod", "go.sum"):
            if not (root / module / name).is_file():
                errors.append(f"Missing {module}/{name}")

    services = {p.split("/", 1)[1] for p in expected if p.startswith("cmd/")}
    makefile = (root / "Makefile").read_text(encoding="utf-8")
    declaration = re.search(r"SERVICES\s*:=\s*(.*?)(?:\n\s*\n)", makefile, re.DOTALL)
    registered = declaration.group(1).replace("\\", "").split() if declaration else []
    if set(registered) != services or len(registered) != len(set(registered)):
        errors.append("Makefile SERVICES must match cmd modules exactly once")
    for name in ("ci.yml", "cd.yml"):
        workflow = (root / ".github/workflows" / name).read_text(encoding="utf-8")
        for service in services:
            if not re.search(
                r"^\s+- (?:name: )?" + re.escape(service) + r"\s*$",
                workflow,
                re.MULTILINE,
            ):
                errors.append(f"{name} does not register {service}")

    migrations = {}
    versions = {}
    for path in (root / "migrations").glob("*.sql"):
        match = re.fullmatch(r"(\d{6})_([a-z0-9_]+)\.(up|down)\.sql", path.name)
        if not match:
            errors.append(f"Invalid migration name: {path.name}")
            continue
        version, name, direction = match.groups()
        migrations.setdefault((version, name), set()).add(direction)
        versions.setdefault(version, set()).add(name)
    for key, directions in migrations.items():
        if directions != {"up", "down"}:
            errors.append(f"Migration requires reviewed up/down pair: {key}")
    for version, names in versions.items():
        if len(names) != 1:
            errors.append(f"Migration version reused: {version}")

    if (root / "apps").exists():
        errors.append("Frontend applications belong in Livento-Web/apps")
    forbidden = {".exe", ".test", ".out"}
    for path in root.iterdir():
        if path.is_file() and (path.suffix in forbidden or path.name in services):
            errors.append(f"Build artifact in repository root: {path.name}; use build/")
    for path in (root / "docs").glob("*.runbook*"):
        errors.append(
            f"Place runbooks under docs/runbooks/<kebab-case>.md: {path.name}"
        )
    for path in (root / "docs/runbooks").iterdir():
        if path.is_file() and not re.fullmatch(
            r"[a-z0-9]+(?:-[a-z0-9]+)*\.md", path.name
        ):
            errors.append(f"Invalid runbook name: {path.name}")
    return errors


if __name__ == "__main__":
    issues = validate(ROOT)
    if issues:
        print("\n".join(issues), file=sys.stderr)
        sys.exit(1)
    print(
        "PASS: repository boundaries, module registration, migrations and runbook layout"
    )
