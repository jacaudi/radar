"""WSR-88D site table: the single source of truth for site identity.

Level II is keyed on the 4-char ICAO ("KATX/..."), Level III on the 3-char
code ("TLX_N0B_..."), and the 3-char form is lossy -- thirteen sites have
two-character ICAO prefixes. sites.json carries both columns, and every
lookup here accepts either form.
"""

from __future__ import annotations

import json
import math
from dataclasses import dataclass
from functools import lru_cache
from pathlib import Path

# Earth radius in km, for the haversine distance. Only relative ordering
# matters for nearest(), so the exact value does not affect which site wins.
_EARTH_RADIUS_KM = 6371.0


@dataclass(frozen=True)
class Site:
    """A WSR-88D radar site under both of its identifiers."""

    code: str  # 3-char, e.g. "TLX"
    icao: str  # 4-char, e.g. "KTLX"
    lat: float
    lon: float


def _sites_json_path() -> Path:
    """Locate sites.json.

    In a source checkout it lives at the repository root, so a Go consumer can
    go:embed it. In an installed wheel it is beside this module (see pyproject's
    force-include). Check the packaged location first, then walk up -- otherwise
    an installed service has no site table.
    """
    here = Path(__file__).resolve()
    packaged = here.parent / "sites.json"
    if packaged.is_file():
        return packaged
    for parent in here.parents:
        candidate = parent / "sites.json"
        if candidate.is_file():
            return candidate
    raise FileNotFoundError("sites.json not found in any parent of " + str(here))


@lru_cache(maxsize=1)
def _load() -> tuple[tuple[Site, ...], dict[str, Site]]:
    raw = json.loads(_sites_json_path().read_text(encoding="utf-8"))
    sites = tuple(
        Site(code=r["code"], icao=r["icao"], lat=float(r["lat"]), lon=float(r["lon"])) for r in raw
    )
    if not sites:
        raise ValueError("sites.json is empty")
    index: dict[str, Site] = {}
    for s in sites:
        index[s.code] = s
        index[s.icao] = s
    return sites, index


def all_sites() -> tuple[Site, ...]:
    """Every known site, ordered by 3-char code."""
    return _load()[0]


def resolve(value: str) -> Site | None:
    """Resolve either identifier form, case-insensitively.

    Returns None for anything not in the table. This is the allowlist guard:
    it must run before any value reaches an S3 key builder.
    """
    if not value:
        return None
    return _load()[1].get(value.strip().upper())


def is_valid(value: str) -> bool:
    """Whether value names a known site, in either form."""
    return resolve(value) is not None


def nearest(lat: float, lon: float) -> tuple[Site, float]:
    """The site closest to (lat, lon), with the great-circle distance in km."""
    sites = all_sites()
    best = sites[0]
    best_distance = _haversine_km(lat, lon, best.lat, best.lon)
    for site in sites[1:]:
        distance = _haversine_km(lat, lon, site.lat, site.lon)
        if distance < best_distance:
            best, best_distance = site, distance
    return best, best_distance


def _haversine_km(lat1: float, lon1: float, lat2: float, lon2: float) -> float:
    phi1, phi2 = math.radians(lat1), math.radians(lat2)
    d_phi = math.radians(lat2 - lat1)
    d_lambda = math.radians(lon2 - lon1)
    a = math.sin(d_phi / 2) ** 2 + math.cos(phi1) * math.cos(phi2) * math.sin(d_lambda / 2) ** 2
    return 2 * _EARTH_RADIUS_KM * math.asin(math.sqrt(a))
