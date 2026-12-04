# Railway Deployment Test Report (Failure & Recovery)

- **Timestamp (UTC):** 2026-12-04T09:26:30.162738+00:00
- **Central:** `https://web-central-production-f63a5903.up.railway.app`
- **Child 1 (Leaf A):** `https://web-child1-production.up.railway.app`
- **Child 2 (Leaf B):** `https://web-child2-production.up.railway.app`
- **Test Route ID:** `17130164` (stop_A=`154921420`, stop_B=`154921423`)

| Case | Title | Result | Details | Screenshot |
| --- | --- | --- | --- | --- |
| Case 1 | Write on Leaf A while Central is down | **PASS** | Committed on Leaf A / child1 (site2) while Central (site1) was down | `01_case1_child1_write_central_down.png` |
| Case 2 | Central recovers and catches up Leaf A's write | **PASS** | Central's local DB has arrival 2026-06-01 10:00:00 UTC, departure 2026-06-01 10:05:00 UTC | `02_case2_central_recovered.png` |
| Case 3 | Write on Central while Leaf B is down | **PASS** | Committed on Central (site1) while Leaf B / child2 (site3) was down | `03_case3_central_write_child2_down.png` |
| Case 4 | Leaf B recovers and catches up Central's write | **PASS** | Leaf B's local DB has arrival 2026-06-01 11:00:00 UTC, departure 2026-06-01 11:05:00 UTC | `04_case4_child2_recovered.png` |

## Captured 2PC / Health Traces

### Case 1: Write on Leaf A while Central is down
```json
{
  "put_response": {
    "data": {
      "stop_id": 154921420,
      "rdt_id": 17130164,
      "arrival_time": "2026-06-01T10:00:00Z",
      "departure_time": "2026-06-01T10:05:00Z",
      "station_code": "AC"
    },
    "gid": "site2-3",
    "participants": [
      "site2"
    ],
    "down": [
      "site1"
    ],
    "decision": "commit"
  },
  "child1_local_row": {
    "stop_id": 154921420,
    "rdt_id": 17130164,
    "arrival_time": "2026-06-01T10:00:00Z",
    "departure_time": "2026-06-01T10:05:00Z",
    "station_code": "AC"
  }
}
```

### Case 2: Central recovers and catches up Leaf A's write
```json
{
  "health_transitions": [
    "[09:29:42 UTC] Central: ONLINE (DB up, bootstrapped, caught up)"
  ],
  "central_local_row": {
    "stop_id": 154921420,
    "rdt_id": 17130164,
    "arrival_time": "2026-06-01T10:00:00Z",
    "departure_time": "2026-06-01T10:05:00Z",
    "station_code": "AC"
  }
}
```

### Case 3: Write on Central while Leaf B is down
```json
{
  "put_response": {
    "data": {
      "stop_id": 154921423,
      "rdt_id": 17130164,
      "arrival_time": "2026-06-01T11:00:00Z",
      "departure_time": "2026-06-01T11:05:00Z",
      "station_code": "ZZS"
    },
    "gid": "site1-13",
    "participants": [
      "site1"
    ],
    "down": [
      "site3"
    ],
    "decision": "commit"
  },
  "central_local_row": {
    "stop_id": 154921423,
    "rdt_id": 17130164,
    "arrival_time": "2026-06-01T11:00:00Z",
    "departure_time": "2026-06-01T11:05:00Z",
    "station_code": "ZZS"
  }
}
```

### Case 4: Leaf B recovers and catches up Central's write
```json
{
  "health_transitions": [
    "[09:31:33 UTC] Leaf B: ONLINE (DB up, bootstrapped, caught up)"
  ],
  "child2_local_row": {
    "stop_id": 154921423,
    "rdt_id": 17130164,
    "arrival_time": "2026-06-01T11:00:00Z",
    "departure_time": "2026-06-01T11:05:00Z",
    "station_code": "ZZS"
  }
}
```
