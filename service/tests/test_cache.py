import threading
from datetime import UTC, datetime

from radar_service.cache import PayloadCache
from radar_service.model import Metadata

WHEN = datetime(2026, 9, 18, 14, 32, 7, tzinfo=UTC)


def _meta(site: str = "TLX") -> Metadata:
    return Metadata(
        site=site,
        icao="K" + site,
        source="l2",
        product="base_reflectivity",
        requested_product="base_reflectivity",
        fmt="png",
        scan_time=WHEN,
        elevation_deg=0.48,
        vcp=35,
        bbox=None,
        data_age_seconds=1.0,
        complete=True,
        service_version="test",
    )


def test_miss_returns_none() -> None:
    assert PayloadCache(max_bytes=1000, max_entries=10).get("nope") is None


def test_round_trip() -> None:
    cache = PayloadCache(max_bytes=1000, max_entries=10)
    cache.set("k", b"12345", _meta())
    got = cache.get("k")
    assert got is not None
    payload, meta = got
    assert payload == b"12345"
    assert meta.site == "TLX"


def test_evicts_on_the_byte_budget_not_the_entry_count() -> None:
    cache = PayloadCache(max_bytes=100, max_entries=1000)
    cache.set("a", b"x" * 60, _meta("ATX"))
    cache.set("b", b"y" * 60, _meta("BOX"))
    assert cache.get("a") is None, "oldest entry should be evicted by bytes"
    assert cache.get("b") is not None
    assert cache.current_bytes <= 100


def test_evicts_on_the_entry_cap_too() -> None:
    cache = PayloadCache(max_bytes=10_000, max_entries=2)
    cache.set("a", b"1", _meta())
    cache.set("b", b"2", _meta())
    cache.set("c", b"3", _meta())
    assert cache.entry_count == 2
    assert cache.get("a") is None


def test_lru_order_a_read_protects_an_entry() -> None:
    cache = PayloadCache(max_bytes=10_000, max_entries=2)
    cache.set("a", b"1", _meta())
    cache.set("b", b"2", _meta())
    assert cache.get("a") is not None  # promotes "a"
    cache.set("c", b"3", _meta())
    assert cache.get("a") is not None
    assert cache.get("b") is None


def test_a_payload_larger_than_the_whole_budget_is_not_cached() -> None:
    cache = PayloadCache(max_bytes=10, max_entries=10)
    cache.set("big", b"x" * 100, _meta())
    assert cache.get("big") is None
    assert cache.current_bytes == 0


def test_overwriting_a_key_accounts_bytes_correctly() -> None:
    cache = PayloadCache(max_bytes=1000, max_entries=10)
    cache.set("k", b"x" * 100, _meta())
    cache.set("k", b"y" * 10, _meta())
    assert cache.current_bytes == 10
    assert cache.entry_count == 1


def test_oversized_overwrite_leaves_existing_entry_untouched() -> None:
    # Rejecting an oversized payload must not corrupt accounting or evict a
    # previously-valid cached entry for the same key -- a failed write is a
    # no-op, not an eviction.
    cache = PayloadCache(max_bytes=100, max_entries=10)
    cache.set("k", b"x" * 10, _meta())
    cache.set("k", b"y" * 1000, _meta())  # oversized: must be rejected
    got = cache.get("k")
    assert got is not None
    assert got[0] == b"x" * 10
    assert cache.current_bytes == 10
    assert cache.entry_count == 1


def test_accounting_invariant_holds_across_a_mixed_sequence() -> None:
    # current_bytes must equal the sum of stored payload sizes, and
    # entry_count the number of stored keys, after every step -- not just
    # after a clean append-only sequence.
    cache = PayloadCache(max_bytes=100, max_entries=3)
    cache.set("a", b"x" * 30, _meta("A"))
    cache.set("b", b"y" * 30, _meta("B"))
    cache.set("c", b"z" * 30, _meta("C"))
    assert cache.current_bytes == 90
    assert cache.entry_count == 3

    cache.get("a")  # promotes "a" to most-recently-used
    cache.set("d", b"w" * 30, _meta("D"))  # evicts LRU ("b"), not "a"
    assert cache.current_bytes == 90
    assert cache.entry_count == 3
    assert cache.get("b") is None
    assert cache.get("a") is not None

    cache.set("d", b"v" * 5, _meta("D"))  # overwrite: shrinks by 25 bytes
    assert cache.current_bytes == 65
    assert cache.entry_count == 3

    cache.set("d", b"u" * 1000, _meta("D"))  # oversized: rejected, no-op
    assert cache.current_bytes == 65
    assert cache.entry_count == 3
    got = cache.get("d")
    assert got is not None
    assert got[0] == b"v" * 5

    cache.clear()
    assert cache.current_bytes == 0
    assert cache.entry_count == 0


def test_clear_empties_everything() -> None:
    cache = PayloadCache(max_bytes=1000, max_entries=10)
    cache.set("k", b"x", _meta())
    cache.clear()
    assert cache.entry_count == 0
    assert cache.current_bytes == 0


def test_concurrent_writers_leave_consistent_accounting() -> None:
    cache = PayloadCache(max_bytes=100_000, max_entries=1000)

    def worker(n: int) -> None:
        for i in range(100):
            cache.set(f"{n}-{i}", b"x" * 10, _meta())

    threads = [threading.Thread(target=worker, args=(n,)) for n in range(8)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()

    assert cache.current_bytes == cache.entry_count * 10
    assert cache.current_bytes <= 100_000
