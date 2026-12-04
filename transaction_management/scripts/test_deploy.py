#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = ["playwright"]
# ///
"""Semi-automated Playwright runner for testing the 4 failure & recovery cases on the deployed web application.

Usage:
    uv run scripts/test_deploy.py
    uv run scripts/test_deploy.py --step-delay 2.5

Always opens a visible Chromium window and narrates each UI action step-by-step
with short pauses so you can watch the terminal on one side and Chrome on the other.

It runs the 4 pipelines in a semi-automated manner:
  Setup : Creates a 2-stop test route (AC on Leaf A, ZZS on Leaf B) on web-central.
  Case 1: Writes to stop AC on web-child1 while web-central is stopped (verifies down=["site1"]).
  Case 2: Waits for web-central recovery & verifies db-central caught up via local read + UI.
  Case 3: Writes to stop ZZS on web-central while web-child2 is stopped (verifies down=["site3"]).
  Case 4: Waits for web-child2 recovery & verifies db-child2 caught up via local read + UI.

Since we need to simulate a crash (i.e., Railway remove deploy) the script
pauses for a second and waits for your input, during the pause you must
remove the Railway deployment. Then only once it has been fully removed,
go back to the terminal running the script and press <ENTER>
"""

import argparse
import json
import sys
import time
import urllib.error
import urllib.request
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

from playwright.sync_api import Browser, Error as PlaywrightError, Page, Playwright, sync_playwright

DEFAULT_CENTRAL = "https://web-central-production-f63a5903.up.railway.app"
DEFAULT_CHILD1 = "https://web-child1-production.up.railway.app"
DEFAULT_CHILD2 = "https://web-child2-production.up.railway.app"

LEAF_A_STATION = "AC"
LEAF_B_STATION = "ZZS"

STOP_A_ARRIVAL_INPUT = "2026-06-01T10:00"
STOP_A_DEPARTURE_INPUT = "2026-06-01T10:05"
STOP_A_ARRIVAL_ISO = "2026-06-01T10:00:00Z"
STOP_A_DEPARTURE_ISO = "2026-06-01T10:05:00Z"

STOP_B_ARRIVAL_INPUT = "2026-06-01T11:00"
STOP_B_DEPARTURE_INPUT = "2026-06-01T11:05"
STOP_B_ARRIVAL_ISO = "2026-06-01T11:00:00Z"
STOP_B_DEPARTURE_ISO = "2026-06-01T11:05:00Z"


@dataclass
class CaseResult:
    case_id: str
    title: str
    passed: bool
    details: str
    trace: dict[str, Any] = field(default_factory=dict)
    screenshot: str | None = None


SITE_NAMES = {
    "site1": "Central (site1)",
    "site2": "Leaf A / child1 (site2)",
    "site3": "Leaf B / child2 (site3)",
}


def fmt_sites(sites: list[str] | None) -> str:
    if not sites:
        return "none"
    return ", ".join(SITE_NAMES.get(s, s) for s in sites)


def fmt_time(iso: str | None) -> str:
    if not iso:
        return "not set"
    return iso.replace("T", " ").replace("Z", " UTC")


def fmt_health(status: int | None, body: dict[str, Any]) -> str:
    if status is None:
        return "OFFLINE (no response)"
    if status == 200 and body.get("caught_up"):
        return "ONLINE (DB up, bootstrapped, caught up)"
    if status == 503:
        db = body.get("db", "unknown")
        if db != "up":
            return "RECOVERING (HTTP 503 - waiting for database)"
        if not body.get("caught_up"):
            return "RECOVERING (HTTP 503 - catching up missed writes)"
        return "UNAVAILABLE (HTTP 503)"
    return f"DOWN (HTTP {status})"


def banner(title: str) -> None:
    line = "=" * 72
    print(f"\n{line}\n  {title}\n{line}", flush=True)


def info(msg: str) -> None:
    print(f"  - {msg}", flush=True)


def ok(msg: str) -> None:
    print(f"  [OK] {msg}", flush=True)


def warn(msg: str) -> None:
    print(f"  [!]  {msg}", flush=True)


def print_result(case_id: str, passed: bool, summary: str) -> None:
    tag = "PASS" if passed else "FAIL"
    print(f"\n  ==> {case_id}: {tag} -- {summary}", flush=True)


def http_json(url: str, method: str = "GET", timeout: float = 10.0) -> tuple[int | None, Any]:
    req = urllib.request.Request(url, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read().decode("utf-8", errors="replace")
            return resp.status, json.loads(raw) if raw else {}
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8", errors="replace")
        try:
            body = json.loads(raw) if raw else {}
        except json.JSONDecodeError:
            body = {"raw": raw}
        return exc.code, body
    except (urllib.error.URLError, TimeoutError, ConnectionError, OSError) as exc:
        return None, {"error": str(exc)}


def check_health(base_url: str) -> tuple[int | None, dict[str, Any]]:
    status, body = http_json(f"{base_url.rstrip('/')}/internal/health", timeout=5.0)
    return status, body if isinstance(body, dict) else {"raw": body}


def is_node_down(base_url: str) -> tuple[bool, int | None, dict[str, Any]]:
    status, body = check_health(base_url)
    return status != 200, status, body


def prompt_until_down(node_label: str, services_hint: str, base_url: str) -> None:
    while True:
        print(
            f"\n  >>> ACTION REQUIRED: In Railway, stop {services_hint} (keep the DB volume).",
            flush=True,
        )
        input("  >>> Press ENTER once stopped (or Ctrl+C to abort)... ")
        down, status, body = is_node_down(base_url)
        if down:
            ok(f"{node_label} is confirmed down ({fmt_health(status, body)}).")
            return
        warn(
            f"{node_label} is still responding as {fmt_health(status, body)}. "
            "Wait a few seconds for Railway to finish stopping it, then press ENTER again."
        )


def prompt_and_wait_healthy(
    node_label: str, services_hint: str, base_url: str, timeout_s: int = 300
) -> list[str]:
    print(
        f"\n  >>> ACTION REQUIRED: In Railway, restart/redeploy {services_hint} (start DB first if stopped).",
        flush=True,
    )
    input("  >>> Press ENTER once you have started the redeploy... ")

    info(f"Waiting for {node_label} to come back online and finish catch-up (up to {timeout_s}s)...")
    deadline = time.monotonic() + timeout_s
    observed: list[str] = []
    last_summary: str | None = None

    while time.monotonic() < deadline:
        status, body = check_health(base_url)
        summary = fmt_health(status, body)
        if summary != last_summary:
            ts = datetime.now(timezone.utc).strftime("%H:%M:%S")
            entry = f"[{ts} UTC] {node_label}: {summary}"
            observed.append(entry)
            info(entry)
            last_summary = summary
        if status == 200 and body.get("caught_up") is True:
            ok(f"{node_label} is back online and caught up.")
            return observed
        time.sleep(2)

    raise TimeoutError(f"{node_label} did not become healthy within {timeout_s}s (last state: {last_summary})")


def fetch_local_stop(base_url: str, stop_id: int) -> tuple[int | None, dict[str, Any]]:
    status, body = http_json(f"{base_url.rstrip('/')}/internal/stops/{stop_id}", timeout=10.0)
    return status, body if isinstance(body, dict) else {"raw": body}


def step_pause(page: Page, msg: str, delay_s: float) -> None:
    print(f"  [STEP] {msg}", flush=True)
    if delay_s > 0:
        page.wait_for_timeout(int(delay_s * 1000))


def create_test_route_via_ui(
    page: Page, central_url: str, screenshot_path: Path, step_delay: float
) -> tuple[int, int, int]:
    """Create a 2-stop route (AC, ZZS) through the Make Route UI on web-central."""
    step_pause(page, "Opening Make Route page on Central...", step_delay * 0.5)
    page.goto(f"{central_url.rstrip('/')}/#make-route", wait_until="networkidle")
    page.locator("h1", has_text="Create a New Route").wait_for(state="visible", timeout=15000)

    step_pause(page, "Setting Number of Stops to 2...", step_delay)
    page.locator("form select").select_option("2")

    inputs = page.locator('input[name="stationCode"]')
    step_pause(page, f"Entering Stop #1 station code: {LEAF_A_STATION} (Leaf A fragment)...", step_delay)
    inputs.nth(0).fill(LEAF_A_STATION)

    step_pause(page, f"Entering Stop #2 station code: {LEAF_B_STATION} (Leaf B fragment)...", step_delay)
    inputs.nth(1).fill(LEAF_B_STATION)

    step_pause(page, "Clicking 'Create Route' to commit across Central, Leaf A, and Leaf B...", step_delay)
    with page.expect_response(
        lambda resp: resp.url.endswith("/api/routes") and resp.request.method == "POST",
        timeout=30000,
    ) as resp_info:
        page.get_by_role("button", name="Create Route").click()

    resp = resp_info.value
    if resp.status != 201:
        raise RuntimeError(f"Creating test route failed with HTTP {resp.status}: {resp.text()}")

    payload = resp.json()
    rdt_id = int(payload["data"]["rdt_id"])
    page.get_by_text(f"Route {rdt_id} created.").wait_for(state="visible", timeout=10000)
    page.screenshot(path=str(screenshot_path), full_page=True)
    ok(f"Created test route #{rdt_id} with stops {LEAF_A_STATION} and {LEAF_B_STATION} (saved {screenshot_path.name}).")
    step_pause(page, f"Showing confirmation for route #{rdt_id} in Chrome...", step_delay)

    # Resolve the two stop IDs from GET /api/routes on central
    status, routes_resp = http_json(f"{central_url.rstrip('/')}/api/routes", timeout=15.0)
    if status != 200:
        raise RuntimeError(f"Could not fetch routes from Central (HTTP {status}).")

    route = next((r for r in routes_resp.get("data", []) if r["rdt_id"] == rdt_id), None)
    if not route:
        raise RuntimeError(f"Newly created route #{rdt_id} was not found on Central.")

    stop_a = next(s["stop_id"] for s in route["stops"] if s["station_code"] == LEAF_A_STATION)
    stop_b = next(s["stop_id"] for s in route["stops"] if s["station_code"] == LEAF_B_STATION)
    info(f"Stop IDs: {LEAF_A_STATION} -> stop #{stop_a} (Leaf A), {LEAF_B_STATION} -> stop #{stop_b} (Leaf B).")
    return rdt_id, int(stop_a), int(stop_b)


def edit_stop_time_via_ui(
    page: Page,
    node_label: str,
    node_url: str,
    rdt_id: int,
    stop_id: int,
    station_code: str,
    arrival_input: str,
    departure_input: str,
    screenshot_path: Path,
    step_delay: float,
) -> tuple[int, dict[str, Any]]:
    """Open Edit Route Time on node_url, set arrival & departure, and return the PUT response."""
    step_pause(page, f"Opening Edit Route Time page on {node_label}...", step_delay * 0.5)
    page.goto(f"{node_url.rstrip('/')}/#edit-route-time", wait_until="networkidle")
    page.locator("h1", has_text="Edit Route Time").wait_for(state="visible", timeout=15000)

    route_input = page.locator("#edit-time-route")
    route_input.wait_for(state="visible", timeout=15000)
    page.wait_for_function(
        "() => !document.querySelector('#edit-time-route')?.disabled",
        timeout=30000,
    )
    step_pause(page, f"Entering route ID #{rdt_id}...", step_delay)
    route_input.fill(str(rdt_id))

    stop_select = page.locator("#edit-time-stop")
    page.wait_for_function(
        "() => !document.querySelector('#edit-time-stop')?.disabled",
        timeout=15000,
    )
    step_pause(page, f"Selecting stop #{stop_id} ({station_code})...", step_delay)
    stop_select.select_option(str(stop_id))

    step_pause(page, f"Setting arrival time to {arrival_input.replace('T', ' ')}...", step_delay)
    page.locator('input[name="arrival"]').fill(arrival_input)

    step_pause(page, f"Setting departure time to {departure_input.replace('T', ' ')}...", step_delay)
    page.locator('input[name="departure"]').fill(departure_input)

    step_pause(page, "Clicking 'Save Arrival and Departure Time' to open confirmation dialog...", step_delay)
    page.get_by_role("button", name="Save Arrival and Departure Time").click()
    page.get_by_role("heading", name="Are you sure?").wait_for(state="visible", timeout=10000)

    step_pause(page, "Confirming 'I'm sure' to execute the distributed 2PC write...", step_delay)
    with page.expect_response(
        lambda resp: f"/api/stops/{stop_id}" in resp.url and resp.request.method == "PUT",
        timeout=30000,
    ) as resp_info:
        page.get_by_role("button", name="I'm sure").click()

    resp = resp_info.value
    try:
        body = resp.json()
    except Exception:
        body = {"raw": resp.text()}

    page.wait_for_timeout(800)
    page.screenshot(path=str(screenshot_path), full_page=True)

    decision = body.get("decision", "unknown")
    gid = body.get("gid", "-")
    info(f"2PC result (HTTP {resp.status}): decision={decision}, transaction={gid}")
    info(f"  Active participants : {fmt_sites(body.get('participants'))}")
    info(f"  Skipped (down)      : {fmt_sites(body.get('down'))}")
    info(f"  Screenshot saved    : {screenshot_path.name}")
    step_pause(page, f"Showing saved stop #{stop_id} ({station_code}) on {node_label} in Chrome...", step_delay)
    return resp.status, body


def view_route_in_ui(
    page: Page,
    node_label: str,
    node_url: str,
    rdt_id: int,
    screenshot_path: Path,
    step_delay: float,
) -> None:
    """Open Route Info on node_url, search for rdt_id, expand it, and take a screenshot."""
    step_pause(page, f"Opening Route Information on {node_label}...", step_delay * 0.5)
    page.goto(f"{node_url.rstrip('/')}/#route-info", wait_until="networkidle")
    page.locator("h1", has_text="Route Information").wait_for(state="visible", timeout=15000)

    step_pause(page, f"Searching for route #{rdt_id} on {node_label}...", step_delay)
    search_input = page.locator('input[type="search"]')
    search_input.fill(str(rdt_id))

    route_btn = page.get_by_role("button", name=str(rdt_id), exact=True)
    route_btn.wait_for(state="visible", timeout=20000)
    step_pause(page, f"Expanding route #{rdt_id} to inspect caught-up stop times...", step_delay)
    route_btn.click()
    page.wait_for_timeout(500)
    page.screenshot(path=str(screenshot_path), full_page=True)
    ok(f"Route #{rdt_id} is visible in {node_label}'s UI (saved {screenshot_path.name}).")
    step_pause(page, f"Showing expanded route #{rdt_id} on {node_label} in Chrome...", step_delay)


def cleanup_stops(central_url: str, stop_ids: list[int]) -> None:
    banner("CLEANUP: Removing temporary test stops")
    for sid in stop_ids:
        status, body = http_json(f"{central_url.rstrip('/')}/api/stops/{sid}", method="DELETE", timeout=15.0)
        if status == 200:
            ok(f"Deleted temporary stop #{sid} across all nodes.")
        else:
            warn(f"Could not delete stop #{sid} (HTTP {status}: {body.get('error', body)}).")


def write_report(out_dir: Path, results: list[CaseResult], meta: dict[str, Any]) -> None:
    md_path = out_dir / "report.md"

    lines = [
        "# Railway Deployment Test Report (Failure & Recovery)",
        "",
        f"- **Timestamp (UTC):** {meta['timestamp']}",
        f"- **Central:** `{meta['central']}`",
        f"- **Child 1 (Leaf A):** `{meta['child1']}`",
        f"- **Child 2 (Leaf B):** `{meta['child2']}`",
        f"- **Test Route ID:** `{meta.get('rdt_id')}` (stop_A=`{meta.get('stop_a')}`, stop_B=`{meta.get('stop_b')}`)",
        "",
        "| Case | Title | Result | Details | Screenshot |",
        "| --- | --- | --- | --- | --- |",
    ]
    for r in results:
        status_str = "PASS" if r.passed else "FAIL"
        shot = f"`{r.screenshot}`" if r.screenshot else "-"
        details = r.details.replace("\n", " ")
        lines.append(f"| {r.case_id} | {r.title} | **{status_str}** | {details} | {shot} |")

    lines.append("")
    lines.append("## Captured 2PC / Health Traces")
    lines.append("")
    for r in results:
        lines.append(f"### {r.case_id}: {r.title}")
        lines.append("```json")
        lines.append(json.dumps(r.trace, indent=2))
        lines.append("```")
        lines.append("")

    md_path.write_text("\n".join(lines), encoding="utf-8")
    ok(f"Saved Markdown report: {md_path}")


def launch_chromium(p: Playwright) -> Browser:
    launch_opts: dict[str, Any] = {"headless": False, "slow_mo": 250}
    try:
        return p.chromium.launch(**launch_opts)
    except PlaywrightError as exc:
        if "Executable doesn't exist" not in str(exc):
            raise
        cache_dir = Path.home() / ".cache" / "ms-playwright"
        candidates = sorted(cache_dir.glob("chromium-*/chrome-linux*/chrome"), reverse=True)
        if not candidates:
            raise
        exe = candidates[0]
        info(f"Using cached Chromium binary: {exe}")
        return p.chromium.launch(**launch_opts, executable_path=str(exe))


def main() -> int:
    parser = argparse.ArgumentParser(
        description="Semi-automated Playwright runner for the 4 failure & recovery test cases on Railway."
    )
    parser.add_argument("--central", default=DEFAULT_CENTRAL, help="web-central base URL")
    parser.add_argument("--child1", default=DEFAULT_CHILD1, help="web-child1 (Leaf A) base URL")
    parser.add_argument("--child2", default=DEFAULT_CHILD2, help="web-child2 (Leaf B) base URL")
    parser.add_argument(
        "--step-delay",
        type=float,
        default=2.0,
        help="Seconds to pause between narrated UI steps (default: 2.0)",
    )
    parser.add_argument(
        "--out-dir",
        type=Path,
        default=None,
        help="Directory for screenshots and reports (default: scripts/deploy_test_evidence/<timestamp>)",
    )
    args = parser.parse_args()

    ts = datetime.now(timezone.utc).strftime("%Y%m%d_%H%M%S")
    script_dir = Path(__file__).resolve().parent
    out_dir: Path = args.out_dir or (script_dir / "deploy_test_evidence" / ts)
    out_dir.mkdir(parents=True, exist_ok=True)

    meta: dict[str, Any] = {
        "timestamp": datetime.now(timezone.utc).isoformat(),
        "central": args.central,
        "child1": args.child1,
        "child2": args.child2,
    }
    results: list[CaseResult] = []
    created_stops: list[int] = []

    banner("PRE-FLIGHT: Checking health of all 3 Railway nodes")
    nodes_to_check = [
        ("Central (web-central)", args.central),
        ("Leaf A  (web-child1) ", args.child1),
        ("Leaf B  (web-child2) ", args.child2),
    ]
    for label, url in nodes_to_check:
        status, body = check_health(url)
        state = fmt_health(status, body)
        if status == 200 and body.get("caught_up"):
            ok(f"{label} : {state}")
        else:
            warn(f"{label} : {state}")
            print(
                f"\n  ERROR: {label.strip()} is not healthy. Make sure all 3 nodes are online before starting.",
                file=sys.stderr,
            )
            return 1

    with sync_playwright() as p:
        browser = launch_chromium(p)
        context = browser.new_context(viewport={"width": 1280, "height": 900})
        page = context.new_page()

        try:
            # ------------------------------------------------------------------
            # SETUP
            # ------------------------------------------------------------------
            banner("SETUP: Creating a fresh 2-stop test route (AC on Leaf A, ZZS on Leaf B)")
            rdt_id, stop_a, stop_b = create_test_route_via_ui(
                page, args.central, out_dir / "00_setup_route_created.png", args.step_delay
            )
            meta["rdt_id"] = rdt_id
            meta["stop_a"] = stop_a
            meta["stop_b"] = stop_b
            created_stops = [stop_a, stop_b]

            # Sanity-check initial placement on leaves
            st_a, _ = fetch_local_stop(args.child1, stop_a)
            st_b, _ = fetch_local_stop(args.child2, stop_b)
            if st_a != 200 or st_b != 200:
                raise RuntimeError(
                    f"Unexpected fragment placement (child1={st_a}, child2={st_b}). "
                    f"Check s0 relative to {LEAF_A_STATION} and {LEAF_B_STATION}."
                )
            ok(f"Confirmed fragment placement: {LEAF_A_STATION} is on Leaf A, {LEAF_B_STATION} is on Leaf B.")

            # ------------------------------------------------------------------
            # CASE 1: Failure writing to Central from Leaf A (web-child1)
            # ------------------------------------------------------------------
            banner("CASE 1: Central goes down; write on Leaf A (web-child1)")
            prompt_until_down("Central", "`web-central` and `db-central`", args.central)

            shot1 = out_dir / "01_case1_child1_write_central_down.png"
            c1_status, c1_body = edit_stop_time_via_ui(
                page,
                "Leaf A (web-child1)",
                args.child1,
                rdt_id,
                stop_a,
                LEAF_A_STATION,
                STOP_A_ARRIVAL_INPUT,
                STOP_A_DEPARTURE_INPUT,
                shot1,
                args.step_delay,
            )
            local_a_status, local_a_row = fetch_local_stop(args.child1, stop_a)
            c1_pass = (
                c1_status == 200
                and c1_body.get("decision") == "commit"
                and "site1" in (c1_body.get("down") or [])
                and "site2" in (c1_body.get("participants") or [])
                and local_a_status == 200
                and local_a_row.get("arrival_time") == STOP_A_ARRIVAL_ISO
                and local_a_row.get("departure_time") == STOP_A_DEPARTURE_ISO
            )
            c1_summary = (
                f"Committed on {fmt_sites(c1_body.get('participants'))} while {fmt_sites(c1_body.get('down'))} was down"
                if c1_pass
                else f"Unexpected response (HTTP {c1_status}, decision={c1_body.get('decision')})"
            )
            results.append(
                CaseResult(
                    case_id="Case 1",
                    title="Write on Leaf A while Central is down",
                    passed=c1_pass,
                    details=c1_summary,
                    trace={"put_response": c1_body, "child1_local_row": local_a_row},
                    screenshot=shot1.name,
                )
            )
            print_result("Case 1", c1_pass, c1_summary)

            # ------------------------------------------------------------------
            # CASE 2: Central recovers and catches up
            # ------------------------------------------------------------------
            banner("CASE 2: Central recovers and catches up Leaf A's write")
            c2_health_log = prompt_and_wait_healthy(
                "Central", "`db-central` and `web-central`", args.central
            )

            central_a_status, central_a_row = fetch_local_stop(args.central, stop_a)
            shot2 = out_dir / "02_case2_central_recovered.png"
            view_route_in_ui(page, "Central (web-central)", args.central, rdt_id, shot2, args.step_delay)

            c2_pass = (
                central_a_status == 200
                and central_a_row.get("arrival_time") == STOP_A_ARRIVAL_ISO
                and central_a_row.get("departure_time") == STOP_A_DEPARTURE_ISO
            )
            c2_summary = (
                f"Central's local DB has arrival {fmt_time(central_a_row.get('arrival_time'))}, "
                f"departure {fmt_time(central_a_row.get('departure_time'))}"
            )
            results.append(
                CaseResult(
                    case_id="Case 2",
                    title="Central recovers and catches up Leaf A's write",
                    passed=c2_pass,
                    details=c2_summary,
                    trace={"health_transitions": c2_health_log, "central_local_row": central_a_row},
                    screenshot=shot2.name,
                )
            )
            print_result("Case 2", c2_pass, c2_summary)

            # ------------------------------------------------------------------
            # CASE 3: Failure writing to Leaf B (web-child2) from Central
            # ------------------------------------------------------------------
            banner("CASE 3: Leaf B goes down; write on Central (web-central)")
            prompt_until_down("Leaf B", "`web-child2` and `db-child2`", args.child2)

            shot3 = out_dir / "03_case3_central_write_child2_down.png"
            c3_status, c3_body = edit_stop_time_via_ui(
                page,
                "Central (web-central)",
                args.central,
                rdt_id,
                stop_b,
                LEAF_B_STATION,
                STOP_B_ARRIVAL_INPUT,
                STOP_B_DEPARTURE_INPUT,
                shot3,
                args.step_delay,
            )
            local_c_status, local_c_row = fetch_local_stop(args.central, stop_b)
            c3_pass = (
                c3_status == 200
                and c3_body.get("decision") == "commit"
                and "site3" in (c3_body.get("down") or [])
                and "site1" in (c3_body.get("participants") or [])
                and local_c_status == 200
                and local_c_row.get("arrival_time") == STOP_B_ARRIVAL_ISO
                and local_c_row.get("departure_time") == STOP_B_DEPARTURE_ISO
            )
            c3_summary = (
                f"Committed on {fmt_sites(c3_body.get('participants'))} while {fmt_sites(c3_body.get('down'))} was down"
                if c3_pass
                else f"Unexpected response (HTTP {c3_status}, decision={c3_body.get('decision')})"
            )
            results.append(
                CaseResult(
                    case_id="Case 3",
                    title="Write on Central while Leaf B is down",
                    passed=c3_pass,
                    details=c3_summary,
                    trace={"put_response": c3_body, "central_local_row": local_c_row},
                    screenshot=shot3.name,
                )
            )
            print_result("Case 3", c3_pass, c3_summary)

            # ------------------------------------------------------------------
            # CASE 4: Leaf B recovers and catches up
            # ------------------------------------------------------------------
            banner("CASE 4: Leaf B recovers and catches up Central's write")
            c4_health_log = prompt_and_wait_healthy(
                "Leaf B", "`db-child2` and `web-child2`", args.child2
            )

            child2_b_status, child2_b_row = fetch_local_stop(args.child2, stop_b)
            shot4 = out_dir / "04_case4_child2_recovered.png"
            view_route_in_ui(page, "Leaf B (web-child2)", args.child2, rdt_id, shot4, args.step_delay)

            c4_pass = (
                child2_b_status == 200
                and child2_b_row.get("arrival_time") == STOP_B_ARRIVAL_ISO
                and child2_b_row.get("departure_time") == STOP_B_DEPARTURE_ISO
            )
            c4_summary = (
                f"Leaf B's local DB has arrival {fmt_time(child2_b_row.get('arrival_time'))}, "
                f"departure {fmt_time(child2_b_row.get('departure_time'))}"
            )
            results.append(
                CaseResult(
                    case_id="Case 4",
                    title="Leaf B recovers and catches up Central's write",
                    passed=c4_pass,
                    details=c4_summary,
                    trace={"health_transitions": c4_health_log, "child2_local_row": child2_b_row},
                    screenshot=shot4.name,
                )
            )
            print_result("Case 4", c4_pass, c4_summary)

        finally:
            browser.close()
            if created_stops:
                st, _ = check_health(args.central)
                if st == 200:
                    cleanup_stops(args.central, created_stops)
                else:
                    warn(
                        f"Skipped cleanup because Central is offline (leftover stop IDs: {created_stops})."
                    )
            if results:
                write_report(out_dir, results, meta)

    banner("FINAL SUMMARY")
    all_passed = len(results) == 4 and all(r.passed for r in results)
    for r in results:
        tag = "PASS" if r.passed else "FAIL"
        print(f"  [{tag}] {r.case_id} - {r.title}\n         {r.details}")
    print(f"\n  Overall : {'ALL 4 CASES PASSED' if all_passed else 'SOME CASES FAILED'}")
    print(f"  Evidence: {out_dir}\n", flush=True)
    return 0 if all_passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
