"""Domain errors with stable codes, and their HTTP status mapping.

The code set is closed: every failure the service reports is one of these six.
Error bodies are always {"error": <code>, "detail": <short human string>} and
never carry S3 keys, bucket names, or tracebacks -- the underlying exception is
logged server-side instead.
"""

from __future__ import annotations

from collections.abc import Mapping
from types import MappingProxyType
from typing import Final

# Closed set. Statuses are chosen so that a deterministic failure is never in
# the Go client's retryable set: no_recent_scan is 404 rather than 503
# precisely so a permanently-absent object is not retried four times.
#
# A read-only proxy, not a plain dict: ten modules import this, and "closed"
# has to be enforced rather than asserted in a docstring. A seventh code can
# only be added by editing this literal.
STATUS_FOR_CODE: Final[Mapping[str, int]] = MappingProxyType(
    {
        "unknown_site": 400,
        "unsupported": 400,
        "no_recent_scan": 404,
        "decode_failed": 502,
        "queue_full": 503,
        "internal": 500,
    }
)


class ServiceError(Exception):
    """A failure with a stable code the HTTP layer maps to a status."""

    def __init__(self, code: str, detail: str) -> None:
        if code not in STATUS_FOR_CODE:
            raise ValueError(f"unknown error code: {code!r}")
        # str(self) is the LOG form. The wire body is built from .code and
        # .detail separately -- never from str(self), which would ship the
        # concatenation as the detail.
        super().__init__(f"{code}: {detail}")
        self.code = code
        self.detail = detail

    @property
    def status(self) -> int:
        """The HTTP status for this error's code."""
        return STATUS_FOR_CODE[self.code]
