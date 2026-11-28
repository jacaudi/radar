"""Test-suite-wide setup.

MPLBACKEND must be set before any matplotlib import anywhere in the process,
so it is set here at import time rather than in a fixture.
"""

import os

os.environ.setdefault("MPLBACKEND", "Agg")
