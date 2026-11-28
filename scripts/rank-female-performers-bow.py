#!/usr/bin/env python3
"""Rank female performers on StashDB + fansdb.cc by Black-on-White scene share and volume.

Score = Wilson 95% lower bound(tagged / total) * ln(1 + total).
API keys are read from the environment or the active Hermes profile .env at runtime;
no key is ever written to this repo. Regenerates data/female-performers-bow-ranked.csv.
"""

from __future__ import annotations

import argparse
import csv
import json
import math
import os
import re
import subprocess
import sys
import tempfile
import time
import unicodedata
from pathlib import Path

Z = 1.959963984540054
TAG_CATEGORY = "Race"
TAG_NAME = "Black on White"
PAGE_SIZE = 1000

INSTANCES = [
    {"name": "stashdb", "url": "https://stashdb.org/graphql", "env": "STASHDB_API_KEY"},
    {"name": "fansdb", "url": "https://fansdb.cc/graphql", "env": "FANSDB_API_KEY"},
]

Q_PERF = """query($in:PerformerQueryInput!){ queryPerformers(input:$in){ count performers{ id name scene_count gender deleted } } }"""
Q_SCENES = """query($in:SceneQueryInput!){ queryScenes(input:$in){ count scenes{ id title performers{ performer{ id name } } tags{ id name } } } }"""
Q_CATS = """{ queryTagCategories { tag_categories { id name } } }"""
Q_TAGS = """query($in:TagQueryInput!){ queryTags(input:$in){ count tags{ id name category{ name } } } }"""

COLS = [
    "rank", "name", "score", "total_scenes", "bow_scenes", "bow_pct", "wilson_lb",
    "sources", "stashdb_scenes", "fansdb_scenes", "stashdb_bow", "fansdb_bow",
]


def load_keys(env_files: list[Path]) -> dict[str, str]:
    keys: dict[str, str] = {}
    wanted = {i["env"] for i in INSTANCES}
    for name in wanted:
        val = os.environ.get(name, "").strip()
        if val:
            keys[name] = val
    for path in env_files:
        if not path.is_file():
            continue
        for line in path.read_text(encoding="utf-8").splitlines():
            if "=" not in line:
                continue
            k, v = line.split("=", 1)
            k = k.strip()
            if k.startswith("export "):
                k = k[len("export "):].strip()
            v = v.strip().strip('"').strip("'")
            if k in wanted and k not in keys and v:
                keys[k] = v
    return keys


def gql(url: str, key: str, query: str, variables: dict | None = None) -> dict:
    payload: dict[str, object] = {"query": query}
    if variables:
        payload["variables"] = variables
    proc = subprocess.run(
        ["curl", "-sS", "--max-time", "90", "-X", "POST", url,
         "-H", "Content-Type: application/json", "-H", f"ApiKey: {key}",
         "--data-binary", "@-"],
        input=json.dumps(payload), capture_output=True, text=True,
    )
    if proc.returncode != 0:
        raise RuntimeError(f"curl failed: {proc.stderr.strip()[:200]}")
    body = json.loads(proc.stdout)
    if body.get("errors"):
        raise RuntimeError("GraphQL error: " + json.dumps(body["errors"])[:500])
    return body["data"]


def resolve_tag(url: str, key: str) -> str:
    """Find the Black on White tag inside the Race category, by UUID."""
    cats = gql(url, key, Q_CATS)["queryTagCategories"]["tag_categories"]
    cat = next((c for c in cats if c["name"] == TAG_CATEGORY), None)
    if cat:
        tags = gql(url, key, Q_TAGS, {"in": {"category_id": cat["id"], "per_page": 200}})["queryTags"]["tags"]
        hit = next((t for t in tags if t["name"] == TAG_NAME), None)
        if hit:
            return hit["id"]
    tags = gql(url, key, Q_TAGS, {"in": {"name": TAG_NAME, "per_page": 50}})["queryTags"]["tags"]
    hit = next((t for t in tags if t["name"] == TAG_NAME
                and (t.get("category") or {}).get("name") == TAG_CATEGORY), None)
    if not hit:
        raise RuntimeError(f"tag {TAG_NAME!r} not found in category {TAG_CATEGORY!r} on {url}")
    return hit["id"]


def collect(url: str, key: str, query: str, base: dict, outfile: Path,
            result_key: str, item_key: str, label: str, max_pages: int | None) -> int:
    """Page a query, appending each page to JSONL. Progress is tracked in a .page sidecar."""
    mark = outfile.with_suffix(outfile.suffix + ".page")
    done = int(mark.read_text().strip()) if mark.is_file() else 0
    page = done + 1
    t0 = time.time()
    while True:
        inp = dict(base)
        inp["page"] = page
        inp["per_page"] = PAGE_SIZE
        result = gql(url, key, query, {"in": inp})[result_key]
        items = result[item_key]
        if not items:
            break
        with outfile.open("a", encoding="utf-8") as fh:
            for item in items:
                fh.write(json.dumps(item, ensure_ascii=False) + "\n")
        done += 1
        mark.write_text(str(done))
        if done <= 2 or done % 10 == 0:
            print(f"  {label}: page {page}, {done * PAGE_SIZE} rows, {time.time() - t0:.1f}s")
        if page * PAGE_SIZE >= result["count"]:
            break
        page += 1
        if max_pages and page > max_pages:
            break
    return done


def norm(name: str) -> str:
    text = unicodedata.normalize("NFKD", name or "")
    text = "".join(c for c in text if not unicodedata.combining(c))
    return re.sub(r"\s+", " ", text).strip().casefold()


def wilson_lb(k: int, n: int) -> float:
    if n <= 0:
        return 0.0
    p = k / n
    z2 = Z * Z
    lb = (p + z2 / (2 * n) - Z * math.sqrt((p * (1 - p) + z2 / (4 * n)) / n)) / (1 + z2 / n)
    return max(0.0, lb)


def load_jsonl(path: Path) -> list[dict]:
    with path.open(encoding="utf-8") as fh:
        return [json.loads(line) for line in fh if line.strip()]


def build_rows(cache: Path) -> list[dict]:
    merged: dict[str, dict] = {}
    for inst in INSTANCES:
        name = inst["name"]
        performers = load_jsonl(cache / f"{name}_performers.jsonl")
        scenes = load_jsonl(cache / f"{name}_bow_scenes.jsonl")
        tag_id = (cache / f"{name}_tag.txt").read_text().strip()
        info = {p["id"]: p for p in performers if not p.get("deleted")}
        bow: dict[str, int] = {}
        for scene in scenes:
            if tag_id not in {t["id"] for t in (scene.get("tags") or [])}:
                continue
            for appearance in scene.get("performers") or []:
                pid = (appearance.get("performer") or {}).get("id")
                if not isinstance(pid, str) or pid not in info:
                    continue
                bow[pid] = bow.get(pid, 0) + 1
        for pid, performer in info.items():
            n = performer.get("scene_count") or 0
            if n <= 0:
                continue
            key = norm(str(performer.get("name") or ""))
            rec = merged.setdefault(key, {
                "name": performer.get("name"), "n": 0, "k": 0, "src": set(),
                "src_n": {i["name"]: 0 for i in INSTANCES},
                "src_k": {i["name"]: 0 for i in INSTANCES},
                "best_n": -1,
            })
            k = bow.get(pid, 0)
            rec["n"] += n
            rec["k"] += k
            rec["src"].add(name)
            rec["src_n"][name] += n
            rec["src_k"][name] += k
            if n > rec["best_n"]:
                rec["best_n"] = n
                rec["name"] = performer.get("name")

    rows = []
    for rec in merged.values():
        n, k = rec["n"], rec["k"]
        lb = wilson_lb(k, n)
        rows.append({
            "rank": 0,
            "name": rec["name"],
            "score": round(lb * math.log1p(n), 6),
            "total_scenes": n,
            "bow_scenes": k,
            "bow_pct": round(100.0 * k / n, 2),
            "wilson_lb": round(lb, 6),
            "sources": "+".join(sorted(rec["src"])),
            "stashdb_scenes": rec["src_n"]["stashdb"],
            "fansdb_scenes": rec["src_n"]["fansdb"],
            "stashdb_bow": rec["src_k"]["stashdb"],
            "fansdb_bow": rec["src_k"]["fansdb"],
        })
    rows.sort(key=lambda r: (-r["score"], -r["total_scenes"], r["name"]))
    for rank, row in enumerate(rows, 1):
        row["rank"] = rank
    return rows


def main() -> int:
    repo = Path(__file__).resolve().parents[1]
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--out", type=Path, default=repo / "data" / "female-performers-bow-ranked.csv")
    ap.add_argument("--cache-dir", type=Path,
                    default=Path(tempfile.gettempdir()) / "stashdb-rank-cache")
    ap.add_argument("--env-file", action="append", type=Path, default=[],
                    help="extra .env file to read keys from (repeatable)")
    ap.add_argument("--max-pages", type=int, default=None,
                    help="cap pages per collection (smoke test)")
    args = ap.parse_args()

    env_files = args.env_file or [
        Path.home() / ".hermes" / "profiles" / "coding" / ".env",
        Path.home() / ".hermes" / ".env",
    ]
    keys = load_keys(env_files)
    missing = [i["env"] for i in INSTANCES if i["env"] not in keys]
    if missing:
        print("missing API key(s): " + ", ".join(missing), file=sys.stderr)
        return 2
    args.cache_dir.mkdir(parents=True, exist_ok=True)

    for inst in INSTANCES:
        name, url, key = inst["name"], inst["url"], keys[inst["env"]]
        print(f"[{name}]")
        tag_file = args.cache_dir / f"{name}_tag.txt"
        if not tag_file.is_file():
            tag_file.write_text(resolve_tag(url, key))
        print(f"  tag {TAG_NAME}: {tag_file.read_text().strip()}")
        count = gql(url, key, Q_PERF, {"in": {"gender": "FEMALE", "per_page": 1}})["queryPerformers"]["count"]
        print(f"  female performers: {count}")
        collect(url, key, Q_PERF, {"gender": "FEMALE", "sort": "SCENE_COUNT", "direction": "DESC"},
                args.cache_dir / f"{name}_performers.jsonl", "queryPerformers", "performers",
                "performers", args.max_pages)
        tag_id = tag_file.read_text().strip()
        count = gql(url, key, Q_SCENES,
                    {"in": {"tags": {"value": [tag_id], "modifier": "INCLUDES_ALL"}, "per_page": 1}}
                    )["queryScenes"]["count"]
        print(f"  {TAG_NAME} scenes: {count}")
        collect(url, key, Q_SCENES, {"tags": {"value": [tag_id], "modifier": "INCLUDES_ALL"}},
                args.cache_dir / f"{name}_bow_scenes.jsonl", "queryScenes", "scenes",
                "tagged scenes", args.max_pages)

    rows = build_rows(args.cache_dir)
    args.out.parent.mkdir(parents=True, exist_ok=True)
    with args.out.open("w", newline="", encoding="utf-8") as fh:
        writer = csv.DictWriter(fh, fieldnames=COLS)
        writer.writeheader()
        writer.writerows(rows)

    scores = [r["score"] for r in rows]
    assert all(scores[i] >= scores[i + 1] for i in range(len(scores) - 1)), "scores not sorted"
    assert all(s >= 0 for s in scores), "negative score"
    print(f"wrote {args.out} ({len(rows)} rows)")
    for row in rows[:10]:
        print(f'  {row["rank"]:>4}  {row["name"][:28]:28} score={row["score"]:.6f}  '
              f'{row["bow_scenes"]}/{row["total_scenes"]} ({row["bow_pct"]:.2f}%)  {row["sources"]}')
    one = wilson_lb(1, 1) * math.log1p(1)
    hundred = wilson_lb(80, 100) * math.log1p(100)
    print(f"ordering check: 100%/1 scene={one:.4f} < 80%/100 scenes={hundred:.4f}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
