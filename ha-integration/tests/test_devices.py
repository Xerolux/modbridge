"""Device registration on a genuine Home Assistant (#291, #293)."""

from __future__ import annotations

from homeassistant.config_entries import ConfigEntryState
from homeassistant.core import HomeAssistant

from custom_components.modbridge.const import DOMAIN
from tests.conftest import (
    SERVER_ENTITY_SUFFIXES,
    SERVER_VERSION,
    FakeModBridgeApi,
    proxy_device,
    server_device,
    setup_entry,
    unique_ids,
)


def _server_entity_unique_ids(entry) -> set[str]:
    return {f"{entry.entry_id}_{suffix}" for suffix in SERVER_ENTITY_SUFFIXES}


async def test_server_device_reports_the_server_version(
    hass: HomeAssistant, api: FakeModBridgeApi, config_entry
) -> None:
    entry = await setup_entry(hass, config_entry)
    assert entry.state is ConfigEntryState.LOADED
    device = server_device(hass, entry)
    assert device is not None
    assert device.identifiers == {(DOMAIN, entry.entry_id)}
    assert device.sw_version == SERVER_VERSION
    assert device.configuration_url == "http://192.0.2.1:8080"


async def test_all_server_entities_are_registered(
    hass: HomeAssistant, api: FakeModBridgeApi, config_entry
) -> None:
    entry = await setup_entry(hass, config_entry)
    assert entry.state is ConfigEntryState.LOADED
    assert _server_entity_unique_ids(entry) <= unique_ids(hass, entry)


async def test_unknown_server_version_still_registers_the_server_entities(
    hass: HomeAssistant,
    api: FakeModBridgeApi,
    config_entry,
    caplog,
) -> None:
    """A server that reports no version must not cost the server entities.

    Servers before 3.0.0 have no version in their health response. The
    integration used to put a number in the software version then, which the
    device registry rejects.
    """
    api.version.return_value = None
    entry = await setup_entry(hass, config_entry)
    assert entry.state is ConfigEntryState.LOADED
    assert server_device(hass, entry).sw_version is None
    assert _server_entity_unique_ids(entry) <= unique_ids(hass, entry)
    assert "error adding device" not in caplog.text


async def test_proxy_device_links_to_the_server_device(
    hass: HomeAssistant,
    api: FakeModBridgeApi,
    config_entry,
    usage_reports,
) -> None:
    entry = await setup_entry(hass, config_entry)
    assert entry.state is ConfigEntryState.LOADED
    server = server_device(hass, entry)
    proxy = proxy_device(hass, entry)
    assert server is not None
    assert proxy is not None
    assert server.via_device_id is None
    assert proxy.via_device_id == server.id
    # Home Assistant 2027.8 removes the ``via_device`` tuple the integration
    # used before; it reports every other kind of misuse the same way.
    assert [what for integration, what in usage_reports if integration == DOMAIN] == []
