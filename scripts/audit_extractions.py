#!/usr/bin/env python3
"""Interactive side-by-side audit tool for extracted Space-A raw flights.

Queries Postgres for extracted terminal documents and their raw_flights on a
given date, downloads the origin PDFs from S3/Tigris, and opens a split-screen
local web viewer (PDF on the left, extracted rows on the right) with keyboard
shortcuts for fast manual verification on a laptop.

Zero third-party Python dependencies required (uses Python 3 standard library).

Examples:
    # Audit today's discovered documents using local Docker Compose Postgres + .env
    python3 scripts/audit_extractions.py --date 2026-12-27

    # Audit documents whose flights were extracted on a date (including backlog)
    python3 scripts/audit_extractions.py --date 2026-12-27 --by extracted

    # Audit using local Docker Compose Postgres (.env) + S3 creds from .env.staging
    python3 scripts/audit_extractions.py --date 2026-12-27 --docker --env-file .env --env-file .env.staging

    # Audit against staging/prod .env file directly via DATABASE_URI
    python3 scripts/audit_extractions.py --date 2026-12-27 --env-file .env.staging

    # Filter to a single terminal and only documents with >= 1 flight
    python3 scripts/audit_extractions.py --date 2026-12-27 --terminal "Yokota" --only-with-flights
"""

from __future__ import annotations

import argparse
import concurrent.futures
import datetime as dt
import hashlib
import hmac
import http.server
import json
import os
from pathlib import Path
import shutil
import socketserver
import subprocess
import sys
import tempfile
import urllib.error
import urllib.parse
import urllib.request
import webbrowser
from zoneinfo import ZoneInfo

REPO_ROOT = Path(__file__).resolve().parent.parent
EMPTY_PAYLOAD_SHA256 = hashlib.sha256(b"").hexdigest()


def parse_args() -> argparse.Namespace:
    today_utc = dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%d")
    parser = argparse.ArgumentParser(
        description="Audit Space-A raw flight extractions side-by-side with origin PDFs.",
        formatter_class=argparse.ArgumentDefaultsHelpFormatter,
    )
    parser.add_argument(
        "--date",
        default=today_utc,
        help="Target date in YYYY-MM-DD format.",
    )
    parser.add_argument(
        "--by",
        choices=("discovered", "extracted"),
        default="discovered",
        help="Date field to filter by: document discovered_at or flight extracted_at.",
    )
    parser.add_argument(
        "--tz",
        default="UTC",
        help="IANA timezone for interpreting --date (e.g. UTC, America/New_York).",
    )
    parser.add_argument(
        "--terminal",
        default="",
        help="Optional case-insensitive substring filter on terminal name.",
    )
    parser.add_argument(
        "--only-with-flights",
        action="store_true",
        help="Exclude documents that extracted 0 flights.",
    )
    parser.add_argument(
        "--env-file",
        action="append",
        type=Path,
        default=None,
        help=(
            "Path to .env file for Postgres and S3 credentials. Can be passed multiple "
            "times to layer files in order (e.g. --env-file .env --env-file .env.staging). "
            "Defaults to ./.env."
        ),
    )
    parser.add_argument(
        "--database-uri",
        default="",
        help="Explicit Postgres connection URI (overrides DATABASE_URI in env).",
    )
    parser.add_argument(
        "--docker",
        action="store_true",
        help="Force querying Postgres via `docker compose exec -T postgres psql`.",
    )
    parser.add_argument(
        "--docker-service",
        default="postgres",
        help="Docker Compose Postgres service name.",
    )
    parser.add_argument(
        "--out-dir",
        type=Path,
        default=None,
        help="Directory for cached PDFs and audit bundle (default: /tmp/spacea-audit-<date>).",
    )
    parser.add_argument(
        "--force-download",
        action="store_true",
        help="Re-download PDFs even if already cached in --out-dir.",
    )
    parser.add_argument(
        "--port",
        type=int,
        default=0,
        help="Local HTTP server port (0 picks an open port automatically).",
    )
    parser.add_argument(
        "--no-open",
        action="store_true",
        help="Start the local server without automatically opening the browser.",
    )
    parser.add_argument(
        "--no-serve",
        action="store_true",
        help="Download PDFs and write audit files without starting the local web server.",
    )
    return parser.parse_args()


def load_env_file(path: Path) -> dict[str, str]:
    values: dict[str, str] = {}
    if not path.is_file():
        return values
    for raw_line in path.read_text(encoding="utf-8").splitlines():
        line = raw_line.strip()
        if not line or line.startswith("#"):
            continue
        if line.startswith("export "):
            line = line[len("export ") :].strip()
        if "=" not in line:
            continue
        key, val = line.split("=", 1)
        key = key.strip()
        val = val.strip()
        if len(val) >= 2 and val[0] == val[-1] and val[0] in ("'", '"'):
            val = val[1:-1]
        values[key] = val
    return values


def resolve_config(args: argparse.Namespace) -> tuple[dict[str, str], list[Path]]:
    env_files = args.env_file if args.env_file else [REPO_ROOT / ".env"]
    cfg: dict[str, str] = {}
    for path in env_files:
        cfg.update(load_env_file(path))

    # Shell environment overrides default .env, while explicit --env-file values take precedence.
    if not args.env_file:
        for k, v in os.environ.items():
            if v:
                cfg[k] = v
    else:
        for k, v in os.environ.items():
            cfg.setdefault(k, v)

    if args.database_uri:
        cfg["DATABASE_URI"] = args.database_uri
    return cfg, env_files


def compute_date_window(date_str: str, tz_name: str) -> tuple[str, str]:
    try:
        day = dt.date.fromisoformat(date_str)
    except ValueError as exc:
        raise SystemExit(f"Invalid --date {date_str!r}: expected YYYY-MM-DD") from exc
    try:
        tz = ZoneInfo(tz_name)
    except Exception as exc:
        raise SystemExit(f"Invalid --tz {tz_name!r}: {exc}") from exc

    start = dt.datetime(day.year, day.month, day.day, tzinfo=tz)
    end = start + dt.timedelta(days=1)
    return start.astimezone(dt.timezone.utc).isoformat(), end.astimezone(dt.timezone.utc).isoformat()


def sql_quote(value: str) -> str:
    return "'" + value.replace("'", "''") + "'"


def build_query(
    start_utc: str,
    end_utc: str,
    by: str,
    terminal_filter: str,
    only_with_flights: bool,
) -> str:
    start_lit = sql_quote(start_utc)
    end_lit = sql_quote(end_utc)

    terminal_clause = ""
    if terminal_filter:
        like_lit = sql_quote(f"%{terminal_filter}%")
        terminal_clause = f"AND t.name ILIKE {like_lit}"

    if by == "extracted":
        doc_filter = f"""
            EXISTS (
                SELECT 1
                FROM raw_flights rf_check
                WHERE rf_check.document_id = d.id
                  AND rf_check.extracted_at >= {start_lit}::timestamptz
                  AND rf_check.extracted_at < {end_lit}::timestamptz
            )
        """
        flight_filter = f"""
            rf.document_id = d.id
            AND rf.extracted_at >= {start_lit}::timestamptz
            AND rf.extracted_at < {end_lit}::timestamptz
        """
    else:
        doc_filter = f"""
            d.discovered_at >= {start_lit}::timestamptz
            AND d.discovered_at < {end_lit}::timestamptz
            AND d.status = 'EXTRACTED'
        """
        flight_filter = "rf.document_id = d.id"

    non_empty_clause = ""
    if only_with_flights:
        non_empty_clause = "AND jsonb_array_length(flights) > 0"

    return f"""
WITH docs AS (
    SELECT
        d.id AS document_id,
        d.terminal_id,
        t.name AS terminal_name,
        t.page_url AS terminal_page_url,
        d.type::text AS document_type,
        d.format::text AS document_format,
        d.status::text AS document_status,
        d.source_url,
        d.archive_url,
        d.hash,
        d.discovered_at,
        COALESCE(
            (
                SELECT jsonb_agg(
                    jsonb_build_object(
                        'id', rf.id,
                        'date', rf.date,
                        'roll_call', rf.roll_call,
                        'destinations', rf.destinations,
                        'seats', rf.seats,
                        'remarks', rf.remarks,
                        'extracted_at', rf.extracted_at
                    )
                    ORDER BY rf.id ASC
                )
                FROM raw_flights rf
                WHERE {flight_filter}
            ),
            '[]'::jsonb
        ) AS flights
    FROM terminal_documents d
    JOIN terminals t ON t.id = d.terminal_id
    WHERE d.format = 'pdf'
      AND d.archive_url IS NOT NULL
      AND ({doc_filter})
      {terminal_clause}
)
SELECT COALESCE(
    jsonb_agg(to_jsonb(docs) ORDER BY docs.discovered_at ASC, docs.document_id ASC),
    '[]'::jsonb
)::text
FROM docs
WHERE TRUE {non_empty_clause};
""".strip()


def run_query_via_psql(cmd: list[str], sql: str) -> list[dict]:
    proc = subprocess.run(
        cmd,
        input=sql,
        text=True,
        capture_output=True,
        cwd=REPO_ROOT,
        check=False,
    )
    if proc.returncode != 0:
        raise RuntimeError(
            f"Query command failed ({' '.join(cmd)}):\n{proc.stderr.strip()}"
        )
    output = proc.stdout.strip()
    if not output:
        return []
    return json.loads(output)


def fetch_documents(args: argparse.Namespace, cfg: dict[str, str], sql: str) -> list[dict]:
    db_uri = cfg.get("DATABASE_URI", "")
    use_docker = args.docker or not db_uri

    if not use_docker:
        # Try psycopg3 / psycopg2 if installed, otherwise local psql CLI.
        try:
            import psycopg  # type: ignore[import-not-found]

            with psycopg.connect(db_uri) as conn:
                with conn.cursor() as cur:
                    cur.execute(sql)
                    row = cur.fetchone()
                    return json.loads(row[0]) if row and row[0] else []
        except ImportError:
            pass

        if shutil.which("psql"):
            return run_query_via_psql(["psql", db_uri, "-v", "ON_ERROR_STOP=1", "-At"], sql)

        raise RuntimeError(
            "DATABASE_URI is set, but neither `psycopg` nor `psql` is installed. "
            "Install `psql` (brew install libpq) or pass --docker for local Docker Compose."
        )

    pg_user = cfg.get("POSTGRES_USER", "spaceatracker")
    pg_db = cfg.get("POSTGRES_DB", "spaceatracker")
    cmd = [
        "docker",
        "compose",
        "exec",
        "-T",
        args.docker_service,
        "psql",
        "-U",
        pg_user,
        "-d",
        pg_db,
        "-v",
        "ON_ERROR_STOP=1",
        "-At",
    ]
    return run_query_via_psql(cmd, sql)


def sign_s3_get(
    url: str,
    access_key: str,
    secret_key: str,
    region: str,
) -> tuple[str, dict[str, str]]:
    parsed = urllib.parse.urlsplit(url)
    canonical_uri = urllib.parse.quote(urllib.parse.unquote(parsed.path), safe="/-_.~")
    if not canonical_uri:
        canonical_uri = "/"
    target_url = urllib.parse.urlunsplit(
        (parsed.scheme, parsed.netloc, canonical_uri, parsed.query, "")
    )

    now = dt.datetime.now(dt.timezone.utc)
    amz_date = now.strftime("%Y%m%dT%H%M%SZ")
    date_stamp = now.strftime("%Y%m%d")

    canonical_headers = (
        f"host:{parsed.netloc}\n"
        f"x-amz-content-sha256:{EMPTY_PAYLOAD_SHA256}\n"
        f"x-amz-date:{amz_date}\n"
    )
    signed_headers = "host;x-amz-content-sha256;x-amz-date"
    canonical_request = "\n".join(
        [
            "GET",
            canonical_uri,
            parsed.query,
            canonical_headers,
            signed_headers,
            EMPTY_PAYLOAD_SHA256,
        ]
    )

    credential_scope = f"{date_stamp}/{region}/s3/aws4_request"
    string_to_sign = "\n".join(
        [
            "AWS4-HMAC-SHA256",
            amz_date,
            credential_scope,
            hashlib.sha256(canonical_request.encode("utf-8")).hexdigest(),
        ]
    )

    def _hmac(key: bytes, msg: str) -> bytes:
        return hmac.new(key, msg.encode("utf-8"), hashlib.sha256).digest()

    k_date = _hmac(("AWS4" + secret_key).encode("utf-8"), date_stamp)
    k_region = _hmac(k_date, region)
    k_service = _hmac(k_region, "s3")
    k_signing = _hmac(k_service, "aws4_request")
    signature = hmac.new(
        k_signing, string_to_sign.encode("utf-8"), hashlib.sha256
    ).hexdigest()

    headers = {
        "x-amz-date": amz_date,
        "x-amz-content-sha256": EMPTY_PAYLOAD_SHA256,
        "Authorization": (
            f"AWS4-HMAC-SHA256 Credential={access_key}/{credential_scope}, "
            f"SignedHeaders={signed_headers}, Signature={signature}"
        ),
    }
    return target_url, headers


def download_pdf(
    doc: dict,
    pdf_dir: Path,
    cfg: dict[str, str],
    force: bool,
) -> tuple[int, str | None]:
    doc_id = int(doc["document_id"])
    dest = pdf_dir / f"{doc_id}.pdf"
    if dest.is_file() and dest.stat().st_size > 0 and not force:
        return doc_id, None

    archive_url = doc["archive_url"]
    access_key = cfg.get("AWS_ACCESS_KEY_ID", "")
    secret_key = cfg.get("AWS_SECRET_ACCESS_KEY", "")
    region = cfg.get("AWS_REGION", "auto") or "auto"

    if access_key and secret_key:
        target_url, headers = sign_s3_get(archive_url, access_key, secret_key, region)
    else:
        parsed = urllib.parse.urlsplit(archive_url)
        canonical_uri = urllib.parse.quote(urllib.parse.unquote(parsed.path), safe="/-_.~")
        target_url = urllib.parse.urlunsplit(
            (parsed.scheme, parsed.netloc, canonical_uri, parsed.query, "")
        )
        headers = {}

    req = urllib.request.Request(target_url, headers=headers, method="GET")
    try:
        with urllib.request.urlopen(req, timeout=30) as resp:
            data = resp.read()
        dest.write_bytes(data)
        return doc_id, None
    except urllib.error.HTTPError as exc:
        body = exc.read().decode("utf-8", errors="replace")[:300]
        auth_hint = (
            " (sent unauthenticated — AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY missing; pass --env-file .env.staging or .env.prod)"
            if not (access_key and secret_key)
            else ""
        )
        return doc_id, f"HTTP {exc.code}{auth_hint}: {body}"
    except Exception as exc:
        return doc_id, str(exc)


HTML_TEMPLATE = r"""<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8" />
<meta name="viewport" content="width=device-width, initial-scale=1" />
<title>Space-A Flight Extraction Audit — __TITLE_DATE__</title>
<style>
  :root {
    --bg: #0f1115;
    --panel: #161a22;
    --panel-2: #1d222d;
    --border: #2a3140;
    --text: #e8ecf3;
    --muted: #8b95a7;
    --accent: #4f8cff;
    --pass: #22c55e;
    --fail: #ef4444;
    --skip: #eab308;
    --chip: #252c3b;
  }
  * { box-sizing: border-box; }
  html, body {
    margin: 0; padding: 0; height: 100%; overflow: hidden;
    background: var(--bg); color: var(--text);
    font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif;
    font-size: 13px;
  }
  .app { display: flex; flex-direction: column; height: 100vh; }

  /* Top bar */
  .topbar {
    display: flex; align-items: center; gap: 10px;
    padding: 8px 12px; background: var(--panel); border-bottom: 1px solid var(--border);
    flex-wrap: nowrap; overflow-x: auto;
  }
  .brand { font-weight: 700; font-size: 14px; white-space: nowrap; }
  .pill {
    background: var(--panel-2); border: 1px solid var(--border);
    border-radius: 999px; padding: 3px 9px; font-size: 12px; white-space: nowrap;
  }
  .pill.pass { border-color: rgba(34,197,94,.4); color: #86efac; }
  .pill.fail { border-color: rgba(239,68,68,.4); color: #fca5a5; }
  .spacer { flex: 1; }
  input[type="search"], select {
    background: var(--panel-2); color: var(--text); border: 1px solid var(--border);
    border-radius: 6px; padding: 5px 8px; font-size: 12px; outline: none;
  }
  input[type="search"]:focus, select:focus { border-color: var(--accent); }
  button {
    background: var(--panel-2); color: var(--text); border: 1px solid var(--border);
    border-radius: 6px; padding: 5px 10px; font-size: 12px; cursor: pointer; white-space: nowrap;
  }
  button:hover { border-color: var(--accent); }
  button:disabled { opacity: .4; cursor: default; }
  button.primary { background: var(--accent); border-color: var(--accent); color: #fff; font-weight: 600; }

  /* Main split */
  .main { display: flex; flex: 1; min-height: 0; }
  .pdf-pane {
    width: 52%; min-width: 280px; display: flex; flex-direction: column;
    border-right: 1px solid var(--border); background: #0a0c10;
  }
  .splitter {
    width: 5px; cursor: col-resize; background: transparent;
    transition: background .15s; flex-shrink: 0;
  }
  .splitter:hover, .splitter.dragging { background: var(--accent); }
  .pdf-header {
    display: flex; align-items: center; gap: 8px; padding: 6px 10px;
    background: var(--panel); border-bottom: 1px solid var(--border); font-size: 12px;
  }
  .pdf-frame { flex: 1; width: 100%; border: 0; background: #1c1f26; }
  .pdf-error {
    padding: 24px; color: #fca5a5; font-size: 13px; line-height: 1.5;
  }

  .data-pane {
    flex: 1; min-width: 320px; display: flex; flex-direction: column; min-height: 0;
  }
  .doc-meta {
    padding: 10px 14px; background: var(--panel); border-bottom: 1px solid var(--border);
  }
  .doc-title-row { display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
  .doc-title { font-size: 15px; font-weight: 700; }
  .doc-sub { color: var(--muted); font-size: 11.5px; margin-top: 4px; display: flex; gap: 12px; flex-wrap: wrap; }
  .doc-sub a { color: #8ab4ff; text-decoration: none; }
  .doc-sub a:hover { text-decoration: underline; }

  .table-wrap { flex: 1; overflow: auto; padding: 10px 14px; }
  table { width: 100%; border-collapse: collapse; font-size: 12.5px; }
  th {
    position: sticky; top: 0; background: var(--panel-2); color: var(--muted);
    text-align: left; font-weight: 600; padding: 7px 8px; border-bottom: 1px solid var(--border);
    font-size: 11px; text-transform: uppercase; letter-spacing: .04em;
  }
  td {
    padding: 8px; border-bottom: 1px solid var(--border); vertical-align: top; line-height: 1.4;
  }
  tr:hover td { background: rgba(255,255,255,.025); }
  .row-num { color: var(--muted); width: 28px; text-align: right; font-variant-numeric: tabular-nums; }
  .mono { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12px; }
  .null { color: #566074; }
  .dest-line { display: block; font-weight: 500; }
  .remark-chip {
    display: inline-block; background: var(--chip); border: 1px solid var(--border);
    border-radius: 4px; padding: 2px 6px; margin: 0 4px 4px 0; font-size: 11.5px; color: #cbd5e1;
  }
  .empty-state {
    padding: 36px 20px; text-align: center; color: var(--muted);
    border: 1px dashed var(--border); border-radius: 8px; margin-top: 12px;
  }

  /* Bottom audit bar */
  .audit-bar {
    padding: 10px 14px; background: var(--panel); border-top: 1px solid var(--border);
    display: flex; align-items: center; gap: 8px; flex-wrap: wrap;
  }
  .verdict-btn { font-weight: 600; padding: 6px 12px; }
  .verdict-btn.pass.active { background: rgba(34,197,94,.2); border-color: var(--pass); color: #86efac; }
  .verdict-btn.fail.active { background: rgba(239,68,68,.2); border-color: var(--fail); color: #fca5a5; }
  .verdict-btn.skip.active { background: rgba(234,179,8,.2); border-color: var(--skip); color: #fde047; }
  .notes-input {
    flex: 1; min-width: 180px; background: var(--panel-2); color: var(--text);
    border: 1px solid var(--border); border-radius: 6px; padding: 6px 10px; font-size: 12.5px;
  }
  .notes-input:focus { outline: none; border-color: var(--accent); }
  .kbd {
    display: inline-block; font-size: 10px; padding: 1px 4px; border-radius: 3px;
    background: rgba(255,255,255,.08); color: var(--muted); margin-left: 4px;
    font-family: ui-monospace, SFMono-Regular, Menlo, monospace;
  }

  /* Modal */
  .modal-backdrop {
    position: fixed; inset: 0; background: rgba(0,0,0,.65); display: none;
    align-items: center; justify-content: center; z-index: 20;
  }
  .modal-backdrop.open { display: flex; }
  .modal {
    background: var(--panel); border: 1px solid var(--border); border-radius: 10px;
    padding: 18px 20px; width: 420px; max-width: 92vw;
  }
  .modal h3 { margin: 0 0 10px; font-size: 15px; }
  .shortcut-row { display: flex; justify-content: space-between; padding: 5px 0; border-bottom: 1px solid var(--border); }
  .shortcut-row:last-child { border-bottom: 0; }
</style>
</head>
<body>
<div class="app">
  <div class="topbar">
    <span class="brand">Space-A Audit · __TITLE_DATE__</span>
    <span class="pill" id="stats-pill"></span>
    <span class="pill pass" id="pass-pill"></span>
    <span class="pill fail" id="fail-pill"></span>
    <div class="spacer"></div>
    <input type="search" id="search" placeholder="Filter terminal or doc ID..." />
    <select id="filter">
      <option value="all">All docs</option>
      <option value="unreviewed">Unreviewed</option>
      <option value="fail">Failed only</option>
      <option value="pass">Passed only</option>
      <option value="with_flights">Has flights (&gt;0)</option>
      <option value="zero_flights">0 flights</option>
    </select>
    <button id="prev-btn" title="Previous (← or k)">← Prev</button>
    <span class="pill mono" id="pos-pill">0 / 0</span>
    <button id="next-btn" title="Next (→ or j)">Next →</button>
    <button class="primary" id="export-btn">Export Report</button>
    <button id="help-btn" title="Keyboard shortcuts (?)">?</button>
  </div>

  <div class="main">
    <div class="pdf-pane" id="pdf-pane">
      <div class="pdf-header">
        <span class="mono" id="pdf-label">Origin PDF</span>
        <div class="spacer"></div>
        <button id="open-pdf-btn">Open PDF Tab <span class="kbd">O</span></button>
      </div>
      <div id="pdf-container" style="flex:1; display:flex; min-height:0;"></div>
    </div>
    <div class="splitter" id="splitter"></div>
    <div class="data-pane">
      <div class="doc-meta" id="doc-meta"></div>
      <div class="table-wrap" id="table-wrap"></div>
      <div class="audit-bar">
        <button class="verdict-btn pass" data-verdict="pass">Pass <span class="kbd">P</span></button>
        <button class="verdict-btn fail" data-verdict="fail">Fail <span class="kbd">F</span></button>
        <button class="verdict-btn skip" data-verdict="skip">Skip <span class="kbd">S</span></button>
        <input class="notes-input" id="notes-input" placeholder="Notes on missed rows, wrong seats/dates, hallucinations..." />
      </div>
    </div>
  </div>
</div>

<div class="modal-backdrop" id="help-modal">
  <div class="modal">
    <h3>Keyboard Shortcuts</h3>
    <div class="shortcut-row"><span>Next document</span><span class="kbd">→</span> or <span class="kbd">J</span></div>
    <div class="shortcut-row"><span>Previous document</span><span class="kbd">←</span> or <span class="kbd">K</span></div>
    <div class="shortcut-row"><span>Mark Pass &amp; advance</span><span class="kbd">P</span></div>
    <div class="shortcut-row"><span>Mark Fail &amp; focus notes</span><span class="kbd">F</span></div>
    <div class="shortcut-row"><span>Mark Skip &amp; advance</span><span class="kbd">S</span></div>
    <div class="shortcut-row"><span>Open PDF in new tab</span><span class="kbd">O</span></div>
    <div class="shortcut-row"><span>Close dialog / blur input</span><span class="kbd">Esc</span></div>
    <div style="margin-top:12px; text-align:right;"><button id="close-help-btn">Close</button></div>
  </div>
</div>

<script>
const AUDIT_META = __AUDIT_META_JSON__;
const ALL_DOCS = __DOCS_JSON__;
const STORAGE_KEY = "spacea_audit_v1_" + AUDIT_META.date + "_" + AUDIT_META.by;

let reviews = {};
try {
  reviews = JSON.parse(localStorage.getItem(STORAGE_KEY) || "{}");
} catch (_) {
  reviews = {};
}

let filtered = [];
let idx = 0;

const el = (id) => document.getElementById(id);

function saveReviews() {
  localStorage.setItem(STORAGE_KEY, JSON.stringify(reviews));
}

function getReview(docId) {
  return reviews[String(docId)] || { verdict: "", notes: "" };
}

function setReview(docId, patch) {
  const key = String(docId);
  reviews[key] = { ...getReview(docId), ...patch, updated_at: new Date().toISOString() };
  saveReviews();
  updateStats();
}

function esc(s) {
  return String(s)
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll('"', "&quot;");
}

function updateStats() {
  let pass = 0, fail = 0, skip = 0;
  let totalFlights = 0;
  for (const d of ALL_DOCS) {
    totalFlights += d.flights.length;
    const v = getReview(d.document_id).verdict;
    if (v === "pass") pass++;
    else if (v === "fail") fail++;
    else if (v === "skip") skip++;
  }
  const reviewed = pass + fail + skip;
  el("stats-pill").textContent = `${reviewed}/${ALL_DOCS.length} audited · ${totalFlights} flights`;
  el("pass-pill").textContent = `Pass: ${pass}`;
  el("fail-pill").textContent = `Fail: ${fail}`;
}

function applyFilters(preserveDocId) {
  const q = el("search").value.trim().toLowerCase();
  const mode = el("filter").value;

  filtered = ALL_DOCS.filter((d) => {
    if (q) {
      const hay = `${d.terminal_name} ${d.document_id}`.toLowerCase();
      if (!hay.includes(q)) return false;
    }
    const v = getReview(d.document_id).verdict;
    if (mode === "unreviewed" && v !== "") return false;
    if (mode === "fail" && v !== "fail") return false;
    if (mode === "pass" && v !== "pass") return false;
    if (mode === "with_flights" && d.flights.length === 0) return false;
    if (mode === "zero_flights" && d.flights.length > 0) return false;
    return true;
  });

  if (preserveDocId != null) {
    const found = filtered.findIndex((d) => d.document_id === preserveDocId);
    idx = found >= 0 ? found : Math.min(idx, Math.max(0, filtered.length - 1));
  } else {
    idx = Math.min(idx, Math.max(0, filtered.length - 1));
  }
  render();
}

function render() {
  updateStats();
  el("pos-pill").textContent = filtered.length ? `${idx + 1} / ${filtered.length}` : "0 / 0";
  el("prev-btn").disabled = idx <= 0;
  el("next-btn").disabled = idx >= filtered.length - 1;

  const pdfContainer = el("pdf-container");
  const metaEl = el("doc-meta");
  const tableWrap = el("table-wrap");
  const notesInput = el("notes-input");

  if (!filtered.length) {
    pdfContainer.innerHTML = `<div class="pdf-error">No documents match the current filter.</div>`;
    metaEl.innerHTML = `<div class="doc-title">No matching documents</div>`;
    tableWrap.innerHTML = "";
    notesInput.value = "";
    notesInput.disabled = true;
    document.querySelectorAll(".verdict-btn").forEach((b) => { b.classList.remove("active"); b.disabled = true; });
    el("open-pdf-btn").disabled = true;
    return;
  }

  const doc = filtered[idx];
  const rev = getReview(doc.document_id);

  el("open-pdf-btn").disabled = false;
  el("pdf-label").textContent = `doc #${doc.document_id} · ${doc.document_id}.pdf`;
  if (doc.download_error) {
    pdfContainer.innerHTML = `<div class="pdf-error"><strong>Failed to download PDF</strong><br/>${esc(doc.download_error)}<br/><br/>Archive URL: ${esc(doc.archive_url)}</div>`;
  } else {
    pdfContainer.innerHTML = `<iframe class="pdf-frame" src="pdfs/${doc.document_id}.pdf#toolbar=1&view=FitH"></iframe>`;
  }

  metaEl.innerHTML = `
    <div class="doc-title-row">
      <span class="doc-title">${esc(doc.terminal_name)}</span>
      <span class="pill mono">doc #${doc.document_id}</span>
      <span class="pill">${doc.flights.length} raw flight${doc.flights.length === 1 ? "" : "s"}</span>
    </div>
    <div class="doc-sub">
      <span>Terminal #${doc.terminal_id}</span>
      <span>Discovered: ${esc(doc.discovered_at)}</span>
      <a href="${esc(doc.source_url)}" target="_blank" rel="noreferrer">Original AMC Link ↗</a>
    </div>
  `;

  if (!doc.flights.length) {
    tableWrap.innerHTML = `
      <div class="empty-state">
        <strong>0 flights extracted</strong><br/>
        Verify in the PDF on the left that there are truly no scheduled departures (e.g., "NO SCHEDULED DEPARTURES" or non-departure slides only).
      </div>
    `;
  } else {
    const rows = doc.flights.map((f, i) => {
      const dateCell = f.date ? esc(f.date) : `<span class="null">—</span>`;
      const rcCell = f.roll_call ? `<span class="mono">${esc(f.roll_call)}</span>` : `<span class="null">—</span>`;
      const dests = (f.destinations || []).length
        ? f.destinations.map((d) => `<span class="dest-line">${esc(d)}</span>`).join("")
        : `<span class="null">—</span>`;
      const seatsCell = f.seats ? `<span class="mono">${esc(f.seats)}</span>` : `<span class="null">—</span>`;
      const remarks = (f.remarks || []).length
        ? f.remarks.map((r) => `<span class="remark-chip">${esc(r)}</span>`).join("")
        : `<span class="null">—</span>`;
      return `<tr>
        <td class="row-num">${i + 1}</td>
        <td>${dateCell}</td>
        <td>${rcCell}</td>
        <td>${dests}</td>
        <td>${seatsCell}</td>
        <td>${remarks}</td>
      </tr>`;
    }).join("");

    tableWrap.innerHTML = `
      <table>
        <thead>
          <tr>
            <th>#</th>
            <th>Date</th>
            <th>Roll Call</th>
            <th>Destinations</th>
            <th>Seats</th>
            <th>Remarks</th>
          </tr>
        </thead>
        <tbody>${rows}</tbody>
      </table>
    `;
  }

  notesInput.disabled = false;
  notesInput.value = rev.notes || "";
  document.querySelectorAll(".verdict-btn").forEach((b) => {
    b.disabled = false;
    b.classList.toggle("active", b.dataset.verdict === rev.verdict);
  });
}

function go(delta) {
  const next = idx + delta;
  if (next >= 0 && next < filtered.length) {
    idx = next;
    render();
  }
}

function markVerdict(verdict, autoAdvance) {
  if (!filtered.length) return;
  const doc = filtered[idx];
  const prev = getReview(doc.document_id).verdict;
  const nextVerdict = prev === verdict && !autoAdvance ? "" : verdict;
  setReview(doc.document_id, { verdict: nextVerdict });

  if (verdict === "fail") {
    render();
    el("notes-input").focus();
    return;
  }
  if (autoAdvance && idx < filtered.length - 1) {
    idx++;
  }
  if (el("filter").value === "unreviewed") {
    applyFilters(null);
  } else {
    render();
  }
}

function exportReport() {
  const summary = { pass: 0, fail: 0, skip: 0, unreviewed: 0 };
  const items = ALL_DOCS.map((d) => {
    const rev = getReview(d.document_id);
    const v = rev.verdict || "unreviewed";
    summary[v] = (summary[v] || 0) + 1;
    return {
      document_id: d.document_id,
      terminal_id: d.terminal_id,
      terminal_name: d.terminal_name,
      discovered_at: d.discovered_at,
      extracted_flights: d.flights.length,
      verdict: v,
      notes: rev.notes || "",
      archive_url: d.archive_url,
    };
  });

  const mdLines = [
    `# Space-A Extraction Audit (${AUDIT_META.date}, by ${AUDIT_META.by})`,
    "",
    `- Total documents: ${ALL_DOCS.length}`,
    `- Pass: ${summary.pass} | Fail: ${summary.fail} | Skip: ${summary.skip} | Unreviewed: ${summary.unreviewed}`,
    "",
    "## Flagged Failures",
    "",
  ];
  const failures = items.filter((i) => i.verdict === "fail");
  if (!failures.length) {
    mdLines.push("_None_");
  } else {
    for (const f of failures) {
      mdLines.push(`- **doc #${f.document_id}** (${f.terminal_name}, ${f.extracted_flights} flights): ${f.notes || "(no notes)"}`);
    }
  }
  mdLines.push("", "## Full Audit Data (JSON)", "```json", JSON.stringify(items, null, 2), "```", "");

  const blob = new Blob([mdLines.join("\n")], { type: "text/markdown;charset=utf-8" });
  const a = document.createElement("a");
  a.href = URL.createObjectURL(blob);
  a.download = `spacea-audit-${AUDIT_META.date}.md`;
  a.click();
  URL.revokeObjectURL(a.href);
}

// Wire controls
el("prev-btn").addEventListener("click", () => go(-1));
el("next-btn").addEventListener("click", () => go(1));
el("search").addEventListener("input", () => applyFilters(filtered[idx]?.document_id));
el("filter").addEventListener("change", () => applyFilters(filtered[idx]?.document_id));
el("export-btn").addEventListener("click", exportReport);
el("open-pdf-btn").addEventListener("click", () => {
  if (filtered.length) window.open(`pdfs/${filtered[idx].document_id}.pdf`, "_blank");
});
el("notes-input").addEventListener("input", (e) => {
  if (!filtered.length) return;
  setReview(filtered[idx].document_id, { notes: e.target.value });
});
document.querySelectorAll(".verdict-btn").forEach((btn) => {
  btn.addEventListener("click", () => markVerdict(btn.dataset.verdict, btn.dataset.verdict !== "fail"));
});
el("help-btn").addEventListener("click", () => el("help-modal").classList.add("open"));
el("close-help-btn").addEventListener("click", () => el("help-modal").classList.remove("open"));
el("help-modal").addEventListener("click", (e) => {
  if (e.target === el("help-modal")) el("help-modal").classList.remove("open");
});

// Resizable splitter
const splitter = el("splitter");
const pdfPane = el("pdf-pane");
let dragging = false;
splitter.addEventListener("mousedown", () => { dragging = true; splitter.classList.add("dragging"); });
window.addEventListener("mousemove", (e) => {
  if (!dragging) return;
  const pct = Math.min(80, Math.max(20, (e.clientX / window.innerWidth) * 100));
  pdfPane.style.width = `${pct}%`;
});
window.addEventListener("mouseup", () => { dragging = false; splitter.classList.remove("dragging"); });

// Keyboard shortcuts
document.addEventListener("keydown", (e) => {
  const tag = document.activeElement?.tagName;
  if (e.key === "Escape") {
    el("help-modal").classList.remove("open");
    if (tag === "INPUT" || tag === "SELECT") document.activeElement.blur();
    return;
  }
  if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT") return;
  if (e.metaKey || e.ctrlKey || e.altKey) return;

  if (e.key === "ArrowRight" || e.key === "j" || e.key === "J") { e.preventDefault(); go(1); }
  else if (e.key === "ArrowLeft" || e.key === "k" || e.key === "K") { e.preventDefault(); go(-1); }
  else if (e.key === "p" || e.key === "P") { e.preventDefault(); markVerdict("pass", true); }
  else if (e.key === "f" || e.key === "F") { e.preventDefault(); markVerdict("fail", false); }
  else if (e.key === "s" || e.key === "S") { e.preventDefault(); markVerdict("skip", true); }
  else if (e.key === "o" || e.key === "O") { e.preventDefault(); if (filtered.length) window.open(`pdfs/${filtered[idx].document_id}.pdf`, "_blank"); }
  else if (e.key === "?") { e.preventDefault(); el("help-modal").classList.toggle("open"); }
});

applyFilters(null);
</script>
</body>
</html>
"""


def write_audit_bundle(out_dir: Path, meta: dict, docs: list[dict]) -> Path:
    (out_dir / "audit_data.json").write_text(
        json.dumps({"meta": meta, "documents": docs}, indent=2),
        encoding="utf-8",
    )

    safe_docs_json = json.dumps(docs).replace("</", "<\\/")
    safe_meta_json = json.dumps(meta).replace("</", "<\\/")
    html = (
        HTML_TEMPLATE.replace("__TITLE_DATE__", meta["date"])
        .replace("__AUDIT_META_JSON__", safe_meta_json)
        .replace("__DOCS_JSON__", safe_docs_json)
    )
    index_path = out_dir / "index.html"
    index_path.write_text(html, encoding="utf-8")
    return index_path


def serve_directory(directory: Path, port: int, open_browser: bool) -> None:
    class QuietHandler(http.server.SimpleHTTPRequestHandler):
        def __init__(self, *args, **kwargs):
            super().__init__(*args, directory=str(directory), **kwargs)

        def log_message(self, format: str, *args) -> None:  # noqa: A002
            return

    class ReusableTCPServer(socketserver.TCPServer):
        allow_reuse_address = True

    with ReusableTCPServer(("127.0.0.1", port), QuietHandler) as httpd:
        actual_port = httpd.server_address[1]
        url = f"http://127.0.0.1:{actual_port}/"
        print(f"\nAudit UI ready at: {url}")
        print("Shortcuts: ←/→ (or j/k) navigate | P pass | F fail | S skip | O open PDF | ? help")
        print("Press Ctrl+C to stop.")
        if open_browser:
            webbrowser.open(url)
        try:
            httpd.serve_forever()
        except KeyboardInterrupt:
            print("\nStopped audit server.")


def main() -> int:
    args = parse_args()
    cfg, env_files = resolve_config(args)
    start_utc, end_utc = compute_date_window(args.date, args.tz)

    if not (cfg.get("AWS_ACCESS_KEY_ID") and cfg.get("AWS_SECRET_ACCESS_KEY")):
        loaded = ", ".join(str(p) for p in env_files)
        print(
            f"Warning: AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY not found in [{loaded}]. "
            "Private S3/Tigris buckets will return 403 AccessDenied.\n"
            "  Tip: layer your env files, e.g.:\n"
            "    python3 scripts/audit_extractions.py --date "
            f"{args.date} --docker --env-file .env --env-file .env.staging",
            file=sys.stderr,
        )

    sql = build_query(
        start_utc=start_utc,
        end_utc=end_utc,
        by=args.by,
        terminal_filter=args.terminal,
        only_with_flights=args.only_with_flights,
    )

    print(f"Querying Postgres ({args.by} on {args.date} [{args.tz}])...")
    try:
        docs = fetch_documents(args, cfg, sql)
    except RuntimeError as exc:
        print(f"Error: {exc}", file=sys.stderr)
        return 1

    total_flights = sum(len(d.get("flights") or []) for d in docs)
    print(f"Found {len(docs)} documents with {total_flights} raw flights.")

    if not docs:
        print("Nothing to audit for that date/filter.")
        return 0

    out_dir = args.out_dir or Path(tempfile.gettempdir()) / f"spacea-audit-{args.date}-{args.by}"
    pdf_dir = out_dir / "pdfs"
    pdf_dir.mkdir(parents=True, exist_ok=True)

    print(f"Downloading origin PDFs to {pdf_dir} ...")
    errors_by_id: dict[int, str] = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=6) as pool:
        futures = [
            pool.submit(download_pdf, doc, pdf_dir, cfg, args.force_download)
            for doc in docs
        ]
        completed = 0
        for fut in concurrent.futures.as_completed(futures):
            doc_id, err = fut.result()
            completed += 1
            if err:
                errors_by_id[doc_id] = err
            print(f"\r  Downloaded {completed}/{len(docs)} PDFs", end="", flush=True)
    print()

    for doc in docs:
        doc_id = int(doc["document_id"])
        if doc_id in errors_by_id:
            doc["download_error"] = errors_by_id[doc_id]

    if errors_by_id:
        print(
            f"Warning: {len(errors_by_id)} PDF(s) failed to download (shown in UI).",
            file=sys.stderr,
        )

    meta = {
        "date": args.date,
        "by": args.by,
        "tz": args.tz,
        "start_utc": start_utc,
        "end_utc": end_utc,
        "generated_at": dt.datetime.now(dt.timezone.utc).isoformat(),
    }
    index_path = write_audit_bundle(out_dir, meta, docs)
    print(f"Audit bundle written to {out_dir}")

    if args.no_serve:
        print(f"Open {index_path} or serve {out_dir} to review.")
        return 0

    serve_directory(out_dir, args.port, open_browser=not args.no_open)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
