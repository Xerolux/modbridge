"""The flows a user walks: adding the server, options, new credentials."""

from __future__ import annotations

from datetime import timedelta

import pytest
from homeassistant.config_entries import SOURCE_REAUTH, SOURCE_USER, ConfigEntryState
from homeassistant.const import CONF_PASSWORD, CONF_USERNAME
from homeassistant.data_entry_flow import FlowResultType

from custom_components.modbridge.api import (
    ModBridgeAuthError,
    ModBridgeConnectionError,
)
from custom_components.modbridge.const import CONF_SCAN_INTERVAL, DOMAIN
from tests.conftest import USER_INPUT, FakeModBridgeApi, setup_entry


async def test_user_flow_creates_an_entry_that_loads(
    hass, api: FakeModBridgeApi
) -> None:
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}, data=USER_INPUT
    )
    assert result["type"] is FlowResultType.CREATE_ENTRY
    entry = result["result"]
    assert entry.unique_id == "192.0.2.1:8080"
    await hass.async_block_till_done()
    assert entry.state is ConfigEntryState.LOADED


async def test_user_flow_refuses_a_second_entry_for_the_same_server(
    hass, api: FakeModBridgeApi, config_entry
) -> None:
    await setup_entry(hass, config_entry)
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}, data=USER_INPUT
    )
    assert result["type"] is FlowResultType.ABORT
    assert result["reason"] == "already_configured"


@pytest.mark.parametrize(
    ("failure", "error"),
    [
        (ModBridgeAuthError("Invalid credentials"), "invalid_auth"),
        (ModBridgeConnectionError("Cannot reach ModBridge"), "cannot_connect"),
    ],
)
async def test_user_flow_says_why_the_connection_failed(
    hass, api: FakeModBridgeApi, failure: Exception, error: str
) -> None:
    api.login.side_effect = failure
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": SOURCE_USER}, data=USER_INPUT
    )
    assert result["type"] is FlowResultType.FORM
    assert result["errors"] == {"base": error}


async def test_options_flow_sets_the_scan_interval(
    hass, api: FakeModBridgeApi, config_entry
) -> None:
    entry = await setup_entry(hass, config_entry)
    form = await hass.config_entries.options.async_init(entry.entry_id)
    assert form["type"] is FlowResultType.FORM
    result = await hass.config_entries.options.async_configure(
        form["flow_id"], user_input={CONF_SCAN_INTERVAL: 60}
    )
    assert result["type"] is FlowResultType.CREATE_ENTRY
    await hass.async_block_till_done()
    assert entry.options == {CONF_SCAN_INTERVAL: 60}
    assert entry.state is ConfigEntryState.LOADED
    coordinator = hass.data[DOMAIN][entry.entry_id]["coordinator"]
    assert coordinator.update_interval == timedelta(seconds=60)


async def test_reauth_flow_takes_the_new_credentials(
    hass, api: FakeModBridgeApi, config_entry
) -> None:
    api.proxies.side_effect = ModBridgeAuthError("Session expired")
    entry = await setup_entry(hass, config_entry)
    flows = hass.config_entries.flow.async_progress_by_handler(DOMAIN)
    assert [flow["context"]["source"] for flow in flows] == [SOURCE_REAUTH]

    api.proxies.side_effect = None
    result = await hass.config_entries.flow.async_configure(
        flows[0]["flow_id"],
        user_input={CONF_USERNAME: "auditor", CONF_PASSWORD: "new-password"},
    )
    await hass.async_block_till_done()
    assert result["type"] is FlowResultType.ABORT
    assert result["reason"] == "reauth_successful"
    assert entry.data[CONF_PASSWORD] == "new-password"
    assert entry.state is ConfigEntryState.LOADED
