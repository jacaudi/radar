"""Committed sample data that ships inside the wheel.

It lives here rather than under tests/ because .dockerignore excludes
service/tests/ from the build context, and the smoke_render readiness check
has to run inside the container. Tests read the same file: one copy, so a
fixture the tests trust and a fixture the image ships cannot diverge.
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
