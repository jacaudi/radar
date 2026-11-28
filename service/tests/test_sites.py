import math

import pytest

from radar_service import sites


def test_table_has_163_sites() -> None:
    assert len(sites.all_sites()) == 163


def test_every_site_has_a_four_char_icao() -> None:
    for s in sites.all_sites():
        assert len(s.icao) == 4, s
        assert len(s.code) == 3, s


def test_exactly_sixteen_sites_are_not_k_prefixed() -> None:
    non_k = [s for s in sites.all_sites() if not s.icao.startswith("K")]
    assert len(non_k) == 16
    assert {s.icao for s in non_k} == {
        "PABC",
        "PACG",
        "PAEC",
        "PAHG",
        "PAIH",
        "PAKC",
        "PAPD",
        "PGUA",
        "PHKI",
        "PHKM",
        "PHMO",
        "PHWA",
        "TJUA",
        "RKJK",
        "RKSG",
        "RODN",
    }


@pytest.mark.parametrize(
    ("value", "expected_code", "expected_icao"),
    [
        ("TLX", "TLX", "KTLX"),
        ("tlx", "TLX", "KTLX"),
        ("KTLX", "TLX", "KTLX"),
        ("ktlx", "TLX", "KTLX"),
        ("ATX", "ATX", "KATX"),
        ("KATX", "ATX", "KATX"),
        ("JUA", "JUA", "TJUA"),
        ("TJUA", "JUA", "TJUA"),
        ("GUA", "GUA", "PGUA"),
        ("PGUA", "GUA", "PGUA"),
        ("HWA", "HWA", "PHWA"),
        ("PHWA", "HWA", "PHWA"),
        ("KJK", "KJK", "RKJK"),
        ("RKJK", "KJK", "RKJK"),
        ("rkjk", "KJK", "RKJK"),
        ("ODN", "ODN", "RODN"),
        ("RODN", "ODN", "RODN"),
    ],
)
def test_resolve_accepts_either_form_any_case(
    value: str, expected_code: str, expected_icao: str
) -> None:
    site = sites.resolve(value)
    assert site is not None
    assert site.code == expected_code
    assert site.icao == expected_icao


@pytest.mark.parametrize("value", ["", "XX", "ZZZZ", "NOPE", "../etc/passwd", "TLX/../x"])
def test_resolve_rejects_unknown(value: str) -> None:
    assert sites.resolve(value) is None
    assert sites.is_valid(value) is False


def test_is_valid_accepts_both_forms() -> None:
    assert sites.is_valid("TLX") is True
    assert sites.is_valid("KTLX") is True


def test_nearest_finds_the_closest_site_not_the_famous_one() -> None:
    """Oklahoma City has THREE radars inside 27 km, and KTLX is not the
    closest. Measured against the generated table from (35.47, -97.52):

        CRI (KCRI, the ROC test radar)   26.329 km
        OUN (KOUN)                       26.533 km
        TLX (KTLX)                       26.700 km

    Asserting TLX here would be asserting a plausible-sounding wrong answer.
    """
    site, distance_km = sites.nearest(35.47, -97.52)
    assert site.code == "CRI"
    assert 26.0 < distance_km < 27.0


def test_nearest_is_unambiguous_where_a_radar_stands_alone() -> None:
    """KATX on Puget Sound has no neighbour within 100 km."""
    site, distance_km = sites.nearest(48.0, -122.3)
    assert site.code == "ATX"
    assert distance_km < 50.0


def test_nearest_returns_zero_distance_at_a_site() -> None:
    tlx = sites.resolve("TLX")
    assert tlx is not None
    site, distance_km = sites.nearest(tlx.lat, tlx.lon)
    assert site.code == "TLX"
    assert math.isclose(distance_km, 0.0, abs_tol=1e-6)
