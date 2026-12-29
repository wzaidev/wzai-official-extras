#!/usr/bin/env python3
"""Build all official adapters into one shared library (bundle plugin).

Each adapter under adapters/*/ stays an independent, testable Go module, but
release artifacts ship a single c-shared library per platform that contains
all adapters and shares one Go runtime. At runtime the library registers one
logical adapter per plugin via the core bundle ABI (kind="bundle" plus
bundle.dispatch), so users still configure/approve each adapter separately.

Usage:
  python scripts/build-bundle.py --platform windows-amd64 --out-dir dist
  python scripts/build-bundle.py --platform linux-amd64 --out-dir dist \
      --release-dir release-assets
"""
from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import plugin_common as pc  # noqa: E402

PKG_RE = re.compile(r"(?m)^package\s+main\b")
REQUIRE_RE = re.compile(r"^\s*require\s+(\S+)\s+(\S+)\s*$")


def discover_adapters(adapters_dir: Path):
    out = []
    for d in pc.iter_adapter_dirs(adapters_dir):
        if not (d / "go.mod").is_file():
            continue
        meta = pc.load_metadata(d)
        if meta.get("kind") not in ("", "adapter"):
            continue
        out.append((d, meta))
    return out


def generate_module(root: Path, bundle_id: str, adapters, version: str):
    """Create a temporary Go module combining all adapter sources."""
    root.mkdir(parents=True, exist_ok=True)
    requires: dict[str, str] = {}
    sum_lines: set[str] = set()

    for idx, (d, meta) in enumerate(adapters):
        pkg = f"adapter_{idx:02d}"
        dst = root / "adapters" / pkg
        dst.mkdir(parents=True, exist_ok=True)
        for src in sorted(d.glob("*.go")):
            name = src.name
            if name.endswith("_test.go") or name in ("cgo_main.go", "nocgo_main.go"):
                continue
            text = src.read_text(encoding="utf-8")
            if not PKG_RE.search(text):
                raise ValueError(f"{src}: expected package main")
            text = PKG_RE.sub(f"package {pkg}", text, count=1)
            (dst / name).write_text(text, encoding="utf-8")
        bridge = dst / "bundle_bridge.go"
        bridge.write_text(
            f"package {pkg}\n\n"
            "// BundleHandleCall exposes this adapter's ABI handler to the bundle dispatcher.\n"
            "func BundleHandleCall(method, payload string) string { return handleCall(method, payload) }\n",
            encoding="utf-8",
        )
        for line in (d / "go.mod").read_text(encoding="utf-8").splitlines():
            # single-line require directives (all official adapters use this form)
            m = REQUIRE_RE.match(line)
            if m:
                requires[m.group(1)] = m.group(2)
            elif line.strip().startswith("require (") or (
                line.strip().startswith("require") and " " not in line.strip()[8:]
            ):
                # Handle simple require blocks by scanning subsequent indented lines.
                pass
        gomod_text = (d / "go.mod").read_text(encoding="utf-8")
        in_block = False
        for line in gomod_text.splitlines():
            s = line.strip()
            if s.startswith("require ("):
                in_block = True
                continue
            if in_block:
                if s == ")":
                    in_block = False
                    continue
                parts = s.split()
                if len(parts) >= 2:
                    requires[parts[0]] = parts[1]
        gosum = d / "go.sum"
        if gosum.is_file():
            for line in gosum.read_text(encoding="utf-8").splitlines():
                if line.strip():
                    sum_lines.add(line.strip())

    req_lines = "\n".join(f"\t{mod} {ver}" for mod, ver in sorted(requires.items()))
    gomod = f"module github.com/wzaidev/wzai-official-extras/bundle\n\ngo 1.26.0\n\nrequire (\n{req_lines}\n)\n"
    (root / "go.mod").write_text(gomod, encoding="utf-8")
    if sum_lines:
        (root / "go.sum").write_text("\n".join(sorted(sum_lines)) + "\n", encoding="utf-8")

    # Root bundle dispatcher and C ABI exports.
    imports = "\n".join(
        f'\tadapter_{idx:02d} "github.com/wzaidev/wzai-official-extras/bundle/adapters/adapter_{idx:02d}"'
        for idx in range(len(adapters))
    )
    entries = ", ".join(f'"{meta["id"]}": adapter_{idx:02d}.BundleHandleCall' for idx, (_, meta) in enumerate(adapters))
    main_go = f'''package main

import (
	"encoding/json"
	"fmt"
	"sort"
{imports}
)

const (
	bundleName    = {json.dumps(bundle_id)}
	bundleVersion = {json.dumps(version)}
)

var adapters = map[string]func(method, payload string) string{{{entries}}}

func handleCall(method, payload string) string {{
	switch method {{
	case "plugin.register":
		return registerResponse()
	case "bundle.dispatch":
		var req struct {{
			Adapter string `json:"adapter"`
			Method  string `json:"method"`
			Payload string `json:"payload"`
		}}
		if err := json.Unmarshal([]byte(payload), &req); err != nil {{
			return errorJSON(fmt.Errorf("bundle.dispatch: invalid payload: %w", err))
		}}
		fn, ok := adapters[req.Adapter]
		if !ok {{
			return errorJSON(fmt.Errorf("bundle.dispatch: unknown adapter %q", req.Adapter))
		}}
		return fn(req.Method, req.Payload)
	case "plugin.setup":
		return `{{"ok":true}}`
	case "plugin.shutdown":
		ids := make([]string, 0, len(adapters))
		for id := range adapters {{
			ids = append(ids, id)
		}}
		sort.Strings(ids)
		for _, id := range ids {{
			_ = adapters[id]("plugin.shutdown", "")
		}}
		return `{{"ok":true}}`
	default:
		return errorJSON(fmt.Errorf("unknown bundle method: %s", method))
	}}
}}

func registerResponse() string {{
	ids := make([]string, 0, len(adapters))
	for id := range adapters {{
		ids = append(ids, id)
	}}
	sort.Strings(ids)
	items := make([]json.RawMessage, 0, len(ids))
	for _, id := range ids {{
		raw := adapters[id]("plugin.register", "")
		if !json.Valid([]byte(raw)) {{
			raw = errorJSON(fmt.Errorf("adapter %s register returned invalid JSON", id))
		}}
		items = append(items, json.RawMessage(raw))
	}}
	out, _ := json.Marshal(map[string]any{{
		"name":        bundleName,
		"kind":        "bundle",
		"version":     bundleVersion,
		"description": "Official wzai external adapters bundle (all adapters in one shared library)",
		"adapters":    items,
	}})
	return string(out)
}}

func errorJSON(err error) string {{
	raw, _ := json.Marshal(map[string]any{{"error": err.Error()}})
	return string(raw)
}}
'''
    (root / "main.go").write_text(main_go, encoding="utf-8")
    (root / "cgo_main.go").write_text(
        '''//go:build cgo

package main

/*
#include <stdlib.h>
#include <stdint.h>

typedef struct {
	uint64_t abi;
	uintptr_t callFn;
	uint64_t slot;
} host_api_t;

typedef struct {
	uint64_t abi;
	uintptr_t callFn;
	uintptr_t shutFn;
} plugin_api_t;
*/
import "C"

const pluginABIVersion = 1

var gHost *C.host_api_t

//export wzai_plugin_init
func wzai_plugin_init(host *C.host_api_t, out **C.plugin_api_t) C.int {
	gHost = host
	api := (*C.plugin_api_t)(C.calloc(1, C.size_t(C.sizeof_plugin_api_t)))
	if api == nil {
		return 1
	}
	api.abi = pluginABIVersion
	*out = api
	return 0
}

//export plugin_call
func plugin_call(method, payload *C.char) *C.char {
	m := C.GoString(method)
	p := C.GoString(payload)
	res := handleCall(m, p)
	if res == "" {
		return nil
	}
	return C.CString(res)
}

//export plugin_shutdown
func plugin_shutdown() {
	handleCall("plugin.shutdown", "")
}

func main() {}
''',
        encoding="utf-8",
    )


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--platform", required=True, choices=pc.PLATFORM_ORDER)
    ap.add_argument("--adapters-dir", default="adapters")
    ap.add_argument("--out-dir", default="dist")
    ap.add_argument("--release-dir", default=None)
    ap.add_argument("--meta", default="adapters/bundle/plugin.json", help="bundle plugin.json metadata path")
    ap.add_argument("--require-any", action="store_true")
    ap.add_argument("--keep-source", default=None, help="copy generated module source to this directory for debugging")
    args = ap.parse_args()

    adapters_dir = Path(args.adapters_dir)
    raw_meta = json.loads(Path(args.meta).read_text(encoding="utf-8-sig"))
    bundle_id = str(raw_meta.get("id", "")).strip()
    version = str(raw_meta.get("version", "")).strip()
    if not bundle_id or not bundle_id[0].isalnum() or not re.match(r"^[a-z0-9][a-z0-9._-]*$", bundle_id):
        print(f"error: invalid bundle id {bundle_id!r} in {args.meta}", file=sys.stderr)
        return 1
    if not version:
        print(f"error: missing version in {args.meta}", file=sys.stderr)
        return 1

    adapters = discover_adapters(adapters_dir)
    if not adapters:
        print("error: no adapters found", file=sys.stderr)
        return 1

    spec = pc.PLATFORMS[args.platform]
    out_file = Path(args.out_dir) / bundle_id / args.platform / f"{bundle_id}.{spec['ext']}"
    out_file.parent.mkdir(parents=True, exist_ok=True)
    if out_file.exists():
        out_file.unlink()

    tmp = Path(tempfile.mkdtemp(prefix="wzai-bundle-"))
    try:
        module_dir = tmp / "module"
        generate_module(module_dir, bundle_id, adapters, version)
        if args.keep_source:
            dst = Path(args.keep_source)
            if dst.exists():
                shutil.rmtree(dst)
            shutil.copytree(module_dir, dst)

        env = os.environ.copy()
        env["GOOS"] = spec["goos"]
        env["GOARCH"] = spec["goarch"]
        env["CGO_ENABLED"] = "1"
        if args.platform.startswith("darwin") and not env.get("CC"):
            env["CC"] = "clang"
        tidy = subprocess.run(["go", "mod", "tidy"], cwd=module_dir, env=env)
        if tidy.returncode != 0:
            print("error: go mod tidy failed for bundle", file=sys.stderr)
            return 1
        cmd = [
            "go", "build", "-buildmode=c-shared", "-trimpath", "-ldflags", "-s -w",
            "-o", str(out_file.resolve()), ".",
        ]
        print(f"[{args.platform}] {bundle_id}: {' '.join(cmd)}", file=sys.stderr)
        res = subprocess.run(cmd, cwd=module_dir, env=env)
        if res.returncode != 0 or not out_file.is_file() or out_file.stat().st_size == 0:
            print(f"error: bundle build failed for {args.platform}", file=sys.stderr)
            return 1
        print(f"built bundle {bundle_id} ({len(adapters)} adapters) -> {out_file} ({out_file.stat().st_size} bytes)", file=sys.stderr)
        if args.release_dir:
            rd = Path(args.release_dir)
            rd.mkdir(parents=True, exist_ok=True)
            asset = rd / pc.release_asset_name(bundle_id, args.platform)
            shutil.copy2(out_file, asset)
            print(f"release asset: {asset} <- {out_file}", file=sys.stderr)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
