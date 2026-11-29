# How to run ETL

1. Ensure .env contains `DB_PASSWORD`
2. Start docker `docker compose up -d` (all nodes) or just `docker compose up -d node1`
3. Load data to central node `uv run python etl.py run`
	- [uv](https://docs.astral.sh/uv/) installs the dependencies from `pyproject.toml` on first run
	- Note that this uses the default date range set in `etl/config.py`, which is 11/1/2025-11/7/2025. Feel free to edit it in etl/config.py

**To run queries on it:** You have to run psql on the central node, `docker exec -it db-central-node psql -U app -d appdb`
**To run the tests:** `uv run python -m unittest discover tests -v`
**Central node config:** The port number and the container for the central node is listed in `etl/config.py`, based on whats in `docker-compose.yaml`
	- Default port num: 5441
	- Default container: db-central-node