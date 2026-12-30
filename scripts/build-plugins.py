#!/usr/bin/env python3
"""Build external plugin c-shared libraries under plugins/ for one platform.

Same layout as adapters:
  plugins/<dir>/plugin.json + go.mod -> dist/<id>/<platform>/<id>.<ext>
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
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--platform", required=True, choices=pc.PLATFORM_ORDER)
    ap.add_argument("--plugins-dir", default="plugins")
    ap.add_argument("--out-dir", default="dist")
    ap.add_argument("--release-dir", default=None)
    ap.add_argument("--only", default="")
    ap.add_argument("--require-any", action="store_true")
    args = ap.parse_args()

    platform = args.platform
    spec = pc.PLATFORMS[platform]
    only = {x.strip() for x in args.only.split(",") if x.strip()}
    plugin_dirs = pc.iter_plugin_dirs(args.plugins_dir)
    buildable = []
    for d in plugin_dirs:
        meta = pc.load_metadata(d)
        if only and meta["id"] not in only:
            continue
        if not (d / "go.mod").is_file():
            print(f"warning: skipping {meta['id']}: {d} has no go.mod", file=sys.stderr)
            continue
        buildable.append((d, meta))
    if not buildable:
        if args.require_any:
            print(f"error: no buildable plugins found for {platform}", file=sys.stderr)
            return 1
        print(f"note: no buildable plugins found for {platform}", file=sys.stderr)
        return 0

    failed = []
    for adapter_dir, meta in buildable:
        pid = meta["id"]
        out_file = Path(args.out_dir) / pid / platform / f"{pid}.{spec['ext']}"
        out_file.parent.mkdir(parents=True, exist_ok=True)
        if out_file.exists():
            out_file.unlink()
        env = os.environ.copy()
        env["GOOS"] = spec["goos"]
        env["GOARCH"] = spec["goarch"]
        env["CGO_ENABLED"] = "1"
        if spec["goos"] == "darwin" and not env.get("CC"):
            env["CC"] = "clang"
        cmd = ["go", "build", "-buildmode=c-shared", "-trimpath", "-ldflags", "-s -w",
               "-o", str(out_file.resolve()), meta["build_package"]]
        print(f"[{platform}] {pid}: {' '.join(cmd)}", file=sys.stderr, flush=True)
        res = subprocess.run(cmd, cwd=str(adapter_dir), env=env)
        if res.returncode != 0 or not out_file.is_file() or out_file.stat().st_size == 0:
            failed.append(pid)
            continue
        if args.release_dir:
            rd = Path(args.release_dir)
            rd.mkdir(parents=True, exist_ok=True)
            shutil.copy2(out_file, rd / pc.release_asset_name(pid, platform))
    if failed:
        print(f"error: build failed for {platform}: {', '.join(failed)}", file=sys.stderr)
        return 1
    print(f"built {len(buildable)} plugin(s) for {platform}: {', '.join(m['id'] for _, m in buildable)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
