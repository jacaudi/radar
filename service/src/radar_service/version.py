"""Service version, injected at build time."""

import os

VERSION: str = os.environ.get("RADAR_SERVICE_VERSION", "development")
