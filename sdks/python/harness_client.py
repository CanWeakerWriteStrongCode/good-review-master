"""云 Harness 平台 Python SDK（标准库实现，零第三方依赖）。

用法：
    from harness_client import HarnessClient
    client = HarnessClient("http://127.0.0.1:8080/v1", token="hk_xxx")
    session = client.create_session("group:123")
    run = client.create_run(session["id"], "分析仓库结构", wait=True)
    for event in client.stream_events(session["id"]):
        print(event["type"], event["data"])
"""

from __future__ import annotations

import json
import urllib.error
import urllib.parse
import urllib.request
from typing import Any, Dict, Iterator, Optional


class HarnessApiError(Exception):
    def __init__(self, status: int, code: str, message: str, request_id: str = "") -> None:
        super().__init__(f"Harness API error (HTTP {status}, {code}): {message}")
        self.status = status
        self.code = code
        self.request_id = request_id


class HarnessClient:
    def __init__(self, base_url: str, token: str, timeout: float = 30.0) -> None:
        self.base_url = base_url.rstrip("/")
        self.token = token
        self.timeout = timeout

    def _request(
        self,
        method: str,
        path: str,
        body: Optional[dict] = None,
        headers: Optional[Dict[str, str]] = None,
        timeout: Optional[float] = None,
    ) -> dict:
        data = json.dumps(body).encode("utf-8") if body is not None else None
        hdrs = {"Authorization": f"Bearer {self.token}"}
        if data is not None:
            hdrs["Content-Type"] = "application/json"
        if headers:
            hdrs.update(headers)
        req = urllib.request.Request(self.base_url + path, data=data, headers=hdrs, method=method)
        try:
            with urllib.request.urlopen(req, timeout=timeout or self.timeout) as resp:
                raw = resp.read().decode("utf-8")
        except urllib.error.HTTPError as exc:
            raw = exc.read().decode("utf-8", errors="replace")
            try:
                err = json.loads(raw)
            except ValueError:
                err = {}
            raise HarnessApiError(exc.code, err.get("code", "HTTP_ERROR"), err.get("message", raw), err.get("request_id", "")) from exc
        payload = json.loads(raw) if raw else {}
        return payload.get("data", payload)

    def create_session(self, session_key: str, metadata: Optional[dict] = None) -> dict:
        body: dict = {"session_key": session_key}
        if metadata:
            body["metadata"] = metadata
        return self._request("POST", "/sessions", body)

    def get_session(self, session_id: str) -> dict:
        return self._request("GET", "/sessions/" + urllib.parse.quote(session_id))

    def stop_session(self, session_id: str) -> dict:
        return self._request("DELETE", "/sessions/" + urllib.parse.quote(session_id))

    def create_run(
        self,
        session_id: str,
        message: str,
        idempotency_key: Optional[str] = None,
        wait: bool = False,
    ) -> dict:
        path = f"/sessions/{urllib.parse.quote(session_id)}/runs" + ("?wait=true" if wait else "")
        headers = {"Idempotency-Key": idempotency_key} if idempotency_key else {}
        timeout = 130.0 if wait else self.timeout
        return self._request("POST", path, {"message": message}, headers, timeout=timeout)

    def get_run(self, run_id: str) -> dict:
        return self._request("GET", "/runs/" + urllib.parse.quote(run_id))

    def cancel_run(self, run_id: str) -> dict:
        return self._request("POST", f"/runs/{urllib.parse.quote(run_id)}/cancel", {})

    def stream_events(self, session_id: str, last_event_id: Optional[int] = None) -> Iterator[dict]:
        url = self.base_url + "/sessions/" + urllib.parse.quote(session_id) + "/events"
        hdrs = {"Authorization": f"Bearer {self.token}"}
        if last_event_id is not None:
            hdrs["Last-Event-ID"] = str(last_event_id)
        req = urllib.request.Request(url, headers=hdrs, method="GET")
        with urllib.request.urlopen(req, timeout=None) as resp:
            data_lines = []
            for raw_line in resp:
                line = raw_line.decode("utf-8").rstrip("\r\n")
                if line == "":
                    if data_lines:
                        yield json.loads("\n".join(data_lines))
                        data_lines = []
                    continue
                if line.startswith("data: "):
                    data_lines.append(line[6:])
