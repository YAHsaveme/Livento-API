"""Read public upstream metadata and local skill hashes; emit JSON, never install.

Only allowlisted public repositories and the npm registry are queried for metadata.
No local content, credentials, environment, conversations or project code is sent.
Use --local-only for an offline integrity check. Redirect stdout to retain evidence.
"""

import argparse
from concurrent.futures import ThreadPoolExecutor
from datetime import datetime, timezone
import hashlib
import json
import os
from pathlib import Path
import re
import subprocess
import urllib.error
import urllib.request


MANIFESTS = (
    "ecc-installation.json",
    "livento-extra-skill-installation.json",
    "autoskills-installation.json",
    "livento-reviewed-skill-installation.json",
    "livento-expanded-skill-installation.json",
)
REPOSITORIES = (
    "affaan-m/ECC",
    "Kritt-ai/open-kritt",
    "midudev/autoskills",
    "Toolsai/auto-skill",
    "MaTriXy/auto-skill",
    "ECNU-ICALK/AutoSkill",
    "666ghj/MiroFish",
)
# Reviewed application baselines; these are not installation manifests.
APPLICATION_BASELINES = {
    "Kritt-ai/open-kritt": "980f58af2c7f3da4acb359482f5c9f79523f28ee",
    "666ghj/MiroFish": "39d849138ef254f6c737ab4c4705e5545dbe31d4",
}
ADDITIONAL_REPOSITORIES = frozenset(
    """Tencent/WeKnora alibaba/open-code-review
affaan-m/ECC ayghri/i-have-adhd stablyai/orca addyosmani/agent-skills
Tencent/BrowserSkill danieldev23/frida-ssl-bypass yashab-cyber/HackGpt
nexu-io/open-design nextlevelbuilder/ui-ux-pro-max-skill calesthio/OpenMontage
Nutlope/hallmark robert-mcdermott/ai-knowledge-graph google-labs-code/design.md
0xranx/OpenContext Shad0w-ops/H.I.V.E Kritt-ai/open-kritt open-webui/open-webui
THU-MAIC/OpenMAIC miuuyy/codex-chatgpt-web AhmadIbrahiim/Website-downloader
drawdb-io/drawdb viettranx/3dviz-pro-max huytranvan2010/AI-auto-generate-video
ChromeDevTools/chrome-devtools-mcp tt-a1i/archify h4ckf0r0day/obscura
mattpocock/skills VersusControl/devops-ai-guidelines github/spec-kit
cporter202/agentic-ai-apis""".split()
)


def public_json(url):
    request = urllib.request.Request(
        url,
        headers={
            "User-Agent": "Livento-public-source-review",
            "Accept": "application/json",
        },
    )
    with urllib.request.urlopen(request, timeout=25) as response:
        raw = response.read(20 * 1024 * 1024 + 1)
    if len(raw) > 20 * 1024 * 1024:
        raise ValueError("response_size_limit")
    return json.loads(raw)


def audit_manifests(root):
    audits, baselines = [], dict(APPLICATION_BASELINES)
    for name in MANIFESTS:
        report = {"manifest": name, "files_checked": 0, "mismatches": []}
        if (
            name
            in (
                "livento-reviewed-skill-installation.json",
                "livento-expanded-skill-installation.json",
            )
            and not (root / name).exists()
        ):
            # Optional: other developer machines need not install personal skills.
            continue
        try:
            manifest = json.loads((root / name).read_text(encoding="utf-8"))
            report["skill_count"] = len(manifest["skills"])
            for entry in [manifest, *manifest["skills"]]:
                repository = entry.get("repository", "").removeprefix(
                    "https://github.com/"
                )
                commit = entry.get("commit", "")
                if repository in REPOSITORIES and re.fullmatch(r"[0-9a-f]{40}", commit):
                    baselines[repository] = commit
            for skill in manifest["skills"]:
                directory = Path(skill["directory"]).resolve()
                if directory == root or not directory.is_relative_to(root):
                    raise ValueError("skill_directory_outside_root")
                files = skill.get("files", {"SKILL.md": skill.get("sha256")})
                if not isinstance(files, dict) or not files:
                    raise ValueError("empty_or_invalid_file_manifest")
                for relative, expected in files.items():
                    if not isinstance(expected, str) or not re.fullmatch(
                        r"[0-9a-f]{64}", expected
                    ):
                        raise ValueError("invalid_expected_hash")
                    path = (directory / relative.replace("\\", "/")).resolve()
                    if not path.is_relative_to(directory):
                        raise ValueError("manifest_file_outside_skill")
                    report["files_checked"] += 1
                    actual = (
                        hashlib.sha256(path.read_bytes()).hexdigest()
                        if path.is_file()
                        else None
                    )
                    if actual != expected:
                        report["mismatches"].append(
                            str(path.relative_to(root)).replace("\\", "/")
                        )
            report["status"] = "match" if not report["mismatches"] else "local_drift"
        except (OSError, ValueError, KeyError, TypeError, AttributeError):
            report["status"] = "unverified"
            report["error"] = "manifest_unreadable_or_invalid"
        audits.append(report)
    # MiroFish is a local wrapper with prose provenance, not an upstream package.
    reference = root / "mirofish/references/upstream.md"
    if reference.is_file():
        match = re.search(
            r"Commit: ([0-9a-f]{40})", reference.read_text(encoding="utf-8")
        )
        if match:
            baselines["666ghj/MiroFish"] = match.group(1)
    return audits, baselines


def read_tree(repository, commit):
    data = public_json(
        f"https://api.github.com/repos/{repository}/git/trees/{commit}?recursive=1"
    )
    if data.get("truncated") is not False:
        raise ValueError("incomplete_recursive_tree")
    return {
        item["path"]: item["sha"] for item in data["tree"] if item["type"] == "blob"
    }


def review_repository(repository, baseline):
    result = {
        "repository": f"https://github.com/{repository}",
        "baseline_commit": baseline,
    }
    try:
        latest = public_json(
            f"https://api.github.com/repos/{repository}/commits?per_page=1"
        )[0]
        head = latest["sha"]
        if not re.fullmatch(r"[0-9a-f]{40}", head):
            raise ValueError("invalid_commit")
        result.update(
            head_commit=head, committed_at=latest["commit"]["committer"]["date"]
        )
        current = read_tree(repository, head)
        skills = [path for path in current if Path(path).name.lower() == "skill.md"]
        result.update(
            tree_complete=True, blob_count=len(current), skill_file_count=len(skills)
        )
        # Avoid importing or listing sample experience corpora in the report.
        result["canonical_skill_count"] = sum(
            path.startswith("skills/") for path in skills
        )
        if not baseline:
            result["status"] = "baseline_missing"
        elif baseline == head:
            result.update(status="unchanged", changed_files=[])
        else:
            previous = read_tree(repository, baseline)
            changed = []
            for path in sorted(current.keys() | previous.keys()):
                if current.get(path) != previous.get(path):
                    kind = (
                        "added"
                        if path not in previous
                        else "removed"
                        if path not in current
                        else "modified"
                    )
                    changed.append({"path": path, "status": kind})
            result.update(
                status="changed",
                changed_files=changed,
                compare_url=f"https://github.com/{repository}/compare/{baseline}...{head}",
            )
    except urllib.error.HTTPError as error:
        result.update(status="unverified", error=f"http_{error.code}")
    except (OSError, ValueError, KeyError, IndexError, TypeError):
        result.update(status="unverified", error="network_or_metadata_error")
    return result


def review_additional_source(snapshot):
    """Reuse a complete content-addressed tree when HEAD is unchanged.

    Anonymous ls-remote avoids two GitHub REST calls per unchanged repository.
    Only public allowlisted URLs are accepted; credentials are not requested.
    """
    repository = snapshot.get("repository", "").removeprefix("https://github.com/")
    baseline = snapshot.get("commit", "")
    result = {"repository": snapshot.get("repository"), "baseline_commit": baseline}
    try:
        if repository not in ADDITIONAL_REPOSITORIES or not re.fullmatch(
            r"[0-9a-f]{40}", baseline
        ):
            raise ValueError("source_not_allowlisted")
        if (
            snapshot.get("status") != "verified"
            or snapshot.get("tree_complete") is not True
        ):
            raise ValueError("baseline_tree_unverified")
        process = subprocess.run(
            [
                "git",
                "-c",
                "credential.helper=",
                "-c",
                "credential.interactive=false",
                "ls-remote",
                f"https://github.com/{repository}.git",
                "HEAD",
            ],
            capture_output=True,
            text=True,
            timeout=30,
            env={**os.environ, "GIT_TERMINAL_PROMPT": "0"},
        )
        if process.returncode != 0:
            raise ValueError("public_head_unavailable")
        head = next(
            line.split()[0]
            for line in process.stdout.splitlines()
            if line.endswith("\tHEAD")
        )
        if not re.fullmatch(r"[0-9a-f]{40}", head):
            raise ValueError("invalid_commit")
        result["head_commit"] = head
        if head == baseline:
            result.update(
                status="unchanged",
                changed_files=[],
                tree_complete=True,
                tree_evidence="previous_complete_tree_at_identical_commit",
            )
        else:
            current, previous = (
                read_tree(repository, head),
                read_tree(repository, baseline),
            )
            changed = [
                {
                    "path": path,
                    "status": "added"
                    if path not in previous
                    else "removed"
                    if path not in current
                    else "modified",
                }
                for path in sorted(current.keys() | previous.keys())
                if current.get(path) != previous.get(path)
            ]
            result.update(
                status="changed",
                tree_complete=True,
                changed_files=changed,
                skill_file_count=sum(
                    Path(path).name.lower() == "skill.md" for path in current
                ),
                compare_url=f"https://github.com/{repository}/compare/{baseline}...{head}",
            )
    except (
        OSError,
        ValueError,
        KeyError,
        TypeError,
        StopIteration,
        subprocess.TimeoutExpired,
    ):
        result.update(status="unverified", error="public_source_or_baseline_unverified")
    return result


def additional_snapshots(report):
    snapshots = report["repositories"]
    repositories = [
        item["repository"].removeprefix("https://github.com/") for item in snapshots
    ]
    if set(repositories) != ADDITIONAL_REPOSITORIES or len(repositories) != len(
        ADDITIONAL_REPOSITORIES
    ):
        raise ValueError("incomplete_or_duplicate_source_inventory")
    return [
        source
        for source in snapshots
        if source["repository"].removeprefix("https://github.com/") not in REPOSITORIES
    ]


def prior_review_heads(report):
    records = report["repositories"] + report.get("additional_repositories", [])
    heads = {}
    for record in records:
        repository = record["repository"].removeprefix("https://github.com/")
        if repository not in set(REPOSITORIES) | ADDITIONAL_REPOSITORIES:
            raise ValueError("prior_source_not_allowlisted")
        if (
            record.get("status") not in ("changed", "unchanged")
            or record.get("tree_complete") is not True
        ):
            continue
        head = record["head_commit"]
        if not re.fullmatch(r"[0-9a-f]{40}", head):
            raise ValueError("invalid_prior_head")
        heads[repository] = head
    return heads


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument(
        "--skills-root", type=Path, default=Path.home() / ".codex/skills"
    )
    parser.add_argument("--local-only", action="store_true")
    parser.add_argument(
        "--repository-report",
        type=Path,
        help="Previous tool-repositories.json containing complete public source trees",
    )
    parser.add_argument(
        "--prior-review",
        type=Path,
        help="Compare with verified heads from the preceding audit, separately from installed hashes",
    )
    args = parser.parse_args()
    audits, baselines = audit_manifests(args.skills_root.resolve())
    prior_heads = {}
    if args.prior_review:
        try:
            prior_heads = prior_review_heads(
                json.loads(args.prior_review.read_text(encoding="utf-8-sig"))
            )
            baselines.update(
                {
                    repo: head
                    for repo, head in prior_heads.items()
                    if repo in REPOSITORIES
                }
            )
        except (OSError, ValueError, KeyError, TypeError, AttributeError):
            parser.error("Prior review is unreadable or invalid")
    result = {
        "schema_version": 1,
        "checked_at": datetime.now(timezone.utc).isoformat(),
        "mode": "read_only_no_install_no_runtime_no_upload",
        "local_manifests": audits,
        "comparison_basis": "prior_verified_review_heads"
        if args.prior_review
        else "installation_and_source_inventory_baselines",
    }
    if not args.local_only:
        with ThreadPoolExecutor(max_workers=4) as executor:
            result["repositories"] = list(
                executor.map(
                    lambda repository: review_repository(
                        repository, baselines.get(repository)
                    ),
                    REPOSITORIES,
                )
            )
        if args.repository_report:
            try:
                additional = additional_snapshots(
                    json.loads(args.repository_report.read_text(encoding="utf-8"))
                )
                additional = [
                    dict(
                        source,
                        commit=prior_heads.get(
                            source["repository"].removeprefix("https://github.com/"),
                            source["commit"],
                        ),
                    )
                    for source in additional
                ]
                with ThreadPoolExecutor(max_workers=4) as executor:
                    result["additional_repositories"] = list(
                        executor.map(review_additional_source, additional)
                    )
            except (OSError, ValueError, KeyError, TypeError, AttributeError):
                result["additional_repositories"] = [
                    {"status": "unverified", "error": "invalid_repository_report"}
                ]
        try:
            npm = public_json("https://registry.npmjs.org/autoskills/latest")
            result["npm_autoskills"] = {
                "status": "verified",
                "url": "https://registry.npmjs.org/autoskills/latest",
                **{key: npm.get(key) for key in ("version", "engines", "license")},
            }
        except (OSError, ValueError, KeyError, TypeError):
            result["npm_autoskills"] = {"status": "unverified"}
    print(json.dumps(result, indent=2, ensure_ascii=True))
    invalid = any(audit["status"] != "match" for audit in audits)
    invalid |= any(
        repo["status"] in ("unverified", "baseline_missing")
        for repo in result.get("repositories", [])
    )
    invalid |= result.get("npm_autoskills", {}).get("status") == "unverified"
    invalid |= any(
        repo["status"] == "unverified"
        for repo in result.get("additional_repositories", [])
    )
    return 1 if invalid else 0


if __name__ == "__main__":
    raise SystemExit(main())
