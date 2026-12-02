"""Regenerates findings.jsonl from the Python rule.py fixtures (the oracle).

Run from the repo root: uv run python internal/rules/testdata/parity/oracle.py
Deleted at cutover together with src/odda/.
"""

from __future__ import annotations

import asyncio
import hashlib
import json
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

FIXTURES = REPO / "tests" / "e2e" / "fixtures"
CONTENT_TYPES = {".html": "text/html", ".js": "text/javascript", ".txt": "text/plain", ".xml": "text/xml"}


def materialise(data_dir: Path, corpus: dict) -> list[dict]:
    records = []
    for spec in corpus["flows"]:
        flow_id = spec["id"]
        flow_dir = data_dir / "flows" / flow_id
        flow_dir.mkdir(parents=True)
        host, port = spec.get("host", corpus["host"]), int(spec.get("port", corpus["port"]))
        path = spec["path"]
        request = f"GET {path} HTTP/1.1\r\nHost: {host}\r\nAccept: */*\r\n"
        for line in spec.get("request_headers", []):
            request += line + "\r\n"
        (flow_dir / "request").write_bytes((request + "\r\n").encode())
        body_file = None
        if not spec.get("no_response"):
            name = spec.get("fixture", "response_body.txt")
            if "fixture" in spec:
                body = (FIXTURES / spec["fixture"]).read_bytes()
            elif "body_hex" in spec:
                body = bytes.fromhex(spec["body_hex"].replace(" ", ""))
            else:
                body = spec.get("body", "").encode()
            body = b"x" * int(spec.get("pad", 0)) + body
            suffix = Path(name).suffix
            content_type = spec.get("content_type") or CONTENT_TYPES.get(suffix, "application/octet-stream")
            (flow_dir / name).write_bytes(body)
            body_file = f"flows/{flow_id}/{name}"
            status = spec.get("status", 200)
            headers = f"HTTP/1.1 {status} X\r\nContent-Type: {content_type}\r\n"
            for line in spec.get("headers", []):
                headers += line + "\r\n"
            (flow_dir / "response_headers").write_bytes((headers + "\r\n").encode())
        status = spec.get("status", 200)
        records.append(
            {
                "id": flow_id,
                "method": "GET",
                "scheme": spec.get("scheme", "http"),
                "host": host,
                "port": port,
                "path": path,
                "browser_id": spec.get("browser_id"),
                "status_code": status,
                "total_duration_ms": 12.5,
                "body_file": body_file,
                "body_sha256": None,
                "error": spec.get("error"),
            }
        )
    return records


async def drain(scanner: Scanner, records: list[dict]) -> None:
    run = asyncio.create_task(scanner.run())
    try:
        for record in records:
            scanner.observe(record)
        while not scanner._queue.empty():  # noqa: SLF001
            await asyncio.sleep(0.05)
        await asyncio.sleep(2.0)
    finally:
        run.cancel()
        await asyncio.gather(run, return_exceptions=True)


def main() -> int:
    corpus = json.loads((HERE / "corpus.json").read_text(encoding="utf-8"))
    rules_src = FIXTURES / "rules"
    data_dir = Path(tempfile.mkdtemp(prefix="odda-parity-"))
    try:
        records = materialise(data_dir / ".odda", corpus)
        scanner = Scanner(data_dir / ".odda")
        for name in corpus["slots"]:
            path = rules_src / name / "rule.py"
            scanner.register_rules(load_slot_source(name, path.read_text(encoding="utf-8"), str(path)))
        asyncio.run(drain(scanner, records))
        findings = data_dir / ".odda" / "scanner" / "findings.jsonl"
        out = HERE / "findings.jsonl"
        if findings.is_file():
            shutil.copyfile(findings, out)
        else:
            out.write_text("", encoding="utf-8")
        lines = out.read_text(encoding="utf-8").splitlines()
        print(f"{len(lines)} findings from {len(records)} flows -> {out}")
        return 0
    finally:
        shutil.rmtree(data_dir, ignore_errors=True)


if __name__ == "__main__":
    raise SystemExit(main())
