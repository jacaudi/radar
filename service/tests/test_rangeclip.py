"""Gates beyond RANGE_LIMIT_KM must not reach a renderer.

At 400 km the 0.5-degree beam is ~8 km above ground: what it returns is
overwhelmingly anomalous propagation, ground clutter and biota, not weather.
Clipping happens once, between decode and render, so both formats describe
the same data and `bbox` keeps meaning one thing per scan.
"""

from __future__ import annotations

import gzip
from datetime import UTC, datetime
from pathlib import Path

import numpy as np
import pytest

from radar_service.model import DecodedScan, ScanRef
from radar_service.rangeclip import clip_to_range
from radar_service.sites import resolve

FIXTURES = Path(__file__).parent / "fixtures"
ATX = resolve("ATX")
assert ATX is not None
WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


@pytest.fixture
def l2_scan() -> DecodedScan:
    from radar_service.sources.level2 import Level2Source

    raw = gzip.decompress((FIXTURES / "KATX_test.ar2v.gz").read_bytes())
    ref = ScanRef(
        source="l2",
        site=ATX,
        product="base_reflectivity",
        requested_product="base_reflectivity",
        identity="20260918-143000",
        scan_time=WHEN,
        uploaded_at=WHEN,
        complete=True,
        locator=("k",),
    )
    return Level2Source(bucket="b", region="us-east-1", client=object()).decode(raw, ref)


def _finite_gate_ranges_km(scan: DecodedScan) -> np.ndarray:
    """Slant range of every gate that still carries a finite value."""
    values = np.ma.filled(scan.radar.fields[scan.field_name]["data"], np.nan)
    ranges_km = np.asarray(scan.radar.range["data"]) / 1000.0
    grid = np.broadcast_to(ranges_km, values.shape)
    return grid[np.isfinite(values)]


def test_gates_beyond_the_limit_are_dropped(l2_scan: DecodedScan) -> None:
    before = _finite_gate_ranges_km(l2_scan)
    assert before.max() > 100.0, "fixture must carry gates past the clip distance"

    clip_to_range(l2_scan, 100.0)

    after = _finite_gate_ranges_km(l2_scan)
    assert after.size > 0
    assert after.max() <= 100.0


def test_gates_inside_the_limit_survive(l2_scan: DecodedScan) -> None:
    before = _finite_gate_ranges_km(l2_scan)
    kept_before = int((before <= 100.0).sum())

    clip_to_range(l2_scan, 100.0)

    after = _finite_gate_ranges_km(l2_scan)
    assert after.size == kept_before


def test_a_limit_past_the_sweep_changes_nothing(l2_scan: DecodedScan) -> None:
    before = _finite_gate_ranges_km(l2_scan).size

    clip_to_range(l2_scan, 460.0)

    assert _finite_gate_ranges_km(l2_scan).size == before
