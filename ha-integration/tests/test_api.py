"""Where the API client reads the server version from (#291)."""

from __future__ import annotations

from unittest.mock import AsyncMock, patch

from custom_components.modbridge.api import ModBridgeClient, ModBridgeConnectionError
from tests.conftest import SERVER_VERSION


def _client() -> ModBridgeClient:
    return ModBridgeClient(None, "192.0.2.1", 8080, "auditor", "test-only-password")


async def test_version_comes_from_the_public_health_endpoint() -> None:
    """The update-check endpoint needs a permission restricted accounts lack."""
    client = _client()
    request = AsyncMock(return_value={"status": "ok", "version": SERVER_VERSION})
    with patch.object(client, "_request", request):
        assert await client.async_get_version() == SERVER_VERSION
    request.assert_awaited_once_with("GET", "/api/health", auth=False)


async def test_version_is_none_when_the_server_reports_none() -> None:
    client = _client()
    request = AsyncMock(return_value={"status": "ok"})
    with patch.object(client, "_request", request):
        assert await client.async_get_version() is None


async def test_version_is_none_when_the_server_cannot_be_asked() -> None:
    client = _client()
    request = AsyncMock(side_effect=ModBridgeConnectionError("Cannot reach ModBridge"))
    with patch.object(client, "_request", request):
        assert await client.async_get_version() is None
