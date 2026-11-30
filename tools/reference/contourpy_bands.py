"""Write contourpy's corner_mask=True band areas, in index space, for the Go isoband parity test.

Run from service/:

    UV_PYTHON=3.12 UV_PYTHON_INSTALL_DIR=$HOME/.local/share/uv/python \
      uv run --frozen python -I ../tools/reference/contourpy_bands.py

Per reference id, writes `testdata/reference/<id>/contourpy_bands.json`: the gate x ray grid
(REF with the GeoJSON mask as NaN, ray 0 appended when the sweep spans 360 degrees) contoured by
contourpy's serial generator with corner_mask=True at the service's default levels. `area` is the
sum of the signed ring areas (outers counter-clockwise, holes clockwise), in gate x ray units.
"""

from __future__ import annotations

import gzip
import json
from itertools import pairwise
from pathlib import Path
from typing import Any

import contourpy
import numpy as np
from pyart.correct.despeckle import _check_for_360

REF = Path(__file__).resolve().parents[2] / "testdata" / "reference"
LEVELS = [20, 25, 30, 35, 40, 45, 50, 55, 60, 65, 70, 75]
IDS = ["l2-storm", "l2-progress", "tlx-n0b"]
SPANS_DELTA = 5.0


def ring_area(ring: np.ndarray[Any, Any]) -> float:
    x, y = ring[:, 0], ring[:, 1]
    return float(0.5 * np.sum(x * np.roll(y, -1) - np.roll(x, -1) * y))


def bands(rid: str) -> dict[str, Any]:
    meta = json.loads((REF / rid / "decoded.json").read_text())
    nr, ng = meta["nrays"], meta["ngates"]
    ref = (
        np.frombuffer(gzip.open(REF / rid / "ref.f32.gz").read(), "<f4")
        .reshape(nr, ng)
        .astype(float)
    )
    mask = np.frombuffer(gzip.open(REF / rid / "mask_geojson.u8.gz").read(), "u1").reshape(nr, ng)
    ref[mask != 0] = np.nan
    az = np.fromfile(REF / rid / "az.f64", "<f8")
    wrap = bool(_check_for_360(az, SPANS_DELTA))
    if wrap:
        ref = np.vstack([ref, ref[:1]])
    gen = contourpy.contour_generator(
        np.arange(ng, dtype=float),
        np.arange(ref.shape[0], dtype=float),
        np.ma.masked_invalid(ref),
        fill_type="OuterOffset",
        corner_mask=True,
        name="serial",
    )
    out = []
    for lo, hi in pairwise(LEVELS):
        # filled() is lower < z <= upper. The Go port's lowest band also holds z == lower,
        # so move the lowest lower level just below it to match. matplotlib does this only
        # when the data minimum equals the lowest level (_get_lowers_and_uppers,
        # contour.py:956: `if self.zmin == lowers[0]`); with values below it, matplotlib's
        # lowest band leaves z == lower out.
        points, offsets = gen.filled(
            float(np.nextafter(lo, -np.inf)) if lo == LEVELS[0] else lo, hi
        )
        area, polygons = 0.0, 0
        for pts, offs in zip(points, offsets, strict=True):
            polygons += 1
            for a in range(len(offs) - 1):
                area += ring_area(pts[offs[a] : offs[a + 1]])
        out.append({"lower": lo, "upper": hi, "polygons": polygons, "area": area})
    return {"nrays": nr, "ngates": ng, "wrap": wrap, "bands": out}


def main() -> None:
    for rid in IDS:
        path = REF / rid / "contourpy_bands.json"
        path.write_text(json.dumps(bands(rid), indent=1) + "\n")
        print(path)


if __name__ == "__main__":
    main()
