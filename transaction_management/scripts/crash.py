#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = []
# ///
"""Crash and recover a node of the running cluster.

Usage:

    uv run scripts/crash.py crash C         # kill C's web app
    uv run scripts/crash.py crash C --db    # kill C's web app and database
    uv run scripts/crash.py recover C       # start C and wait until it is healthy

Nodes are C, A and B. Start the cluster with scripts/runner.py first.
See docs/ddbms.md, "Node Crash".
"""

import argparse
import subprocess
import time

from runner import HEALTH_TIMEOUT_IN_S, NODES, Node, fail, health, info

BY_NAME = {n.name.split()[0]: n for n in NODES}


def docker(*args: str) -> None:
    cmd = ["docker", *args]
    print("    $ " + " ".join(cmd), flush=True)
    if subprocess.run(cmd).returncode != 0:
        fail(f"`{' '.join(cmd)}` failed; see the output above")


def crash(node: Node, with_db: bool) -> None:
    info(f"Crashing node {node.name}")
    docker("kill", node.web)
    if with_db:
        docker("kill", node.db)


def recover(node: Node) -> None:
    info(f"Recovering node {node.name}")
    docker("start", node.db)  # does nothing if it is already running
    docker("start", node.web)

    deadline = time.monotonic() + HEALTH_TIMEOUT_IN_S
    while health(node) != 200:
        if time.monotonic() >= deadline:
            fail(f"{node.name} was not healthy after {HEALTH_TIMEOUT_IN_S}s")
        time.sleep(1)
    info(f"Node {node.name} is healthy")


def main() -> None:
    parser = argparse.ArgumentParser(description="Crash and recover a node.")
    parser.add_argument("action", choices=["crash", "recover"])
    parser.add_argument("node", type=str.upper, choices=list(BY_NAME))
    parser.add_argument("--db", action="store_true", help="crash: also kill the database")
    args = parser.parse_args()

    if args.action == "crash":
        crash(BY_NAME[args.node], args.db)
    else:
        recover(BY_NAME[args.node])


if __name__ == "__main__":
    main()
