import pytest

from radar_service.errors import STATUS_FOR_CODE, ServiceError


def test_all_six_codes_have_statuses() -> None:
    assert STATUS_FOR_CODE == {
        "unknown_site": 400,
        "unsupported": 400,
        "no_recent_scan": 404,
        "decode_failed": 502,
        "queue_full": 503,
        "internal": 500,
    }


def test_service_error_carries_code_and_detail() -> None:
    err = ServiceError("no_recent_scan", "no Level II volume for KATX")
    assert err.code == "no_recent_scan"
    assert err.detail == "no Level II volume for KATX"


def test_service_error_str_includes_both() -> None:
    err = ServiceError("decode_failed", "bad bytes")
    assert "decode_failed" in str(err)
    assert "bad bytes" in str(err)


def test_service_error_is_an_exception() -> None:
    with pytest.raises(ServiceError):
        raise ServiceError("internal", "boom")


def test_unknown_code_is_rejected() -> None:
    with pytest.raises(ValueError, match="unknown error code"):
        ServiceError("not_a_real_code", "x")
