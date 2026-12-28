#!/usr/bin/env python3
"""Build external adapter c-shared libraries for one platform.

Convention (see docs/plugin-development.md):
  - adapters/<dir>/plugin.json  metadata (id, version, ...)
  - adapters/<dir>/go.mod        independent Go module, package main at the
                                 module root (or "build_package" in plugin.json)
  - output: dist/<id>/<platform>/<id>.<ext>   (dll on Windows, so on Linux,
                                              dylib on macOS)

Directories starting with "_" or "." are skipped by default; pass
--include-template to smoke-test adapters/_template.

The caller selects the platform and provides the C toolchain:
  GOOS/GOARCH/CGO_ENABLED=1 are set here; set CC for cross compilation
  (e.g. CC=aarch64-linux-gnu-gcc for linux-arm64 on Linux).
"""

from __future__ import annotations

import argparse
import os
import shutil
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import plugin_common as pc  # noqa: E402


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--platform", required=True, choices=pc.PLATFORM_ORDER)
    parser.add_argument("--adapters-dir", default="adapters")
    parser.add_argument("--out-dir", default="dist")
    parser.add_argument("--release-dir", default=None, help="also copy flat release assets (<id>-<platform>.<ext>) here")
    parser.add_argument("--only", default="", help="comma-separated plugin ids to build (default: all)")
    parser.add_argument("--include-template", action="store_true", help="include adapters/_template (smoke test)")
    parser.add_argument("--require-any", action="store_true", help="fail when no buildable adapter is found")
    args = parser.parse_args()

    platform = args.platform
    spec = pc.PLATFORMS[platform]
    only = {item.strip() for item in args.only.split(",") if item.strip()}
    built = []

    try:
        adapter_dirs = pc.iter_adapter_dirs(args.adapters_dir, include_template=args.include_template)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1

    for adapter_dir in adapter_dirs:
        try:
            meta = pc.load_metadata(adapter_dir)
        except ValueError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 1
        pid = meta["id"]
        if only and pid not in only:
            continue
        if not (adapter_dir / "go.mod").is_file():
            print(
                f"warning: skipping {pid}: {adapter_dir} has no go.mod "
                f"(only Go c-shared adapters are built by this script)",
                file=sys.stderr,
            )
            continue

        out_file = Path(args.out_dir) / pid / platform / f"{pid}.{spec['ext']}"
        out_file.parent.mkdir(parents=True, exist_ok=True)
        if out_file.exists():
            out_file.unlink()

        env = os.environ.copy()
        env["GOOS"] = spec["goos"]
        env["GOARCH"] = spec["goarch"]
        env["CGO_ENABLED"] = "1"

        cmd = [
            "go", "build", "-buildmode=c-shared", "-trimpath", "-ldflags", "-s -w",
            "-o", str(out_file.resolve()), meta["build_package"],
        ]
        print(f"[{platform}] {pid}: {' '.join(cmd)}", file=sys.stderr)
        result = subprocess.run(cmd, cwd=str(adapter_dir), env=env)
        if result.returncode != 0:
            print(f"error: go build failed for {pid} ({adapter_dir})", file=sys.stderr)
            return 1
        if not out_file.is_file() or out_file.stat().st_size == 0:
            print(f"error: build produced no library for {pid} at {out_file}", file=sys.stderr)
            return 1

        built.append(pid)
        if args.release_dir:
            release_dir = Path(args.release_dir)
            release_dir.mkdir(parents=True, exist_ok=True)
            shutil.copy2(out_file, release_dir / pc.release_asset_name(pid, platform))

    if not built:
        if args.require_any:
            print(f"error: no buildable adapters found for {platform}", file=sys.stderr)
            return 1
        print(f"note: no buildable adapters found for {platform}; nothing to build", file=sys.stderr)
    else:
        print(f"built {len(built)} adapter(s) for {platform}: {', '.join(built)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
