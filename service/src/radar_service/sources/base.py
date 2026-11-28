"""The Source protocol: everything about where scan bytes come from.

Two implementors exist on day one (level2, level3), which is what makes this
abstraction earned rather than speculative. A third source is a new file plus
a registry entry, never an edit to an existing sibling.
"""

from __future__ import annotations

from typing import Protocol, runtime_checkable

from radar_service.model import DecodedScan, ScanRef
from radar_service.sites import Site


@runtime_checkable
class Source(Protocol):
    """Discovery, download, and decode for one NEXRAD product level."""

    name: str
    products: frozenset[str]
    default_product: str

    def latest(self, site: Site, product: str) -> ScanRef | None:
        """The freshest scan for site+product, or None if there is none.

        Raises ServiceError("unsupported") for a product outside this
        source's catalog, and ServiceError("internal") on an S3 failure.
        """
        ...

    def history(self, site: Site, product: str, limit: int) -> list[ScanRef]:
        """The most recent ``limit`` scans, OLDEST FIRST; [] if there are none.

        latest() must equal history(..., 1)[-1]: both implementors derive one
        from the other so a ranking rule cannot drift between them.

        The request path never calls this -- the service serves the freshest
        scan only. It exists for tools that need consecutive volumes, such as
        tools/viewer, which would otherwise reach into a source's private
        listing helper and freeze it into a second contract.
        """
        ...

    def download(self, ref: ScanRef) -> bytes:
        """Fetch the raw bytes ref points at."""
        ...

    def decode(self, raw: bytes, ref: ScanRef) -> DecodedScan:
        """Decode raw bytes into a single-sweep DecodedScan.

        Raises ServiceError("decode_failed") if the bytes cannot be read.
        """
        ...
