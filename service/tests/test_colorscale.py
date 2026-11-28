"""The reflectivity scale must read the way forecasters expect.

Both renderers share RenderStyle's cmap/vmin/vmax, so this pins the scale
once. The failure it guards is subtle and was shipped: NWSRef stretched over
vmin=-20 puts its green band at 0-15 dBZ, underneath the service's own 15 dBZ
clutter floor, so light rain rendered yellow and green never appeared at all.
"""

from __future__ import annotations

import matplotlib.colors as mcolors
import matplotlib.pyplot as plt
import pyart  # type: ignore[import-untyped]  # noqa: F401 - registers "NWSRef"
import pytest

from radar_service.renderers.style import RenderStyle


def _rgb(dbz: float) -> tuple[int, int, int]:
    style = RenderStyle()
    cmap = plt.get_cmap(style.cmap)
    norm = mcolors.Normalize(vmin=style.vmin, vmax=style.vmax)
    r, g, b, _a = cmap(norm(dbz))
    return int(r * 255), int(g * 255), int(b * 255)


@pytest.mark.parametrize("dbz", [20.0, 25.0, 30.0])
def test_light_rain_is_green(dbz: float) -> None:
    """20-30 dBZ is light-to-moderate rain and reads green on every NWS product."""
    r, g, b = _rgb(dbz)
    # r < 120 is what separates green from yellow: yellow carries a HIGH green
    # channel too (#dff100 is rgb(223,241,0)), so "g is large" alone passes on
    # exactly the colour this test exists to reject.
    assert g > 120 and r < 120, f"{dbz} dBZ should be green, got rgb({r},{g},{b})"


@pytest.mark.parametrize("dbz", [35.0, 40.0])
def test_moderate_rain_is_yellow(dbz: float) -> None:
    r, g, b = _rgb(dbz)
    assert r > 180 and g > 140 and b < 100, f"{dbz} dBZ should be yellow, got rgb({r},{g},{b})"


@pytest.mark.parametrize("dbz", [50.0, 55.0])
def test_heavy_cores_are_red(dbz: float) -> None:
    r, g, b = _rgb(dbz)
    assert r > 150 and g < 90, f"{dbz} dBZ should be red, got rgb({r},{g},{b})"
