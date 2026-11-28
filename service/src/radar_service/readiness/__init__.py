"""Readiness: every upstream dependency, named, with why it failed.

Split from /health deliberately. /health is liveness -- it touches nothing and
answers in microseconds, and the image's HEALTHCHECK is wired to it. /ready
answers a different question: is this replica fit to receive traffic right now.
It therefore reports sustained queue saturation as not_ready, which is load
shedding, not a fault, and must never be wired to a restart policy.
"""

from radar_service.readiness.model import CheckResult, ReadinessSnapshot
from radar_service.readiness.monitor import ReadinessMonitor

__all__ = ["CheckResult", "ReadinessMonitor", "ReadinessSnapshot"]
