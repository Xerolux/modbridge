"""Regression tests against a genuine Home Assistant.

The integration is set up by a real Home Assistant core so that config entry
setup, entity registration and the device registries run through the same
framework code as on a user's installation. Only the ModBridge HTTP API is
replaced: the client's calls are answered from this file.

Run with a Home Assistant runtime installed (see requirements_test.txt):

    python -m pytest tests/
"""

from __future__ import annotations

import shutil
from collections.abc import AsyncIterator
from pathlib import Path
from typing import Any
from unittest.mock import AsyncMock, MagicMock

import pytest
from homeassistant import loader
from homeassistant.config_entries import SOURCE_USER, ConfigEntries, ConfigEntry
from homeassistant.core import HomeAssistant, State
from homeassistant.helpers import device_registry as dr
from homeassistant.helpers import entity, frame, translation
from homeassistant.helpers import entity_registry as er

from custom_components.modbridge.api import ModBridgeClient
from custom_components.modbridge.const import (
    CONF_HOST,
    CONF_PASSWORD,
    CONF_PORT,
    CONF_USE_TLS,
    CONF_USERNAME,
    CONF_VERIFY_SSL,
    DOMAIN,
)

REPO_ROOT = Path(__file__).resolve().parent.parent

SERVER_VERSION = "3.0.0.19"
PROXY_ID = "550e8400-e29b-41d4-a716-446655440000"
SERVER_UPTIME_SECONDS = 86400 + 3661  # 1 day, 1 hour, 1 minute, 1 second

# what the user types when adding the integration
USER_INPUT = {
    CONF_HOST: "192.0.2.1",
    CONF_PORT: 8080,
    CONF_USERNAME: "auditor",
    CONF_PASSWORD: "test-only-password",
    CONF_USE_TLS: False,
    CONF_VERIFY_SSL: True,
}

# unique_id suffix of every entity on the ModBridge server device
SERVER_ENTITY_SUFFIXES = {
    "running_proxies",
    "total_proxies",
    "active_connections",
    "requests",
    "errors",
    "uptime",
    "memory",
    "restart_server",
    "restart_all_proxies",
    "connectivity",
}


def proxy_data(**changes: Any) -> dict[str, Any]:
    """Return what the server reports for its one proxy, a running one by default."""
    return {
        "id": PROXY_ID,
        "name": "Heat pump",
        "status": "Running",
        "requests": 1234,
        "errors": 7,
        "active_connections": 2,
        "latency_mean_ms": 3.456,
        "latency_p50_ms": 3.1,
        "latency_p95_ms": 7.8,
        "latency_p99_ms": 12.3,
        "uptime_s": 90061.9,
        "paused": False,
        "enabled": True,
        "listen_addr": ":5020",
        "target_addr": "192.168.1.100:502",
        "protocol": "tcp",
        **changes,
    }


class FakeModBridgeApi:
    """Answers the client's calls like a server with one running proxy."""

    def __init__(self) -> None:
        self.login = AsyncMock(return_value=None)
        self.control = AsyncMock(return_value=None)
        self.restart_system = AsyncMock(return_value=None)
        self.proxies = AsyncMock(return_value=[proxy_data()])
        self.system_info = AsyncMock(
            return_value={
                "uptime_seconds": SERVER_UPTIME_SECONDS + 0.4,
                "memory_alloc_mb": 21.37,
            }
        )
        self.version = AsyncMock(return_value=SERVER_VERSION)


@pytest.fixture
def api(monkeypatch: pytest.MonkeyPatch) -> FakeModBridgeApi:
    """Replace the ModBridge API for the duration of a test."""
    # The client never talks HTTP here, so it does not need a session. A real
    # one would drag in HA's network and zeroconf components. The config flow
    # imports the factory inside its validation helper.
    for target in (
        "custom_components.modbridge.async_get_clientsession",
        "homeassistant.helpers.aiohttp_client.async_get_clientsession",
    ):
        monkeypatch.setattr(target, lambda _hass: MagicMock())
    fake = FakeModBridgeApi()
    monkeypatch.setattr(ModBridgeClient, "login", fake.login)
    monkeypatch.setattr(ModBridgeClient, "async_control_proxy", fake.control)
    monkeypatch.setattr(ModBridgeClient, "async_control_all", fake.control)
    monkeypatch.setattr(ModBridgeClient, "async_restart_system", fake.restart_system)
    monkeypatch.setattr(ModBridgeClient, "async_get_proxies", fake.proxies)
    monkeypatch.setattr(ModBridgeClient, "async_get_system_info", fake.system_info)
    monkeypatch.setattr(ModBridgeClient, "async_get_version", fake.version)
    return fake


@pytest.fixture
def usage_reports(monkeypatch: pytest.MonkeyPatch) -> list[tuple[str | None, str]]:
    """Record every incorrect usage Home Assistant reports while the test runs.

    Each entry is the integration the report blames and what it blames it for.
    Home Assistant logs each kind of misuse only once per process, so a test
    looking at the log would pass or fail depending on its place in the run.
    """
    reports: list[tuple[str | None, str]] = []
    report = frame._report_usage

    def _record(hass, what, **kwargs):
        integration_frame = kwargs.get("integration_frame")
        reports.append(
            (integration_frame.integration if integration_frame else None, what)
        )
        return report(hass, what, **kwargs)

    monkeypatch.setattr(frame, "_report_usage", _record)
    return reports


def _expose_custom_components(config_dir: Path) -> None:
    """Make the loader find this repository's custom_components in the config dir."""
    target = config_dir / "custom_components" / DOMAIN
    shutil.copytree(
        REPO_ROOT / "custom_components" / DOMAIN,
        target,
        ignore=shutil.ignore_patterns("__pycache__"),
    )


@pytest.fixture
async def hass(tmp_path: Path) -> AsyncIterator[HomeAssistant]:
    """A real Home Assistant whose config directory also hosts the integration."""
    _expose_custom_components(tmp_path)
    hass = HomeAssistant(str(tmp_path))
    loader.async_setup(hass)
    # What bootstrap.async_load_base_functionality sets up before the first
    # config entry: the helpers the entity and device machinery report through.
    entity.async_setup(hass)
    frame.async_setup(hass)
    translation.async_setup(hass)
    # The registries wait on config entries while loading, so the config_entries
    # manager has to exist and be initialized first.
    hass.config_entries = ConfigEntries(hass, {})
    await hass.config_entries.async_initialize()
    dr.async_setup(hass)
    await dr.async_load(hass)
    await er.async_load(hass)
    yield hass
    await hass.async_stop()


@pytest.fixture
def config_entry() -> ConfigEntry:
    """A config entry shaped like the config flow persists it."""
    return ConfigEntry(
        version=1,
        minor_version=1,
        domain=DOMAIN,
        entry_id="modbridge_test_entry",
        title="ModBridge 192.0.2.1:8080",
        data=dict(USER_INPUT),
        source=SOURCE_USER,
        unique_id="192.0.2.1:8080",
        options={},
        discovery_keys={},
        subentries_data={},
    )


async def setup_entry(hass: HomeAssistant, entry: ConfigEntry) -> ConfigEntry:
    """Add the config entry and wait until Home Assistant finished setting it up."""
    await hass.config_entries.async_add(entry)
    await hass.async_block_till_done()
    return entry


async def refresh(hass: HomeAssistant, entry: ConfigEntry) -> None:
    """Poll the server once and wait until the entities wrote their states."""
    await hass.data[DOMAIN][entry.entry_id]["coordinator"].async_refresh()
    await hass.async_block_till_done()


def unique_ids(hass: HomeAssistant, entry: ConfigEntry) -> set[str]:
    """Return the unique IDs of the entities registered for the entry."""
    registry = er.async_get(hass)
    return {
        entity.unique_id
        for entity in er.async_entries_for_config_entry(registry, entry.entry_id)
    }


def state_of(hass: HomeAssistant, entry: ConfigEntry, suffix: str) -> State | None:
    """Return the state of the sensor with the given unique_id suffix."""
    registry = er.async_get(hass)
    entity_id = registry.async_get_entity_id(
        "sensor", DOMAIN, f"{entry.entry_id}_{suffix}"
    )
    return hass.states.get(entity_id) if entity_id else None


def switch_state(hass: HomeAssistant, entry: ConfigEntry) -> State | None:
    """Return the state of the proxy's switch."""
    registry = er.async_get(hass)
    entity_id = registry.async_get_entity_id(
        "switch", DOMAIN, f"{entry.entry_id}_{PROXY_ID}_switch"
    )
    return hass.states.get(entity_id) if entity_id else None


def server_device(hass: HomeAssistant, entry: ConfigEntry) -> dr.DeviceEntry | None:
    """Return the ModBridge server device of the entry."""
    return dr.async_get(hass).async_get_device_by_identifier(
        (DOMAIN, entry.entry_id), entry.entry_id
    )


def proxy_device(hass: HomeAssistant, entry: ConfigEntry) -> dr.DeviceEntry | None:
    """Return the device of the one proxy the fake server reports."""
    return dr.async_get(hass).async_get_device_by_identifier(
        (DOMAIN, f"{entry.entry_id}_{PROXY_ID}"), entry.entry_id
    )
