"""The control surface: the proxy switch and the services."""

from __future__ import annotations

from unittest.mock import call

import pytest
from homeassistant.const import STATE_OFF, STATE_ON
from homeassistant.exceptions import ServiceValidationError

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
from tests.conftest import (
    PROXY_ID,
    FakeModBridgeApi,
    proxy_data,
    refresh,
    setup_entry,
    switch_state,
)


async def test_switch_follows_the_proxy_status(
    hass, api: FakeModBridgeApi, config_entry
) -> None:
    entry = await setup_entry(hass, config_entry)
    assert switch_state(hass, entry).state == STATE_ON
    api.proxies.return_value = [proxy_data(status="Stopped")]
    await refresh(hass, entry)
    assert switch_state(hass, entry).state == STATE_OFF


async def test_switch_sends_the_action_that_fits_the_proxy(
    hass, api: FakeModBridgeApi, config_entry
) -> None:
    entry = await setup_entry(hass, config_entry)
    entity_id = switch_state(hass, entry).entity_id
    await hass.services.async_call(
        "switch", "turn_off", {"entity_id": entity_id}, blocking=True
    )
    await hass.services.async_call(
        "switch", "turn_on", {"entity_id": entity_id}, blocking=True
    )
    # Turning a paused proxy on resumes it instead of starting it over.
    api.proxies.return_value = [proxy_data(paused=True)]
    await refresh(hass, entry)
    await hass.services.async_call(
        "switch", "turn_on", {"entity_id": entity_id}, blocking=True
    )
    assert api.control.await_args_list == [
        call(PROXY_ID, "stop"),
        call(PROXY_ID, "start"),
        call(PROXY_ID, "resume"),
    ]


async def test_proxy_services_send_their_action(
    hass, api: FakeModBridgeApi, config_entry
) -> None:
    await setup_entry(hass, config_entry)
    actions = {
        SERVICE_START_PROXY: "start",
        SERVICE_STOP_PROXY: "stop",
        SERVICE_RESTART_PROXY: "restart",
        SERVICE_PAUSE_PROXY: "pause",
        SERVICE_RESUME_PROXY: "resume",
    }
    for service in actions:
        await hass.services.async_call(
            DOMAIN, service, {"proxy_id": PROXY_ID}, blocking=True
        )
    # A proxy may also be picked by name, whatever the case.
    await hass.services.async_call(
        DOMAIN, SERVICE_STOP_PROXY, {"proxy_name": "HEAT PUMP"}, blocking=True
    )
    assert api.control.await_args_list == [
        call(PROXY_ID, action) for action in actions.values()
    ] + [call(PROXY_ID, "stop")]


async def test_bulk_services_send_their_action(
    hass, api: FakeModBridgeApi, config_entry
) -> None:
    await setup_entry(hass, config_entry)
    for service in (SERVICE_START_ALL, SERVICE_STOP_ALL, SERVICE_RESTART_ALL):
        await hass.services.async_call(DOMAIN, service, {}, blocking=True)
    assert api.control.await_args_list == [
        call("start_all"),
        call("stop_all"),
        call("restart_all"),
    ]


async def test_restart_system_service_restarts_the_server(
    hass, api: FakeModBridgeApi, config_entry
) -> None:
    await setup_entry(hass, config_entry)
    await hass.services.async_call(DOMAIN, SERVICE_RESTART_SYSTEM, {}, blocking=True)
    api.restart_system.assert_awaited_once_with()


@pytest.mark.parametrize(
    "service_data",
    [
        {"proxy_id": "does-not-exist"},
        {"proxy_name": "no such proxy"},
        {},
    ],
)
async def test_proxy_services_reject_what_they_cannot_resolve(
    hass, api: FakeModBridgeApi, config_entry, service_data: dict
) -> None:
    await setup_entry(hass, config_entry)
    with pytest.raises(ServiceValidationError):
        await hass.services.async_call(
            DOMAIN, SERVICE_START_PROXY, service_data, blocking=True
        )
    api.control.assert_not_awaited()
