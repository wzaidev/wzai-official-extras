"""Shared helpers for the official-extras build and index scripts.

Pure standard library; imported by build-index.py and build-adapters.py from
the same directory.
"""

from __future__ import annotations

import hashlib
import json
import re
import sys
from pathlib import Path

DEFAULT_REPOSITORY = "https://github.com/wzaidev/wzai-official-extras"

# Platform keys used in index.json and dist/<id>/<platform>/<id>.<ext>.
PLATFORMS = {
    "windows-amd64": {"goos": "windows", "goarch": "amd64", "ext": "dll"},
    "linux-amd64": {"goos": "linux", "goarch": "amd64", "ext": "so"},
    "linux-arm64": {"goos": "linux", "goarch": "arm64", "ext": "so"},
    "linux-musl-amd64": {"goos": "linux", "goarch": "amd64", "ext": "so"},
    "linux-musl-arm64": {"goos": "linux", "goarch": "arm64", "ext": "so"},
    "darwin-amd64": {"goos": "darwin", "goarch": "amd64", "ext": "dylib"},
    "darwin-arm64": {"goos": "darwin", "goarch": "arm64", "ext": "dylib"},
}

PLATFORM_ORDER = list(PLATFORMS.keys())

# Permission names understood by wzai/pluginabi (basic + sensitive).
BASIC_PERMISSIONS = {"events", "send_message", "log", "config", "service", "adapter"}
SENSITIVE_PERMISSIONS = {"terminal", "network", "filesystem"}
ALLOWED_PERMISSIONS = BASIC_PERMISSIONS | SENSITIVE_PERMISSIONS

ID_RE = re.compile(r"^[a-z0-9][a-z0-9._-]*$")
SHA256_RE = re.compile(r"^[0-9a-f]{64}$")

DEFAULT_LICENSE = "AGPL-3.0-or-later"
DEFAULT_KIND = "adapter"


def is_skipped_dir(name: str, include_template: bool) -> bool:
    if name.startswith("."):
        return True
    if name.startswith("_"):
        return not (include_template and name == "_template")
    return False


def iter_adapter_dirs(adapters_dir, include_template: bool = False, warn_orphans: bool = True):
    """Return adapter directories that contain plugin.json, sorted by name.

    Directories starting with "." or "_" are skipped (so the template
    adapters/_template never appears in index.json or release builds unless
    include_template is requested). A directory with go.mod but no plugin.json
    is reported as a warning.
    """
    root = Path(adapters_dir)
    if not root.is_dir():
        return []
    out = []
    for child in sorted(root.iterdir(), key=lambda p: p.name):
        if not child.is_dir():
            continue
        if is_skipped_dir(child.name, include_template):
            continue
        if not (child / "plugin.json").is_file():
            if warn_orphans and (child / "go.mod").is_file():
                print(
                    f"warning: {child} has go.mod but no plugin.json; skipped "
                    f"(every official adapter must ship plugin.json)",
                    file=sys.stderr,
                )
            continue
        out.append(child)
    return out




def iter_plugin_dirs(plugins_dir, warn_orphans: bool = True):
    """Return plugin directories under plugins/ that contain plugin.json."""
    root = Path(plugins_dir)
    if not root.is_dir():
        return []
    out = []
    for child in sorted(root.iterdir(), key=lambda p: p.name):
        if not child.is_dir():
            continue
        if child.name.startswith((".", "_")):
            continue
        if not (child / "plugin.json").is_file():
            if warn_orphans and (child / "go.mod").is_file():
                print(
                    f"warning: {child} has go.mod but no plugin.json; skipped",
                    file=sys.stderr,
                )
            continue
        out.append(child)
    return out

def _string_list(raw, field: str, path: Path, *, lower: bool = False, validate=None):
    if raw is None:
        return []
    if not isinstance(raw, list):
        raise ValueError(f"{path}: {field} must be an array of strings")
    out = []
    seen = set()
    for item in raw:
        if not isinstance(item, str):
            raise ValueError(f"{path}: {field} entries must be strings")
        value = item.strip()
        if lower:
            value = value.lower()
        if not value:
            continue
        if validate is not None and value not in validate:
            allowed = ", ".join(sorted(validate))
            raise ValueError(f"{path}: unknown {field} entry {value!r} (allowed: {allowed})")
        if value in seen:
            continue
        seen.add(value)
        out.append(value)
    return out


def load_metadata(adapter_dir, repository: str = DEFAULT_REPOSITORY) -> dict:
    """Load and normalize adapters/<dir>/plugin.json.

    Required fields: id, version. Defaults: name=id, kind="adapter",
    license="AGPL-3.0-or-later", permissions=[], tags=[], description="",
    homepage=<repo>/tree/main/adapters/<dir>. Unknown fields are ignored (the
    adapter's Go code may read extra fields such as "schema" from the same
    file).
    """
    adapter_dir = Path(adapter_dir)
    path = adapter_dir / "plugin.json"
    try:
        raw = json.loads(path.read_text(encoding="utf-8-sig"))
    except FileNotFoundError:
        raise ValueError(f"{path}: file not found") from None
    except json.JSONDecodeError as exc:
        raise ValueError(f"{path}: invalid JSON: {exc}") from None
    if not isinstance(raw, dict):
        raise ValueError(f"{path}: top-level value must be a JSON object")

    def text(field, default=""):
        value = raw.get(field, default)
        if value is None:
            return default
        if not isinstance(value, str):
            raise ValueError(f"{path}: {field} must be a string")
        return value.strip()

    plugin_id = text("id")
    if not plugin_id:
        raise ValueError(f"{path}: id is required")
    if not ID_RE.match(plugin_id):
        raise ValueError(
            f"{path}: invalid id {plugin_id!r} "
            f"(lowercase letters, digits, '.', '_' and '-'; must start with a letter or digit)"
        )
    version = text("version")
    if not version:
        raise ValueError(f"{path}: version is required")
    name = text("name") or plugin_id
    kind = text("kind") or DEFAULT_KIND
    license_name = text("license") or DEFAULT_LICENSE
    homepage = text("homepage")
    homepage_explicit = bool(homepage)
    if not homepage:
        homepage = f"{repository.rstrip('/')}/tree/main/{adapter_dir.parent.name}/{adapter_dir.name}"
    repo = text("repo") or None
    description = text("description")
    author = text("author")
    permissions = _string_list(raw.get("permissions"), "permissions", path, lower=True, validate=ALLOWED_PERMISSIONS)
    tags = _string_list(raw.get("tags"), "tags", path)
    events = _string_list(raw.get("events"), "events", path)
    # Optional build hints: top-level "build_package" or nested
    # "build": {"package": "./cmd/adapter"}. Defaults to "." (module root).
    build_package = text("build_package")
    build = raw.get("build")
    if not build_package and isinstance(build, dict) and isinstance(build.get("package"), str):
        build_package = build["package"].strip()
    build_package = build_package or "."

    return {
        "id": plugin_id,
        "name": name,
        "description": description,
        "version": version,
        "kind": kind,
        "license": license_name,
        "permissions": permissions,
        "tags": tags,
        "events": events,
        "homepage": homepage,
        "homepage_explicit": homepage_explicit,
        "author": author,
        "repo": repo,
        "dir": adapter_dir,
        "dir_name": adapter_dir.name,
        "build_package": build_package,
    }


def artifact_path(dist_dir, plugin_id: str, platform: str):
    """Locate the built library for one plugin/platform under dist/.

    Canonical layout: dist/<id>/<platform>/<id>.<ext> (ext is dll/so/dylib).
    As a convenience, if the canonical file is missing and the platform
    directory contains exactly one file with the right extension, that file
    is used. Returns a Path or None if no artifact exists.
    """
    spec = PLATFORMS[platform]
    folder = Path(dist_dir) / plugin_id / platform
    ext = "." + spec["ext"]
    expected = folder / f"{plugin_id}{ext}"
    if expected.is_file():
        return expected
    if not folder.is_dir():
        return None
    candidates = sorted(
        p for p in folder.iterdir()
        if p.is_file() and p.suffix.lower() == ext and not p.name.startswith(".")
    )
    if len(candidates) == 1:
        return candidates[0]
    if len(candidates) > 1:
        names = ", ".join(p.name for p in candidates)
        raise ValueError(
            f"ambiguous artifacts in {folder}: {names}; expected {expected.name}"
        )
    return None


def file_digest(path) -> tuple[str, int]:
    """Return (lowercase sha256 hex, size in bytes) for path."""
    hasher = hashlib.sha256()
    size = 0
    with open(path, "rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            hasher.update(chunk)
            size += len(chunk)
    return hasher.hexdigest(), size


def release_asset_name(plugin_id: str, platform: str) -> str:
    """Flat release asset filename: <id>-<platform>.<ext>."""
    return f"{plugin_id}-{platform}.{PLATFORMS[platform]['ext']}"


def render_artifact_url(base_url: str, *, plugin_id: str, version: str, platform: str, filename: str) -> str:
    """Render the download URL for one artifact.

    If base_url contains "{", it is treated as a template with the placeholders
    {version} (plugin version without leading v), {tag} (v<version>), {id},
    {platform}, {ext} and {filename}. Otherwise base_url is treated as a base
    directory and the raw dist layout "<id>/<platform>/<filename>" is appended.
    """
    if "{" in base_url:
        try:
            return base_url.format(
                version=version,
                tag="v" + version,
                id=plugin_id,
                platform=platform,
                ext=PLATFORMS[platform]["ext"],
                filename=filename,
            )
        except (KeyError, IndexError, ValueError) as exc:
            raise ValueError(f"invalid --base-url template {base_url!r}: {exc}") from None
    return f"{base_url.rstrip('/')}/{plugin_id}/{platform}/{filename}"
