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

On macOS, when CC is not already set, this script defaults to `CC=clang`;
Go itself derives the Mach-O target (`-arch x86_64` / `-arch arm64`) from
GOARCH for cgo compile and external link, so both darwin-arm64 and
darwin-amd64 can be cross-built with the universal macOS SDK. An explicit CC
from the environment is always honoured.

Use --jobs N (default: auto, up to 4) to build several adapter modules in
parallel. Each module keeps its own working directory and output path; Go's
module/build cache handles concurrent access safely.
"""

from __future__ import annotations

import argparse
import os
import shutil
import subprocess
import sys
from concurrent.futures import ThreadPoolExecutor, as_completed
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import plugin_common as pc  # noqa: E402

def default_cc(platform: str) -> str | None:
    spec = pc.PLATFORMS[platform]
    if spec["goos"] == "darwin":
        # Go's cgo and host linker add -arch from GOARCH on darwin; adding it
        # in CC too would duplicate the flag, so only name the compiler here.
        return "clang"
    return None


def build_one(
    adapter_dir: Path,
    meta: dict,
    platform: str,
    out_dir: Path,
    release_dir: Path | None,
) -> tuple[str, bool, str, str]:
    """Build one adapter library. Returns (plugin_id, ok, log, error)."""
    pid = meta["id"]
    spec = pc.PLATFORMS[platform]
    out_file = out_dir / pid / platform / f"{pid}.{spec['ext']}"
    out_file.parent.mkdir(parents=True, exist_ok=True)
    if out_file.exists():
        out_file.unlink()

    env = os.environ.copy()
    env["GOOS"] = spec["goos"]
    env["GOARCH"] = spec["goarch"]
    env["CGO_ENABLED"] = "1"
    if not env.get("CC"):
        cc = default_cc(platform)
        if cc:
            env["CC"] = cc

    cmd = [
        "go", "build", "-buildmode=c-shared", "-trimpath", "-ldflags", "-s -w",
        "-o", str(out_file.resolve()), meta["build_package"],
    ]
    cc = env.get("CC")
    cc_note = f" CC={cc}" if cc else ""
    log = f"[{platform}] {pid}:{cc_note} {' '.join(cmd)}"
    result = subprocess.run(
        cmd,
        cwd=str(adapter_dir),
        env=env,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
    output = (result.stdout or "") + (result.stderr or "")
    if result.returncode != 0:
        return pid, False, log, f"{output}error: go build failed for {pid} ({adapter_dir})"
    if not out_file.is_file() or out_file.stat().st_size == 0:
        return pid, False, log, f"{output}error: build produced no library for {pid} at {out_file}"

    if release_dir is not None:
        release_dir.mkdir(parents=True, exist_ok=True)
        shutil.copy2(out_file, release_dir / pc.release_asset_name(pid, platform))
    return pid, True, log, output


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--platform", required=True, choices=pc.PLATFORM_ORDER)
    parser.add_argument("--adapters-dir", default="adapters")
    parser.add_argument("--out-dir", default="dist")
    parser.add_argument("--release-dir", default=None, help="also copy flat release assets (<id>-<platform>.<ext>) here")
    parser.add_argument("--only", default="", help="comma-separated plugin ids to build (default: all)")
    parser.add_argument("--include-template", action="store_true", help="include adapters/_template (smoke test)")
    parser.add_argument("--require-any", action="store_true", help="fail when no buildable adapter is found")
    parser.add_argument("--jobs", type=int, default=0, help="parallel build jobs (default: 0 = auto, up to 4)")
    args = parser.parse_args()
    if args.jobs < 0:
        parser.error("--jobs must be >= 0")

    platform = args.platform
    only = {item.strip() for item in args.only.split(",") if item.strip()}
    out_dir = Path(args.out_dir)
    release_dir = Path(args.release_dir) if args.release_dir else None

    try:
        adapter_dirs = pc.iter_adapter_dirs(args.adapters_dir, include_template=args.include_template)
    except ValueError as exc:
        print(f"error: {exc}", file=sys.stderr)
        return 1

    tasks = []
    for adapter_dir in adapter_dirs:
        try:
            meta = pc.load_metadata(adapter_dir)
        except ValueError as exc:
            print(f"error: {exc}", file=sys.stderr)
            return 1
        pid = meta["id"]
        if only and pid not in only:
            continue
        if meta.get("kind") == "bundle":
            # Bundles are built from all adapter sources by scripts/build-bundle.py.
            continue
        if not (adapter_dir / "go.mod").is_file():
            print(
                f"warning: skipping {pid}: {adapter_dir} has no go.mod "
                f"(only Go c-shared adapters are built by this script)",
                file=sys.stderr,
            )
            continue
        tasks.append((adapter_dir, meta))

    if not tasks:
        if args.require_any:
            print(f"error: no buildable adapters found for {platform}", file=sys.stderr)
            return 1
        print(f"note: no buildable adapters found for {platform}; nothing to build", file=sys.stderr)
        return 0

    jobs = args.jobs if args.jobs > 0 else min(4, os.cpu_count() or 1)
    jobs = max(1, min(jobs, len(tasks)))
    results: dict[str, bool] = {}
    failed = False

    def finish(pid: str, ok: bool, log: str, output: str) -> None:
        nonlocal failed
        results[pid] = ok
        print(log, file=sys.stderr, flush=True)
        if output:
            sys.stderr.write(output if output.endswith("\n") else output + "\n")
            sys.stderr.flush()
        if not ok:
            failed = True

    if jobs == 1:
        for adapter_dir, meta in tasks:
            pid, ok, log, output = build_one(adapter_dir, meta, platform, out_dir, release_dir)
            finish(pid, ok, log, output)
    else:
        with ThreadPoolExecutor(max_workers=jobs) as pool:
            futures = {
                pool.submit(build_one, adapter_dir, meta, platform, out_dir, release_dir): meta["id"]
                for adapter_dir, meta in tasks
            }
            for future in as_completed(futures):
                pid, ok, log, output = future.result()
                finish(pid, ok, log, output)

    if failed:
        order = [meta["id"] for _, meta in tasks]
        failed_ids = [pid for pid in order if not results.get(pid, False)]
        print(f"error: build failed for {platform}: {', '.join(failed_ids)}", file=sys.stderr)
        return 1

    built = [meta["id"] for _, meta in tasks if results.get(meta["id"])]
    print(f"built {len(built)} adapter(s) for {platform}: {', '.join(built)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())