"""The /ready document's shape."""

from __future__ import annotations

from dataclasses import dataclass, field
from datetime import datetime
from typing import Any, Literal

from radar_service.model import iso_z

CheckKind = Literal["static", "startup", "network", "live"]
CheckStatus = Literal["pass", "fail"]


@dataclass(frozen=True)
class CheckResult:
    """One dependency, its verdict, and enough detail to act on it.

    `detail` is written for a human reading a probe failure at 3am: it names
    the thing that failed and how, not a category. "list
    unidata-nexrad-level2-chunks: connect timeout" beats "s3 unavailable".
    """

    name: str
    kind: CheckKind
    required: bool
    status: CheckStatus
    detail: str
    latency_ms: float
    checked_at: datetime
    # A network result older than 3x its TTL. Reported AND treated as failing:
    # a refresher that has stopped is itself a problem, and a probe that
    # answered from a frozen snapshot would hide it.
    stale: bool = False

    def passing(self) -> bool:
        return self.status == "pass" and not self.stale

    def to_dict(self) -> dict[str, Any]:
        doc: dict[str, Any] = {
            "name": self.name,
            "kind": self.kind,
            "required": self.required,
            "status": self.status,
            "detail": self.detail,
            "latency_ms": self.latency_ms,
            "checked_at": iso_z(self.checked_at),
        }
        # Only when true: a healthy document should not carry a field whose
        # every value is False.
        if self.stale:
            doc["stale"] = True
        return doc


@dataclass(frozen=True)
class ReadinessSnapshot:
    """Every check's latest result, and the verdict they add up to."""

    checks: tuple[CheckResult, ...] = field(default_factory=tuple)

    def is_ready(self) -> bool:
        """Ready when there ARE checks and every REQUIRED one passes.

        Optional checks are reported and ignored for the verdict -- §7.3: a
        Level III outage must not take a Level II-only deployment out of
        rotation.

        The emptiness guard is load-bearing, not defensive padding: `all()`
        over an empty selection is True, so without it a monitor that has
        not evaluated anything yet reports `ready` -- a document asserting
        that nothing is broken because nothing has been looked at. An empty
        document is evidence of ignorance, never of health.
        """
        if not self.checks:
            return False
        return all(c.passing() for c in self.checks if c.required)

    def to_dict(self, version: str) -> dict[str, Any]:
        return {
            "status": "ready" if self.is_ready() else "not_ready",
            "version": version,
            "checks": [c.to_dict() for c in self.checks],
        }
