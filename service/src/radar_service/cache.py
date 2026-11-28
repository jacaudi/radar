"""Byte-budgeted LRU for rendered payloads and their metadata.

Bounding by entry count alone does not work for a cache that holds both small
PNGs and multi-megabyte GeoJSON bodies, so eviction is driven by total bytes
with an entry cap as a secondary bound. Payload and metadata are stored
together so a cache hit can return the same envelope as a fresh render.

This owns its own lock. That is what replaces the global render lock the
original service used purely because its cache was not thread-safe -- renders
themselves run concurrently, bounded by the queue instead.
"""

from __future__ import annotations

import threading
from collections import OrderedDict
from dataclasses import dataclass

from radar_service.model import Metadata


@dataclass
class _Entry:
    payload: bytes
    metadata: Metadata
    size: int


class PayloadCache:
    """Thread-safe LRU bounded by total bytes and by entry count."""

    def __init__(self, *, max_bytes: int, max_entries: int) -> None:
        if max_bytes < 1:
            raise ValueError("max_bytes must be >= 1")
        if max_entries < 1:
            raise ValueError("max_entries must be >= 1")
        self._max_bytes = max_bytes
        self._max_entries = max_entries
        self._entries: OrderedDict[str, _Entry] = OrderedDict()
        self._bytes = 0
        self._lock = threading.Lock()

    @property
    def current_bytes(self) -> int:
        with self._lock:
            return self._bytes

    @property
    def entry_count(self) -> int:
        with self._lock:
            return len(self._entries)

    def get(self, key: str) -> tuple[bytes, Metadata] | None:
        with self._lock:
            entry = self._entries.get(key)
            if entry is None:
                return None
            self._entries.move_to_end(key)
            return entry.payload, entry.metadata

    def set(self, key: str, payload: bytes, metadata: Metadata) -> None:
        size = len(payload)
        with self._lock:
            # A payload that cannot fit even in an empty cache is not cached;
            # caching it would evict everything and still not fit. Rejecting
            # it is a no-op -- it must not touch whatever is already stored
            # under this key, including a previously-cached, still-valid
            # entry for the same key.
            if size > self._max_bytes:
                return

            self._drop(key)
            self._entries[key] = _Entry(payload=payload, metadata=metadata, size=size)
            self._bytes += size

            while self._bytes > self._max_bytes or len(self._entries) > self._max_entries:
                oldest_key, oldest = self._entries.popitem(last=False)
                self._bytes -= oldest.size
                if oldest_key == key:  # pragma: no cover - defensive
                    break

    def clear(self) -> None:
        with self._lock:
            self._entries.clear()
            self._bytes = 0

    def _drop(self, key: str) -> None:
        """Remove key if present. Caller must hold the lock."""
        existing = self._entries.pop(key, None)
        if existing is not None:
            self._bytes -= existing.size
