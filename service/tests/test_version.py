from radar_service.version import VERSION


def test_version_defaults_to_development() -> None:
    assert VERSION == "development"


def test_version_is_a_string() -> None:
    assert isinstance(VERSION, str)
    assert VERSION
