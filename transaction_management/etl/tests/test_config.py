"""Unit tests for ETL configuration and path helpers."""

import unittest

from etl import config


class TestConfig(unittest.TestCase):
    """Test ETL configuration invariants and path helpers."""

    def test_central_node(self):
        self.assertTrue(config.CENTRAL_URL.startswith("postgresql://"))
        self.assertEqual(config.CENTRAL_CONTAINER, "db-central-node")

    def test_columns_match_schema(self):
        self.assertEqual(
            config.STOP_COLUMNS,
            ["stop_id", "rdt_id", "arrival_time", "departure_time", "station_code"],
        )

    def test_source(self):
        self.assertEqual(config.source_url(2025), "https://blobs.duckdb.org/nl-railway/services-2025.csv.gz")
        self.assertEqual(len(config.SERVICES_COLUMNS), 20)
        self.assertEqual(config.SERVICES_COLUMNS["Stop:RDT-ID"], "BIGINT")

    def test_paths(self):
        self.assertEqual(config.raw_path(2025), config.RAW_DIR / "services-2025.csv.gz")
        self.assertEqual(
            config.staged_path(2025, "2025-01-01", "2025-01-07"),
            config.STAGING_DIR / "stop-2025-2025-01-01_2025-01-07.parquet",
        )
        self.assertEqual(
            config.clean_path(2025, "2025-01-01", "2025-01-07"),
            config.CLEAN_DIR / "stop-2025-2025-01-01_2025-01-07.parquet",
        )


if __name__ == "__main__":
    unittest.main()