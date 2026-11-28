"""Drop gates beyond a maximum slant range, once, before rendering.

At the lowest tilt the 0.5-degree beam is roughly 8 km above ground by
400 km, so the far third of a sweep is overwhelmingly anomalous propagation,
ground clutter and biota rather than weather -- and it is most of the gate
count, which means most of a GeoJSON payload.

Applied in the service layer between decode and render, NOT inside a
renderer: `extent_of` is single-sourced so `bbox` describes the same data
extent whichever format is requested, and clipping in one renderer would
silently make that box mean two different things for one scan.
"""

from __future__ import annotations

from typing import Any

import numpy as np

from radar_service.model import DecodedScan


def clip_to_range(scan: DecodedScan, limit_km: float) -> None:
    """Mask every gate farther than ``limit_km`` from the radar, in place.

    In place because the alternative is copying a decoded volume to discard
    part of it. Masking, not deletion: Py-ART's Radar keeps its field arrays
    aligned with gate_longitude/gate_latitude by shape, so dropping columns
    would desynchronize them.
    """
    field: Any = scan.radar.fields[scan.field_name]["data"]
    # radar.range is the slant range of each GATE (one value per column),
    # broadcast across rays.
    ranges_km = np.asarray(scan.radar.range["data"]) / 1000.0
    beyond = np.broadcast_to(ranges_km > limit_km, field.shape)
    # masked_where ORs with any mask the field already carries, so this
    # narrows the valid set and never resurrects a gate the decoder masked.
    # masked_where is unannotated in numpy 2.1.3, the same reason
    # renderers/geojson.py carries this ignore on np.ma.filled.
    scan.radar.fields[scan.field_name]["data"] = np.ma.masked_where(  # type: ignore[no-untyped-call]
        beyond, field
    )
