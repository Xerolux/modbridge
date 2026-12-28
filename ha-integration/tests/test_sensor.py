"""States written by the entity platforms on a genuine Home Assistant (#292)."""

from __future__ import annotations

import logging
from datetime import UTC, datetime, timedelta

from homeassistant.config_entries import ConfigEntryState
from homeassistant.const import STATE_UNAVAILABLE
from homeassistant.core import HomeAssistant
from homeassistant.helpers import entity_registry as er
from homeassistant.util import dt as dt_util

from custom_components.modbridge.const import DOMAIN
from tests.conftest import (
    SERVER_UPTIME_SECONDS,
    FakeModBridgeApi,
    setup_entry,
    state_of,
)


async def test_server_uptime_is_a_utc_start_time(
    hass: HomeAssistant,
    api: FakeModBridgeApi,
    config_entry,
    caplog,
) -> None:
    entry = await setup_entry(hass, config_entry)
    assert entry.state is ConfigEntryState.LOADED
    state = state_of(hass, entry, "uptime")
    assert state is not None
    assert state.state != STATE_UNAVAILABLE
    started = dt_util.parse_datetime(state.state)
    expected = datetime.now(UTC) - timedelta(seconds=SERVER_UPTIME_SECONDS)
    assert started is not None
    assert started.utcoffset() == timedelta(0)
    assert abs(started - expected) < timedelta(seconds=5)
    assert "missing timezone information" not in caplog.text


async def test_every_entity_reports_a_real_state(
    hass: HomeAssistant,
    api: FakeModBridgeApi,
    config_entry,
    caplog,
    usage_reports,
) -> None:
    """Every registered entity writes a state, and Home Assistant reports no misuse."""
    entry = await setup_entry(hass, config_entry)
    assert entry.state is ConfigEntryState.LOADED
    entities = er.async_entries_for_config_entry(er.async_get(hass), entry.entry_id)
    assert entities
    for entity in entities:
        state = hass.states.get(entity.entity_id)
        assert state is not None, f"{entity.unique_id} has no state object"
        assert state.state != STATE_UNAVAILABLE, f"{entity.entity_id} is unavailable"
    errors = [
        record.getMessage()
        for record in caplog.records
        if record.levelno >= logging.ERROR and DOMAIN in record.getMessage()
    ]
    assert not errors, "\n".join(errors)
    assert [what for integration, what in usage_reports if integration == DOMAIN] == []
