#!/usr/bin/env python3
"""Exercise a real local container endpoint against kind; never print credentials."""
import http.client
import http.cookies
import json
import os
import ssl
import sys

cert, node, uid = sys.argv[1:]
origin = "https://127.0.0.1:18444"
context = ssl.create_default_context(cafile=cert)
context.minimum_version = ssl.TLSVersion.TLSv1_3

def request(method, path, expected, cookie=None, csrf=None, body=None):
    headers = {"Origin": origin}
    if cookie:
        headers["Cookie"] = cookie
    if csrf:
        headers["X-CCP-CSRF"] = csrf
    if body is not None:
        headers["Content-Type"] = "application/json"
    conn = http.client.HTTPSConnection("127.0.0.1", 18444, timeout=10, context=context)
    try:
        conn.connect()
        assert conn.sock.version() == "TLSv1.3"
        conn.request(method, path, body=body, headers=headers)
        res = conn.getresponse()
        data = res.read()
        assert res.status == expected, f"{method} {path}: HTTP {res.status}, expected {expected}"
        assert res.getheader("Cache-Control") == "no-store"
        return data, res.getheader("Set-Cookie")
    finally:
        conn.close()

request("GET", "/api/v1/observations", 401)
body, header = request("POST", "/api/v1/console/login", 200, body=json.dumps(
    {"username": "admin", "password": "ccp-consumer-test-only"}))
assert json.loads(body)["authenticated"] is True
session = http.cookies.SimpleCookie(header)["__Host-ccp_session"]
assert session["secure"] and session["httponly"] and session["samesite"] == "Strict"
assert session["path"] == "/" and not session["domain"]
cookie = f"{session.key}={session.value}"
body, _ = request("GET", "/api/v1/observations", 200, cookie=cookie)
data = json.loads(body)
assert data["data_mode"] == "live"
assert len(data["items"]) == 1
item = data["items"][0]
assert item["resource"]["kind"] == "Node"
assert item["resource"]["name"] == node and item["resource"]["uid"] == uid
assert item["source"] == "kubernetes/core/v1/node.status"
assert item["project_id"] == "project-ci" and item["resource"]["resource_version"]
body, _ = request("GET", "/api/v1/console/session", 200, cookie=cookie)
csrf = json.loads(body)["csrf_token"]
assert csrf
request("POST", "/api/v1/console/logout", 403, cookie=cookie)
request("POST", "/api/v1/console/logout", 204, cookie=cookie, csrf=csrf)
request("GET", "/api/v1/observations", 401, cookie=cookie)
print("console_container_api=PASS upstream=real_kind tls=verified login=verified csrf=verified logout=verified physical_gpu=false")
