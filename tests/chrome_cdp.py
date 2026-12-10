"""Shared Chrome DevTools client with no application imports."""

from __future__ import annotations

import asyncio
import json
import os
import shutil
import time
from typing import Any

import websockets


CHROME_BIN = (
    os.environ.get("TERRACE_TEST_CHROME")
    or os.environ.get("AGY_TEST_CHROME")
    or shutil.which("google-chrome")
    or shutil.which("chromium")
    or shutil.which("chromium-browser")
)


class CDPClient:
    """Minimal async Chrome DevTools Protocol client over websockets."""

    def __init__(self, ws_url: str) -> None:
        self.ws_url = ws_url
        self.ws: Any = None
        self._id = 0
        self._pending: dict[int, asyncio.Future[dict[str, Any]]] = {}
        self._reader_task: asyncio.Task[Any] | None = None
        self._page_loaded = asyncio.Event()
        self.console_errors: list[str] = []
        self.page_exceptions: list[str] = []
        self.http_errors: list[tuple[int, str]] = []
        self.network_requests: list[tuple[str, str]] = []
        self.service_worker_registrations: dict[str, dict[str, Any]] = {}
        # Out-of-process frames (for example sandboxed iframes) attached by auto_attach_frames().
        self.child_sessions: dict[str, dict[str, Any]] = {}

    async def connect(self) -> None:
        self.ws = await websockets.connect(self.ws_url, max_size=16 * 1024 * 1024)
        self._reader_task = asyncio.create_task(self._read_loop())
        await self.send("Page.enable")
        await self.send("Runtime.enable")
        await self.send("Network.enable")

    async def close(self) -> None:
        if self._reader_task:
            self._reader_task.cancel()
            try:
                await self._reader_task
            except asyncio.CancelledError:
                pass
        if self.ws:
            await self.ws.close()

    async def _read_loop(self) -> None:
        try:
            async for raw in self.ws:
                msg = json.loads(raw)
                if "id" in msg:
                    fut = self._pending.pop(msg["id"], None)
                    if fut and not fut.done():
                        fut.set_result(msg)
                else:
                    method = msg.get("method")
                    params = msg.get("params") or {}
                    if method == "Page.loadEventFired" and "sessionId" not in msg:
                        self._page_loaded.set()
                    elif method == "Target.attachedToTarget":
                        self.child_sessions[params["sessionId"]] = params.get("targetInfo") or {}
                        asyncio.create_task(self._prepare_child(params["sessionId"]))
                    elif method == "Target.detachedFromTarget":
                        self.child_sessions.pop(params.get("sessionId"), None)
                    elif method == "Runtime.exceptionThrown":
                        desc = (
                            params.get("exceptionDetails", {}).get("exception", {}).get("description")
                            or params.get("exceptionDetails", {}).get("text")
                            or str(params)
                        )
                        self.page_exceptions.append(desc)
                    elif method == "Runtime.consoleAPICalled" and params.get("type") == "error":
                        args = " ".join(str(a.get("value") or a.get("description") or "") for a in params.get("args", []))
                        self.console_errors.append(args)
                    elif method == "ServiceWorker.workerRegistrationUpdated":
                        for registration in params.get("registrations") or []:
                            self.service_worker_registrations[registration["registrationId"]] = registration
                    elif method == "Network.requestWillBeSent":
                        self.network_requests.append((params.get("type", ""), params["request"]["url"]))
                    elif method == "Network.responseReceived":
                        resp = params.get("response") or {}
                        status = int(resp.get("status") or 0)
                        url = str(resp.get("url") or "")
                        if status >= 400:
                            self.http_errors.append((status, url))
        except asyncio.CancelledError:
            pass

    async def auto_attach_frames(self) -> None:
        """Attach to out-of-process frames before they run, recording their network requests too."""
        await self.send("Target.setAutoAttach", {"autoAttach": True, "waitForDebuggerOnStart": True, "flatten": True})

    async def _prepare_child(self, session_id: str) -> None:
        try:
            await self.send("Network.enable", session_id=session_id)
        except Exception:
            pass
        finally:
            try:
                await self.send("Runtime.runIfWaitingForDebugger", session_id=session_id)
            except Exception:
                pass

    async def send(self, method: str, params: dict[str, Any] | None = None, *, session_id: str | None = None) -> dict[str, Any]:
        self._id += 1
        cid = self._id
        fut: asyncio.Future[dict[str, Any]] = asyncio.get_running_loop().create_future()
        self._pending[cid] = fut
        message: dict[str, Any] = {"id": cid, "method": method, "params": params or {}}
        if session_id:
            message["sessionId"] = session_id
        await self.ws.send(json.dumps(message))
        resp = await asyncio.wait_for(fut, timeout=15)
        if "error" in resp:
            raise RuntimeError(f"CDP {method} failed: {resp['error']}")
        return resp.get("result") or {}

    async def eval_js(self, expr: str) -> Any:
        res = await self.send(
            "Runtime.evaluate",
            {"expression": expr, "returnByValue": True, "awaitPromise": True},
        )
        if "exceptionDetails" in res:
            raise AssertionError(f"JS eval error: {res['exceptionDetails']}")
        return (res.get("result") or {}).get("value")

    async def wait_for(self, js_predicate: str, timeout: float = 10.0) -> Any:
        deadline = time.monotonic() + timeout
        last_val = None
        while time.monotonic() < deadline:
            last_val = await self.eval_js(js_predicate)
            if last_val:
                return last_val
            await asyncio.sleep(0.08)
        raise AssertionError(f"Timed out waiting for predicate: {js_predicate} (last={last_val!r})")

    async def reload(self) -> None:
        time_origin = await self.eval_js("performance.timeOrigin")
        self._page_loaded.clear()
        await self.send("Page.reload")
        await asyncio.wait_for(self._page_loaded.wait(), timeout=10)
        await self.wait_for(f"performance.timeOrigin !== {time_origin} && document.readyState === 'complete'")

    async def set_viewport(self, width: int, height: int, mobile: bool = False) -> None:
        await self.send(
            "Emulation.setDeviceMetricsOverride",
            {
                "width": width,
                "height": height,
                "deviceScaleFactor": 2 if mobile else 1,
                "mobile": mobile,
            },
        )
        if mobile:
            await self.send("Emulation.setTouchEmulationEnabled", {"enabled": True})
        else:
            await self.send("Emulation.setTouchEmulationEnabled", {"enabled": False})
        await asyncio.sleep(0.15)
        await self.eval_js(
            "document.hidden ? null : new Promise(r => {"
            " const done = () => r(true);"
            " const t = setTimeout(done, 400);"
            " requestAnimationFrame(() => requestAnimationFrame(() => { clearTimeout(t); done(); }));"
            "})"
        )
