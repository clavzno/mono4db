#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = []
# ///
"""Runner script.

Usage:

    uv run scripts/runner.py
    uv run scripts/runner.py --resetAll  # DELETE every database, reload the original dump

Builds and starts the 6 containers, waits until every node is healthy, checks
the network isolation, then shows the web app logs. Press Ctrl+C to shut
everything down. 

Some remarks on --resetAll:
- The database volumes are kept between runs, unless --resetAll is given.
- The original dump is created by the ETL the first time --resetAll finds none,
and is never overwritten after that.
"""

import argparse
import json
import os
import shutil
import signal
import subprocess
import sys
import time
import urllib.error
import urllib.request
from dataclasses import dataclass
from pathlib import Path

PROJECT_DIR = Path(__file__).resolve().parent.parent
SCHEMA = PROJECT_DIR / "db" / "schema.sql"
HEALTH_TIMEOUT_IN_S = 120
ETL = PROJECT_DIR / "etl" / "etl.py"
DUMP = PROJECT_DIR / "etl" / "data" / "dumps" / "central.dump"


"""
A Node is a dataclass that stores the metadata of a single node. A
Node is not a single Docker container or a Virtual Machine --- as you
may notice Node has web and db, which respectively refer to the web
app container and the database (PostgreSQL) container.

More specific details of the Node dataclass: including but not limited
to behavior, algorithms, implementation are in ../docs/ddbms.md.

Fields:
    - name: str     :: name of the Node, refer to the docs
    - site: str     :: the SITE_ID of this Node
    - web: str      :: a pointer to the web app container.
    - db: str       :: a pointer to the db container.
    - web_port: int :: the port of the web app.
    - db_port: int  :: the port of the db.
"""
@dataclass(frozen=True)
class Node:
    name: str
    site: str
    web: str 
    db: str  
    web_port: int
    db_port: int

"""
The NODES const stores all Node objects used in the script. The
parameters used in the constructor for each Node object must be the
same as what's in the docker-compose.yaml file.

If it fits, perhaps we add a node_config.yaml to avoid having to
change the docker-compose.yaml file and the NODES const every time
something changes.
"""
NODES = [
    Node("C (central)", "site1", "web-central", "db-central-node", 8081, 5441),
    Node("A (leaf)", "site2", "web-child1", "db-child-1", 8082, 5442),
    Node("B (leaf)", "site3", "web-child2", "db-child-2", 8083, 5443),
]


def info(msg: str) -> None:
    print(f"==> {msg}", flush=True)


def fail(msg: str) -> None:
    print(f"error: {msg}", file=sys.stderr, flush=True)
    sys.exit(1)


def compose(*args: str, check: bool = True) -> None:
    cmd = ["docker", "compose", *args]
    print("    $ " + " ".join(cmd), flush=True)
    if subprocess.run(cmd, cwd=PROJECT_DIR).returncode != 0 and check:
        fail(f"`{' '.join(cmd)}` failed; see the output above")


def check_tools() -> None:
    if shutil.which("docker") is None:
        fail("docker is not installed or not on PATH")
    if subprocess.run(["docker", "info"], capture_output=True).returncode != 0:
        fail("cannot talk to the Docker daemon; is Docker running?")
    if subprocess.run(["docker", "compose", "version"], capture_output=True).returncode != 0:
        fail("Docker Compose v2 (`docker compose`) is not available")


def start() -> None:
    info("Building and starting the containers")
    compose("up", "--detach", "--wait", "--build")


def apply_schema() -> None:
    info("Applying db/schema.sql to every database")
    sql = SCHEMA.read_text()
    for n in NODES:
        out = subprocess.run(
            ["docker", "exec", "-i", n.db, "sh", "-c",
             'psql -q -v ON_ERROR_STOP=1 -U "$POSTGRES_USER" -d "$POSTGRES_DB"'],
            input=sql, capture_output=True, text=True,
        )
        if out.returncode != 0:
            fail(f"applying the schema to {n.db} failed:\n{out.stderr}")
        print(f"    {n.db:<16} up to date", flush=True)


def has_rows(node: Node) -> bool:
    out = subprocess.run(
        ["docker", "exec", node.db, "sh", "-c",
         'psql -tA -U "$POSTGRES_USER" -d "$POSTGRES_DB" -c "SELECT EXISTS (SELECT 1 FROM stop)"'],
        capture_output=True, text=True,
    )
    if out.returncode != 0:
        fail(f"checking `stop` on {node.db} failed:\n{out.stderr}")
    return out.stdout.strip() == "t"


def etl(command: str, env: dict[str, str]) -> None:
    cmd = ["uv", "run", "--project", str(ETL.parent), "python", str(ETL), command]
    print("    $ " + " ".join(cmd), flush=True)
    if subprocess.run(cmd, env=env).returncode != 0:
        fail(f"`etl.py {command}` failed; see the output above")


def wipe() -> None:
    info("Deleting every database")
    compose("down", "--volumes", "--remove-orphans")


def create_dump() -> None:
    central = NODES[0]
    info("No saved dump yet: running the ETL to create it (the first download is slow)")
    password = subprocess.run(["docker", "exec", central.db, "printenv", "POSTGRES_PASSWORD"],
                              capture_output=True, text=True, check=True).stdout.strip()
    env = {**os.environ, "DB_PASSWORD": password}
    etl("run", env)
    etl("dump", env)


def reset_central() -> None:
    """Fill the freshly wiped C with the original data."""
    if not DUMP.exists():
        create_dump()
        return
    info("Loading the original dump into C")
    with DUMP.open("rb") as dump:
        out = subprocess.run(
            ["docker", "exec", "-i", NODES[0].db, "sh", "-c",
             'pg_restore -U "$POSTGRES_USER" -d "$POSTGRES_DB" '
             "--data-only --table=stop --single-transaction --exit-on-error"],
            stdin=dump, capture_output=True,
        )
    if out.returncode != 0:
        fail(f"loading the dump failed:\n{out.stderr.decode(errors='replace')}")


def health_details(node: Node) -> tuple[int | None, dict]:
    """Query GET /internal/health and return (http_status, parsed_json)."""
    url = f"http://localhost:{node.web_port}/internal/health"
    try:
        with urllib.request.urlopen(url, timeout=3) as resp:
            return resp.status, json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        try:
            body = json.loads(e.read() or b"{}")
        except json.JSONDecodeError:
            body = {}
        return e.code, body
    except (urllib.error.URLError, ConnectionError, TimeoutError, json.JSONDecodeError):
        return None, {}


def health(node: Node) -> int | None:
    status, _ = health_details(node)
    return status


def wait_db_ready() -> dict[str, bool]:
    """Wait until every web app responds and its DB is up; return bootstrapped flags."""
    info("Waiting for every web app to reach its database")
    deadline = time.monotonic() + HEALTH_TIMEOUT_IN_S
    pending = list(NODES)
    bootstrapped: dict[str, bool] = {}
    while pending and time.monotonic() < deadline:
        for n in list(pending):
            status, body = health_details(n)
            if status in (200, 503) and body.get("db") == "up":
                bootstrapped[n.site] = bool(body.get("bootstrapped", False))
                pending.remove(n)
        if pending:
            time.sleep(2)
    if pending:
        for n in pending:
            status, body = health_details(n)
            print(f"    {n.name:<12} NOT ready (status={status}, body={body})")
        fail(f"some nodes could not reach their database after {HEALTH_TIMEOUT_IN_S}s")
    return bootstrapped


def bootstrap_cluster() -> None:
    """Trigger POST /admin/bootstrap on C and print the fragmentation summary."""
    central = NODES[0]
    info("Running initial fragmentation (POST /admin/bootstrap on C)")
    req = urllib.request.Request(
        f"http://localhost:{central.web_port}/admin/bootstrap",
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=600) as resp:
            body = json.loads(resp.read() or b"{}")
    except urllib.error.HTTPError as e:
        detail = e.read().decode(errors="replace")
        fail(f"bootstrap failed (HTTP {e.code}): {detail}")
    except (urllib.error.URLError, ConnectionError, TimeoutError, json.JSONDecodeError) as e:
        fail(f"bootstrap failed: {e}")
    print(
        f"    s0={body.get('s0')!r}, id_base={body.get('id_base')}, "
        f"rows_a={body.get('rows_a')}, rows_b={body.get('rows_b')}",
        flush=True,
    )


def wait_healthy() -> None:
    info("Waiting for every node to report healthy")
    deadline = time.monotonic() + HEALTH_TIMEOUT_IN_S
    pending = list(NODES)
    while pending and time.monotonic() < deadline:
        for n in [n for n in pending if health(n) == 200]:
            print(f"    {n.name:<12} healthy", flush=True)
            pending.remove(n)
        if pending:
            time.sleep(2)
    if pending:
        for n in pending:
            print(f"    {n.name:<12} NOT healthy (status={health(n)})")
        fail(f"some nodes were not healthy after {HEALTH_TIMEOUT_IN_S}s")


def can_reach(container: str, host: str, port: int) -> bool:
    cmd = ["docker", "run", "--rm", "--network", f"container:{container}",
           "busybox", "nc", "-z", "-w", "2", host, str(port)]
    return subprocess.run(cmd, capture_output=True).returncode == 0


def check_network() -> None:
    info("Checking network isolation")
    subprocess.run(["docker", "pull", "-q", "busybox"], capture_output=True)
    problems = []
    for node in NODES:
        for other in NODES:
            own = other is node
            if can_reach(node.web, other.db, 5432) != own:
                problems.append(f"{node.web} -> {other.db} should be {'reachable' if own else 'blocked'}")
            if not own and not can_reach(node.web, other.web, 8000):
                problems.append(f"{node.web} -> {other.web} should be reachable")
    if problems:
        print("\n".join(f"    {p}" for p in problems))
        fail("the network layout does not match docs/ddbms.md (Initialization)")
    print("    each web app reaches only its own database, and all web apps reach each other")


def summary() -> None:
    info("The DDBMS is up")
    print(f"    {'Node':<12} {'Site':<6} {'Web app':<24} Database")
    for n in NODES:
        print(f"    {n.name:<12} {n.site:<6} {f'http://localhost:{n.web_port}':<24} {n.db} (localhost:{n.db_port})")
    print("\n    Showing web app logs. Press Ctrl+C to shut everything down.\n", flush=True)


def follow_logs_until_interrupted() -> None:
    logs = subprocess.Popen(
        ["docker", "compose", "logs", "--follow", "--tail", "20", "webapp-1", "webapp-2", "webapp-3"],
        cwd=PROJECT_DIR,
    )
    try:
        logs.wait()
    except KeyboardInterrupt:
        pass
    finally:
        logs.terminate()


def shutdown() -> None:
    for sig in (getattr(signal, n) for n in ("SIGINT", "SIGTERM", "SIGHUP") if hasattr(signal, n)):
        signal.signal(sig, signal.SIG_IGN)
    print()
    info("Shutting down (the data is kept for the next run)")
    cmd = ["docker", "compose", "down", "--remove-orphans"]
    print("    $ " + " ".join(cmd), flush=True)
    subprocess.run(cmd, cwd=PROJECT_DIR, start_new_session=True)
    info("Stopped")


def interrupt(*_: object) -> None:
    raise KeyboardInterrupt


def main() -> None:
    parser = argparse.ArgumentParser(description="Run the DDBMS.")
    parser.add_argument("--resetAll", action="store_true",
                        help="DELETE every database, then reload the original dump")
    args = parser.parse_args()

    signal.signal(signal.SIGTERM, interrupt)
    
    if hasattr(signal, "SIGHUP"):
        signal.signal(signal.SIGHUP, interrupt)

    signal.signal(signal.SIGINT, interrupt) 
    signal.signal(signal.SIGTERM, interrupt)

    check_tools()
    try:
        if args.resetAll:
            wipe()
        start()
        apply_schema()
        if args.resetAll:
            reset_central()
        elif not has_rows(NODES[0]):
            info("C has no data; use --resetAll to load it")
        bootstrapped = wait_db_ready()
        if not all(bootstrapped.values()):
            if has_rows(NODES[0]):
                bootstrap_cluster()
                wait_healthy()
            else:
                info("Nodes are not bootstrapped yet (C has no data; use --resetAll to load and bootstrap)")
        else:
            wait_healthy()
        check_network()
        summary()
        follow_logs_until_interrupted()
    except KeyboardInterrupt:
        pass
    except SystemExit:
        info("Startup failed; last web app logs before shutting down:")
        compose("logs", "--tail", "30", "webapp-1", "webapp-2", "webapp-3", check=False)
        raise
    finally:
        shutdown()


if __name__ == "__main__":
    main()
