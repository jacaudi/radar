"""Unified NEXRAD Level II / Level III rendering service."""

import os

# The ONE place the process sets its matplotlib backend. Python imports a
# parent package before any submodule, so this runs before pyart, cartopy or
# matplotlib can be imported through any radar_service module -- which is
# what Global Constraint 3 requires. Repeating it in each source and renderer
# module is a contract copy-pasted across siblings: the next sibling either
# duplicates the line or silently depends on an import order nobody stated.
# conftest.py keeps its own copy, because pytest imports it before this.
os.environ.setdefault("MPLBACKEND", "Agg")
