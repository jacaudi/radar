"""Committed sample data that ships inside the wheel.

It lives here rather than under tests/ because .dockerignore excludes
service/tests/ from the build context, and the smoke_render readiness check
has to run inside the container. Tests read the same file: one copy, so a
fixture the tests trust and a fixture the image ships cannot diverge.
The Level III fixture is the only copy: service/tests reads this same file,
so the one the tests trust and the one the image ships cannot diverge. The
Level II fixture is NOT the only copy -- service/tests/fixtures holds a
separate 8.5 MB archive volume (KATX, VCP 35) that the decode tests use, and
this is a different volume (KTLX, VCP 212, one partial sweep). They can
drift; nothing depends on them matching.

See PROVENANCE.md for where the data came from.
"""

from __future__ import annotations

import pathlib

_HERE = pathlib.Path(__file__).parent


def smoke_fixture_path() -> pathlib.Path:
    """A real Level III N0B product, used by the startup smoke render."""
    path = _HERE / "smoke_l3.nids"
    if not path.is_file():
        raise FileNotFoundError(f"smoke fixture missing from the package: {path}")
    return path


def l2_fixture_path() -> pathlib.Path:
    """Two real Level II chunks, used by the startup Level II decode check.

    Two chunks, not one: the service itself refuses a chunk set holding only
    the -S volume-header chunk, because it decodes to a fraction of a sweep
    or fails outright (sources/level2.py, has_started_only). The fixture has
    to be a shape production actually serves, so it is -S plus the first -I,
    concatenated exactly as Level2Source.download concatenates them.
    """
    path = _HERE / "smoke_l2.bin"
    if not path.is_file():
        raise FileNotFoundError(f"l2 fixture missing from the package: {path}")
    return path
