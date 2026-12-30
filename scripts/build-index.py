#!/usr/bin/env python3
"""Generate or validate index.json for wzai-official-extras.

Scans adapters/*/plugin.json and built artifacts under
dist/<id>/<platform>/<id>.<ext>, then writes index.json (schema 1):

  {
    "schema": 1,
    "generated_at": "2026-12-29T00:00:00Z",
    "repository": "https://github.com/wzaidev/wzai-official-extras",
    "plugins": [
      {
        "id": "gooq",
        "name": "gooq",
        "description": "...",
        "version": "1.0.0",
        "kind": "adapter",
        "license": "AGPL-3.0-only",
        "permissions": ["adapter", "log", "events"],
        "tags": ["qq"],
        "homepage": "https://github.com/...",
        "platforms": {
          "windows-amd64": {"url": "...", "sha256": "<64 hex>", "size": 123}
        }
      }
    ]
  }

By default only plugins with at least one built artifact are listed, so the
checked-in index.json never advertises something without a download. Use
--include-unbuilt to emit entries with an empty "platforms" object.

Examples:
  python scripts/build-index.py --check
  python scripts/build-index.py --output index.json
  python scripts/build-index.py --dist-dir dist --release-dir release-assets \\
      --base-url "https://github.com/wzaidev/wzai-official-extras/releases/download/v1.0.0/{id}-{platform}.{ext}"
  python scripts/build-index.py --base-url https://raw.githubusercontent.com/wzaidev/wzai-official-extras/main/dist
"""

from __future__ import annotations

import argparse
import datetime as _dt
import json
import os
import shutil
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import plugin_common as pc  # noqa: E402

DEFAULT_BASE_URL = (
    "https://github.com/wzaidev/wzai-official-extras/releases/download/"
    "v{version}/{id}-{platform}.{ext}"
)


def utc_now() -> str:
    return _dt.datetime.now(_dt.timezone.utc).replace(microsecond=0).isoformat().replace("+00:00", "Z")


def build_index(args) -> dict:
    adapters_dir = Path(args.adapters_dir)
    plugins_dir = Path(args.plugins_dir)
    dist_dir = Path(args.dist_dir)
    release_dir = Path(args.release_dir) if args.release_dir else None
    if release_dir is not None:
        release_dir.mkdir(parents=True, exist_ok=True)

    plugins = []
    seen = {}
    all_meta_dirs = list(pc.iter_adapter_dirs(adapters_dir)) + list(pc.iter_plugin_dirs(plugins_dir))
    for adapter_dir in all_meta_dirs:
        meta = pc.load_metadata(adapter_dir, args.repository)
        pid = meta["id"]
        if pid in seen:
            raise ValueError(f"duplicate plugin id {pid!r}: {seen[pid]} and {adapter_dir}")
        seen[pid] = adapter_dir

        platforms = {}
        for platform in pc.PLATFORM_ORDER:
            path = pc.artifact_path(dist_dir, pid, platform)
            if path is None:
                continue
            digest, size = pc.file_digest(path)
            if size <= 0:
                raise ValueError(f"artifact is empty: {path}")
            url = pc.render_artifact_url(
                args.base_url,
                plugin_id=pid,
                version=meta["version"],
                platform=platform,
                filename=path.name,
            )
            platforms[platform] = {"url": url, "sha256": digest, "size": size}
            if release_dir is not None:
                target = release_dir / pc.release_asset_name(pid, platform)
                shutil.copy2(path, target)
                print(f"release asset: {target} <- {path}", file=sys.stderr)

        if not platforms and not args.include_unbuilt:
            print(
                f"note: skipping {pid}: no built artifacts under {dist_dir / pid} "
                f"(use --include-unbuilt to list it anyway)",
                file=sys.stderr,
            )
            continue

        entry = {
            "id": pid,
            "name": meta["name"],
            "description": meta["description"],
            "version": meta["version"],
            "kind": meta["kind"],
            "license": meta["license"],
            "permissions": meta["permissions"],
            "tags": meta["tags"],
            "homepage": meta["homepage"],
            "platforms": platforms,
        }
        if meta["author"]:
            entry["author"] = meta["author"]
        if meta["repo"]:
            entry["repo"] = meta["repo"]
        if meta["events"]:
            entry["events"] = meta["events"]
        plugins.append(entry)

    if args.require_any and not plugins:
        raise ValueError(
            f"no indexable plugins found (adapters dir: {adapters_dir}, dist dir: {dist_dir})"
        )
    plugins.sort(key=lambda e: e["id"])
    return {
        "schema": 1,
        "generated_at": args.generated_at or utc_now(),
        "repository": args.repository,
        "plugins": plugins,
    }


def _no_duplicate_keys(pairs):
    out = {}
    for key, value in pairs:
        if key in out:
            raise ValueError(f"duplicate JSON key {key!r}")
        out[key] = value
    return out


def _require_str(value, where: str):
    if not isinstance(value, str) or not value.strip():
        raise ValueError(f"{where} must be a non-empty string")
    return value


def _require_str_list(value, where: str):
    if not isinstance(value, list) or any(not isinstance(v, str) for v in value):
        raise ValueError(f"{where} must be an array of strings")
    return value


def validate_index(args) -> list[str]:
    """Validate args.output against the schema, plugin.json and local dist.

    Returns a list of non-fatal warnings. Raises ValueError on errors.
    """
    path = Path(args.output)
    if not path.is_file():
        raise ValueError(f"{path} does not exist")
    try:
        data = json.loads(
            path.read_text(encoding="utf-8-sig"), object_pairs_hook=_no_duplicate_keys
        )
    except json.JSONDecodeError as exc:
        raise ValueError(f"{path}: invalid JSON: {exc}") from None
    if not isinstance(data, dict):
        raise ValueError(f"{path}: top-level value must be a JSON object")

    schema = data.get("schema")
    if isinstance(schema, bool) or schema != 1:
        raise ValueError(f"{path}: schema must be 1, got {schema!r}")
    if "generated_at" in data:
        _require_str(data["generated_at"], f"{path}: generated_at")
    if "repository" in data:
        _require_str(data["repository"], f"{path}: repository")
    plugins = data.get("plugins")
    if not isinstance(plugins, list):
        raise ValueError(f"{path}: plugins must be an array")

    adapters = {}
    adapter_dirs = {}
    plugins_dir = Path(args.plugins_dir)
    all_meta_dirs = list(pc.iter_adapter_dirs(args.adapters_dir)) + list(pc.iter_plugin_dirs(plugins_dir))
    for adapter_dir in all_meta_dirs:
        meta = pc.load_metadata(adapter_dir, args.repository)
        pid = meta["id"]
        if pid in adapters:
            raise ValueError(f"duplicate plugin id {pid!r}: {adapter_dirs[pid]} and {adapter_dir}")
        adapters[pid] = meta
        adapter_dirs[pid] = adapter_dir

    warnings = []
    seen_ids = set()
    for index, entry in enumerate(plugins):
        where = f"{path}: plugins[{index}]"
        if not isinstance(entry, dict):
            raise ValueError(f"{where} must be an object")
        _require_str(entry.get("id"), f"{where}.id")
        pid = entry["id"]
        where = f"{path}: plugins[{index}] ({pid})"
        if pid in seen_ids:
            raise ValueError(f"{where}: duplicate plugin id")
        seen_ids.add(pid)

        for field in ("name", "description", "version", "kind", "license", "homepage"):
            if field not in entry:
                raise ValueError(f"{where}: missing field {field!r}")
            if field == "description" and entry[field] == "":
                continue
            _require_str(entry[field], f"{where}.{field}")
        for field in ("permissions", "tags"):
            if field not in entry:
                raise ValueError(f"{where}: missing field {field!r}")
            _require_str_list(entry[field], f"{where}.{field}")
            normalized = [p.lower() for p in entry[field]] if field == "permissions" else entry[field]
            if len(set(normalized)) != len(normalized):
                raise ValueError(f"{where}.{field} contains duplicates")
        if "permissions" in entry:
            unknown = [p for p in entry["permissions"] if p.lower() not in pc.ALLOWED_PERMISSIONS]
            if unknown:
                raise ValueError(f"{where}.permissions has unknown entries: {unknown}")

        meta = adapters.get(pid)
        if meta is None:
            raise ValueError(
                f"{where}: no adapters/*/plugin.json or plugins/*/plugin.json declares id {pid!r} "
                f"(run scripts/build-index.py to regenerate)"
            )
        for field, meta_value in (
            ("name", meta["name"]),
            ("description", meta["description"]),
            ("version", meta["version"]),
            ("kind", meta["kind"]),
            ("license", meta["license"]),
            ("permissions", meta["permissions"]),
            ("tags", meta["tags"]),
        ):
            if entry[field] != meta_value:
                raise ValueError(
                    f"{where}.{field} is {entry[field]!r} but plugin.json says "
                    f"{meta_value!r} (regenerate index.json)"
                )
        if meta["homepage_explicit"] and entry["homepage"] != meta["homepage"]:
            raise ValueError(
                f"{where}.homepage is {entry['homepage']!r} but plugin.json says "
                f"{meta['homepage']!r} (regenerate index.json)"
            )
        if "author" in entry and meta["author"] and entry["author"] != meta["author"]:
            raise ValueError(f"{where}.author does not match plugin.json")
        if "repo" in entry and meta["repo"] and entry["repo"] != meta["repo"]:
            raise ValueError(f"{where}.repo does not match plugin.json")
        if "events" in entry and entry["events"] != meta["events"]:
            raise ValueError(f"{where}.events does not match plugin.json")

        platforms = entry.get("platforms")
        if not isinstance(platforms, dict):
            raise ValueError(f"{where}.platforms must be an object")
        if not platforms:
            warnings.append(f"{where}: has no platforms (entry is not downloadable yet)")
        for platform, info in platforms.items():
            pwhere = f"{where}.platforms[{platform!r}]"
            if platform not in pc.PLATFORMS:
                raise ValueError(
                    f"{pwhere}: unsupported platform (allowed: {', '.join(pc.PLATFORM_ORDER)})"
                )
            if not isinstance(info, dict):
                raise ValueError(f"{pwhere} must be an object with url/sha256/size")
            url = _require_str(info.get("url"), f"{pwhere}.url")
            if not (url.startswith("https://") or url.startswith("http://")):
                raise ValueError(f"{pwhere}.url must be an http(s) URL")
            digest = info.get("sha256")
            if not isinstance(digest, str) or not pc.SHA256_RE.match(digest):
                raise ValueError(f"{pwhere}.sha256 must be 64 lowercase hex characters")
            size = info.get("size")
            if isinstance(size, bool) or not isinstance(size, int) or size <= 0:
                raise ValueError(f"{pwhere}.size must be a positive integer")
            local = pc.artifact_path(args.dist_dir, pid, platform)
            if local is not None:
                actual_digest, actual_size = pc.file_digest(local)
                if actual_digest != digest or actual_size != size:
                    raise ValueError(
                        f"{pwhere}: index says sha256={digest} size={size}, but local "
                        f"{local} is sha256={actual_digest} size={actual_size}"
                    )
        # Warn about built artifacts that the index does not list.
        for platform in pc.PLATFORM_ORDER:
            local = pc.artifact_path(args.dist_dir, pid, platform)
            if local is not None and platform not in platforms:
                warnings.append(f"{where}: built artifact {local} is not listed in index.json")

    for pid in sorted(set(adapters) - seen_ids):
        warnings.append(f"{path}: adapter {pid!r} is not listed in index.json (not built yet?)")

    return warnings


def write_output(index: dict, args) -> None:
    text = json.dumps(index, ensure_ascii=False, indent=2) + "\n"
    if args.stdout:
        sys.stdout.write(text)
        return
    output = Path(args.output)
    output.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp_name = tempfile.mkstemp(prefix=".index-", suffix=".tmp", dir=str(output.parent))
    try:
        with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as fh:
            fh.write(text)
        os.replace(tmp_name, output)
    except BaseException:
        try:
            os.unlink(tmp_name)
        except OSError:
            pass
        raise
    print(f"wrote {output} ({len(index['plugins'])} plugin(s))", file=sys.stderr)


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--adapters-dir", default="adapters", help="directory containing adapter folders (default: adapters)")
    parser.add_argument("--plugins-dir", default="plugins", help="directory containing external plugin folders (default: plugins)")
    parser.add_argument("--dist-dir", default="dist", help="build output root (default: dist)")
    parser.add_argument("--output", default="index.json", help="index file to write/check (default: index.json)")
    parser.add_argument("--repository", default=pc.DEFAULT_REPOSITORY, help="repository URL recorded in the index")
    parser.add_argument("--base-url", default=DEFAULT_BASE_URL, help="download URL template or base directory")
    parser.add_argument("--generated-at", default=None, help="override generated_at (RFC3339 UTC, for reproducible builds)")
    parser.add_argument("--include-unbuilt", action="store_true", help="list adapters without any built artifact (empty platforms)")
    parser.add_argument("--require-any", action="store_true", help="fail when the generated index has no plugins (release builds)")
    parser.add_argument("--release-dir", default=None, help="also copy flat release assets (<id>-<platform>.<ext>) here")
    parser.add_argument("--check", action="store_true", help="validate --output against schema/plugin.json/dist instead of writing")
    parser.add_argument("--stdout", action="store_true", help="print generated index to stdout instead of writing --output")
    args = parser.parse_args()

    try:
        if args.check:
            warnings = validate_index(args)
            for warning in warnings:
                print(f"warning: {warning}", file=sys.stderr)
            print(f"{args.output}: OK ({len(json.loads(Path(args.output).read_text(encoding='utf-8-sig'))['plugins'])} plugin(s))")
            return 0
        index = build_index(args)
        write_output(index, args)
        return 0
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
