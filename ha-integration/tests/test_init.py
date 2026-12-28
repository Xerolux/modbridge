"""Config entry lifecycle on a genuine Home Assistant (#290).

``async_setup_entry`` of the integration never ran to its end before: the
platform forward went through a method that no Home Assistant version has.
These tests walk the same path as a user adding the integration.
"""

from __future__ import annotations

from homeassistant.config_entries import ConfigEntryState
from homeassistant.core import HomeAssistant

from custom_components.modbridge import PLATFORMS
from custom_components.modbridge.const import (
    DOMAIN,
    SERVICE_PAUSE_PROXY,
    SERVICE_RESTART_ALL,
    SERVICE_RESTART_PROXY,
    SERVICE_RESTART_SYSTEM,
    SERVICE_RESUME_PROXY,
    SERVICE_START_ALL,
    SERVICE_START_PROXY,
    SERVICE_STOP_ALL,
    SERVICE_STOP_PROXY,
)
from tests.conftest import FakeModBridgeApi, setup_entry, unique_ids

ALL_SERVICES = {
    SERVICE_START_PROXY,
    SERVICE_STOP_PROXY,
    SERVICE_RESTART_PROXY,
    SERVICE_PAUSE_PROXY,
    SERVICE_RESUME_PROXY,
    SERVICE_START_ALL,
    SERVICE_STOP_ALL,
    SERVICE_RESTART_ALL,
    SERVICE_RESTART_SYSTEM,
}


async def test_setup_forwards_all_platforms(
    hass: HomeAssistant, api: FakeModBridgeApi, config_entry
) -> None:
    entry = await setup_entry(hass, config_entry)
    assert entry.state is ConfigEntryState.LOADED
    for platform in PLATFORMS:
        assert f"{DOMAIN}.{platform}" in hass.config.components
    assert set(hass.data[DOMAIN]) == {entry.entry_id}


async def test_setup_registers_the_services(
    hass: HomeAssistant, api: FakeModBridgeApi, config_entry
) -> None:
    entry = await setup_entry(hass, config_entry)
    assert entry.state is ConfigEntryState.LOADED
    for service in ALL_SERVICES:
        assert hass.services.has_service(DOMAIN, service), service


async def test_unload_removes_entry_data_and_services(
    hass: HomeAssistant, api: FakeModBridgeApi, config_entry
) -> None:
    entry = await setup_entry(hass, config_entry)
    assert entry.state is ConfigEntryState.LOADED
    assert await hass.config_entries.async_unload(entry.entry_id)
    await hass.async_block_till_done()
    assert entry.state is ConfigEntryState.NOT_LOADED
    assert entry.entry_id not in hass.data[DOMAIN]
    for service in ALL_SERVICES:
        assert not hass.services.has_service(DOMAIN, service), service


async def test_reload_sets_the_entry_up_again(
    hass: HomeAssistant, api: FakeModBridgeApi, config_entry
) -> None:
    entry = await setup_entry(hass, config_entry)
    assert entry.state is ConfigEntryState.LOADED
    before = unique_ids(hass, entry)
    assert before
    assert await hass.config_entries.async_reload(entry.entry_id)
    await hass.async_block_till_done()
    assert entry.state is ConfigEntryState.LOADED
    assert unique_ids(hass, entry) == before
