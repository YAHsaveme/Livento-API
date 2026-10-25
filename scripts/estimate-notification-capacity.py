"""Offline notification sizing assumptions, not measured Livento capacity."""

import argparse
import json
import math


def estimate(
    deliveries_per_day=200_000_000,
    peak_per_minute=500_000,
    bytes_per_delivery=2_000,
    retention_days=90,
    replicas=3,
    attempts_per_delivery=1.05,
    target_utilization=0.70,
    outage_minutes=10,
    mean_latency_ms=250,
    burst_deliveries=10_000_000,
):
    inputs = dict(locals())
    if any(not math.isfinite(value) or value <= 0 for value in inputs.values()):
        raise ValueError("All assumptions must be finite and positive")
    if attempts_per_delivery < 1 or target_utilization >= 1:
        raise ValueError("Attempts must be >= 1 and utilization must be < 1")
    average = deliveries_per_day / 86_400
    peak = peak_per_minute / 60
    if peak < average:
        raise ValueError("Peak cannot be below daily average")
    capacity = peak * attempts_per_delivery / target_utilization
    effective_capacity = capacity / attempts_per_delivery
    backlog = peak * outage_minutes * 60
    daily_bytes = deliveries_per_day * bytes_per_delivery
    result = {
        "data_origin": "planning_assumptions",
        "is_benchmark": False,
        "unit": "recipient-channel deliveries after fanout; decimal GB/TB",
        "assumptions": inputs,
        "average_deliveries_per_second": average,
        "peak_deliveries_per_second": peak,
        "planned_attempts_per_second": capacity,
        "raw_payload_gb_per_day": daily_bytes / 1e9,
        "raw_retained_payload_tb": daily_bytes * retention_days / 1e12,
        "replicated_payload_tb_before_overhead": daily_bytes
        * retention_days
        * replicas
        / 1e12,
        "outage_backlog_deliveries": backlog,
        "drain_minutes_at_peak_with_retry_factor": backlog
        / (effective_capacity - peak)
        / 60,
        "burst_minutes_at_peak_with_no_other_traffic": burst_deliveries / peak / 60,
        "mean_inflight_requests_at_planned_capacity": capacity * mean_latency_ms / 1000,
        "excluded": [
            "indexes",
            "WAL",
            "queue metadata",
            "backup",
            "attempt/receipt payloads",
            "cost",
            "provider quota validation",
        ],
    }
    if any(
        isinstance(value, (float, int)) and not math.isfinite(value)
        for value in result.values()
    ):
        raise ValueError("Assumptions overflow the supported calculation range")
    return result


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--deliveries-per-day", type=float, default=200_000_000)
    parser.add_argument("--peak-per-minute", type=float, default=500_000)
    parser.add_argument("--bytes-per-delivery", type=float, default=2_000)
    parser.add_argument("--retention-days", type=float, default=90)
    parser.add_argument("--replicas", type=int, default=3)
    parser.add_argument("--attempts-per-delivery", type=float, default=1.05)
    parser.add_argument("--target-utilization", type=float, default=0.70)
    parser.add_argument("--outage-minutes", type=float, default=10)
    parser.add_argument("--mean-latency-ms", type=float, default=250)
    parser.add_argument("--burst-deliveries", type=float, default=10_000_000)
    try:
        result = estimate(**vars(parser.parse_args()))
    except ValueError as error:
        parser.error(str(error))
    print(json.dumps(result, indent=2, allow_nan=False))


if __name__ == "__main__":
    main()
