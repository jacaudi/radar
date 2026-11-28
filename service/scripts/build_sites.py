"""Generate sites.json from stormglass's internal/radar/sites.go.

The Go table stores "the ICAO identifier with the leading character dropped",
which is lossy: 147 sites are K + code, but sixteen have two-character ICAO
prefixes and cannot be derived. Those are enumerated in ICAO_EXCEPTIONS
below. Any site NOT covered by an exception-table entry silently falls
through to the "K" + code guess in icao_for() -- that fallback cannot tell
a right guess from a wrong one, so a missing exception-table entry is a
SILENT wrong ICAO, not a hard failure. See the comment on ICAO_EXCEPTIONS
for the failure mode this caused in practice and how to verify a new site.

Usage:
    uv run python scripts/build_sites.py <path-to-sites.go> <output-json>
"""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path

# Sites whose ICAO is not "K" + code. Verified against the WSR-88D network:
# PA** Alaska, PH** Hawaii, PGUA Guam, TJUA Puerto Rico, RK** South Korea,
# RODN Okinawa.
#
# The "K" + code fallback below cannot detect a WRONG guess: it produces a
# syntactically valid 4-char ICAO for any 3-char code, so a missing entry here
# is silently served as a nonexistent site rather than failing loudly. The
# three overseas DoD sites were caught exactly that way -- KJK/KSG/ODN were
# emitted as KKJK/KKSG/KODN, which are not real. Verification method, for
# anyone adding a site: list the code's prefix in the Level II chunks bucket
# anonymously and confirm objects exist --
#   aws s3 ls --no-sign-request s3://unidata-nexrad-level2-chunks/RKJK/
# RKJK and RKSG return live volumes; KKJK and KKSG are empty. RODN is empty in
# that bucket at the time of writing (Kadena reports Level III but not Level II
# chunks), and is entered here from its published ICAO rather than from bucket
# evidence.
ICAO_EXCEPTIONS: dict[str, str] = {
    "ABC": "PABC",
    "ACG": "PACG",
    "AEC": "PAEC",
    "AHG": "PAHG",
    "AIH": "PAIH",
    "AKC": "PAKC",
    "APD": "PAPD",
    "GUA": "PGUA",
    "HKI": "PHKI",
    "HKM": "PHKM",
    "HMO": "PHMO",
    "HWA": "PHWA",
    "JUA": "TJUA",
    "KJK": "RKJK",
    "KSG": "RKSG",
    "ODN": "RODN",
}

_ROW = re.compile(
    r'^\s*\{"(?P<code>[A-Z]{3})",\s*(?P<lat>-?\d+(?:\.\d+)?),\s*(?P<lon>-?\d+(?:\.\d+)?)\s*\},?\s*$'
)


def icao_for(code: str) -> str:
    """Return the 4-char ICAO for a 3-char site code."""
    if code in ICAO_EXCEPTIONS:
        return ICAO_EXCEPTIONS[code]
    return "K" + code


def parse(go_source: str) -> list[dict[str, object]]:
    sites: list[dict[str, object]] = []
    for line in go_source.splitlines():
        m = _ROW.match(line)
        if m is None:
            continue
        code = m.group("code")
        sites.append(
            {
                "code": code,
                "icao": icao_for(code),
                "lat": float(m.group("lat")),
                "lon": float(m.group("lon")),
            }
        )
    return sites


def main(argv: list[str]) -> int:
    if len(argv) != 3:
        print(__doc__, file=sys.stderr)
        return 2
    go_path, out_path = Path(argv[1]), Path(argv[2])
    sites = parse(go_path.read_text(encoding="utf-8"))

    if not sites:
        raise SystemExit(f"no site rows parsed from {go_path}")
    codes = [str(s["code"]) for s in sites]
    if len(set(codes)) != len(codes):
        raise SystemExit("duplicate site codes in source table")
    for s in sites:
        icao = str(s["icao"])
        if len(icao) != 4:
            raise SystemExit(f"site {s['code']}: derived ICAO {icao!r} is not 4 characters")
    icaos = [str(s["icao"]) for s in sites]
    if len(set(icaos)) != len(icaos):
        raise SystemExit("duplicate ICAOs in generated table -- two sites would collide")
    unused = sorted(set(ICAO_EXCEPTIONS) - set(codes))
    if unused:
        raise SystemExit(f"ICAO_EXCEPTIONS entries not present in source: {unused}")

    sites.sort(key=lambda s: str(s["code"]))
    out_path.write_text(json.dumps(sites, indent=2) + "\n", encoding="utf-8")
    non_k = sum(1 for s in sites if not str(s["icao"]).startswith("K"))
    print(f"wrote {out_path}: {len(sites)} sites, {non_k} non-K ICAOs")
    return 0


if __name__ == "__main__":
    raise SystemExit(main(sys.argv))
