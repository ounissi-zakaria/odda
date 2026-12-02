"""Runs the Python rule corpus (rule.py slots) as the oracle over a real data dir.

Env:
  ODDA_RULES_CORPUS    rules dir holding <slot>/rule.py (+ datasets)
  ODDA_FLOWS_CORPUS    a real odda data dir (.odda); its flows are read, never written
  ODDA_RULES_GOLDEN    where the findings.jsonl golden is written (the exact
                       flow records scanned are pinned beside it as
                       <golden>.flows.jsonl for the Go gate to observe)
  ODDA_PARITY_SYNTHETIC  optional: a corpus.json (oracle.py's format) whose flows are
                       appended after the real ones — one crafted flow per rule that
                       never fires on real traffic

The scanner runs against a temp data dir whose `flows/` mirrors the real one through
per-flow-directory symlinks and a plain copy of `flows.jsonl`, so findings, memo and
the synthetic flows land in the temp dir, never in the real `.odda`.

Run from the repo root: uv run python internal/rules/testdata/parity/oracle_real.py
Deleted at cutover together with src/odda/.
"""

from __future__ import annotations

import asyncio
import collections
import json
import os
import shutil
import sys
import tempfile
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parents[3]
sys.path.insert(0, str(REPO))

from odda.scanner.engine import Scanner  # noqa: E402
from odda.scanner.userrules import load_slot_source  # noqa: E402

if HERE not in sys.path:
    sys.path.insert(0, str(HERE))
from oracle import materialise  # noqa: E402


async def drain(scanner: Scanner, records: list[dict], findings: Path) -> None:
    """Observe every record in order, then wait for the findings file to go quiet."""
    run = asyncio.create_task(scanner.run())
    try:
        for record in records:
            scanner.observe(record)
        last_size, stable_since = -1, time.monotonic()
        while True:
            size = findings.stat().st_size if findings.is_file() else 0
            if size != last_size:
                last_size, stable_since = size, time.monotonic()
            quiet = not findings.is_file() or time.monotonic() - stable_since >= 20.0
            if scanner._queue.empty() and quiet:  # noqa: SLF001
                break
            await asyncio.sleep(0.5)
    finally:
        run.cancel()
        await asyncio.gather(run, return_exceptions=True)


def stage_flows(tmp: Path, real_flows: Path, corpus: dict | None) -> list[dict]:
    """A temp data dir mirroring the real flows without exposing anything of
    the real dir to writes: every per-flow directory is a symlink (read-only
    use — the scanner never writes into a flow dir), but `flows.jsonl` is a
    plain COPY, so appending the synthetic corpus can only touch the copy.
    Returns the records in scan order."""
    index = real_flows / "flows.jsonl"
    lines = [line for line in index.read_text(encoding="utf-8", errors="replace").splitlines() if line.strip()]
    records = [json.loads(line) for line in lines]
    flows = tmp / ".odda" / "flows"
    flows.mkdir(parents=True)
    for entry in real_flows.iterdir():
        if entry.name != "flows.jsonl":
            (flows / entry.name).symlink_to(entry, target_is_directory=entry.is_dir())
    if corpus is not None:
        records += materialise(tmp / ".odda", corpus)
    (flows / "flows.jsonl").write_text("".join(json.dumps(r) + "\n" for r in records), encoding="utf-8")
    assert not (flows / "flows.jsonl").is_symlink()
    return records


def main() -> int:
    rules_dir = Path(os.environ["ODDA_RULES_CORPUS"]).expanduser()
    data_dir = Path(os.environ["ODDA_FLOWS_CORPUS"]).expanduser()
    golden = Path(os.environ["ODDA_RULES_GOLDEN"]).expanduser()
    synthetic = os.environ.get("ODDA_PARITY_SYNTHETIC")
    corpus = json.loads(Path(synthetic).read_text(encoding="utf-8")) if synthetic else None

    tmp = Path(tempfile.mkdtemp(prefix="odda-parity-real-"))
    try:
        records = stage_flows(tmp, data_dir / "flows", corpus)
        scanner = Scanner(tmp / ".odda")
        slots = sorted(p.parent.name for p in rules_dir.glob("*/rule.py"))
        for name in slots:
            path = rules_dir / name / "rule.py"
            scanner.register_rules(load_slot_source(name, path.read_text(encoding="utf-8"), str(path)))
        print(f"{len(slots)} slots, {len(records)} flows", flush=True)
        findings = tmp / ".odda" / "scanner" / "findings.jsonl"
        # The real index can grow while the scanner runs; pin what was scanned
        # beside the golden so the Go gate observes the same records.
        golden.with_name(golden.name + ".flows.jsonl").write_text(
            "".join(json.dumps(r) + "\n" for r in records), encoding="utf-8"
        )
        asyncio.run(drain(scanner, records, findings))
        shutil.copyfile(findings, golden) if findings.is_file() else golden.write_text("")
        lines = golden.read_text(encoding="utf-8").splitlines()
        counts = collections.Counter(json.loads(line)["rule_id"] for line in lines)
        print(f"{len(lines)} findings from {len(records)} flows -> {golden}")
        cold = sorted(r.id for r in scanner._epoch.rules if counts[r.id] == 0)
        print(f"rules with no finding on this corpus ({len(cold)}): " + ", ".join(sorted(cold)))
        return 0
    finally:
        shutil.rmtree(tmp, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
