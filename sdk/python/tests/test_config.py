import pytest

from footman_plugin import Config, ConfigError, env_name


def test_env_name() -> None:
    assert env_name("host") == "FOOTMAN_CONFIG_HOST"
    assert env_name("smtp.host") == "FOOTMAN_CONFIG_SMTP_HOST"
    assert env_name("smtp-host") == "FOOTMAN_CONFIG_SMTP_HOST"


def test_types() -> None:
    c = Config(
        {
            "FOOTMAN_CONFIG_URL": "http://x",
            "FOOTMAN_CONFIG_ON": "true",
            "FOOTMAN_CONFIG_N": "7",
            "FOOTMAN_CONFIG_F": "1.5",
            "FOOTMAN_CONFIG_BOXES": '["Inbox","Sent"]',
        }
    )
    assert c.get("url") == "http://x"
    assert c.get("missing", "d") == "d"
    assert c.get_bool("on") is True
    assert c.get_bool("off", True) is True
    assert c.get_int("n") == 7
    assert c.get_float("f") == 1.5
    assert c.get_list("boxes") == ["Inbox", "Sent"]
    assert c.get_list("none", ["a"]) == ["a"]
    assert c.has("url") and not c.has("nope")


def test_bad_values() -> None:
    c = Config({"FOOTMAN_CONFIG_A": "maybe", "FOOTMAN_CONFIG_B": "x", "FOOTMAN_CONFIG_C": "[1]"})
    with pytest.raises(ConfigError):
        c.get_bool("a")
    with pytest.raises(ConfigError):
        c.get_int("b")
    with pytest.raises(ConfigError):
        c.get_list("c")
    with pytest.raises(ConfigError, match="footman plugin setup"):
        c.require("gone")
