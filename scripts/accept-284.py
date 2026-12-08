#!/usr/bin/env python3
"""Acceptance smoke for install-k3s.sh (Codeg #284): PKCE login, admin role,
internal-Gitea repo push, and a CPU job that must reach Succeeded.

usage: accept-284.py <issuer-base> <server-base> <admin-password-file>
The password is read from the file and never printed.
"""
import base64
import hashlib
import http.cookiejar
import json
import os
import re
import secrets
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

ISSUER = sys.argv[1].rstrip("/")
SERVER = sys.argv[2].rstrip("/")
PASSWORD = open(sys.argv[3]).read().strip()
CLIENT_ID = "next-hephaestus-cli"
REDIRECT_URI = "http://127.0.0.1/callback"
SCOPES = "openid profile email groups"
GIT_HOST = urllib.parse.urlparse(ISSUER).hostname
REPO_URL = f"http://{GIT_HOST}/platform-admin/accept-284.git"

fails = []


def ok(cond, label):
    print(("   PASS: " if cond else "   FAIL: ") + label)
    if not cond:
        fails.append(label)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        return None


def hidden_inputs(html):
    return dict(re.findall(r'<input[^>]*type="hidden"[^>]*name="([^"]+)"[^>]*value="([^"]*)"', html)
                + [(n, v) for v, n in re.findall(r'<input[^>]*value="([^"]*)"[^>]*name="([^"]+)"[^>]*type="hidden"', html)])


jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar), NoRedirect)
opener.addheaders = [("User-Agent", "heph-acceptance/1.0")]


def request(url, data=None, csrf=None):
    req = urllib.request.Request(url, data=data)
    if csrf:
        req.add_header("X-Csrf-Token", csrf)
    try:
        return opener.open(req, timeout=30)
    except urllib.error.HTTPError as err:
        return err


def csrf_token():
    for cookie in jar:
        if cookie.name == "_csrf":
            return cookie.value
    return None


print("=== PKCE login as platform-admin")
discovery = json.load(request(ISSUER + "/.well-known/openid-configuration"))
page = request(ISSUER + "/user/login").read().decode()
if 'action="/user/login"' not in page:
    sys.exit("no login form at the Gitea host")
response = request(ISSUER + "/user/login", urllib.parse.urlencode(
    {"user_name": "platform-admin", "password": PASSWORD}).encode(),
    hidden_inputs(page).get("_csrf") or csrf_token())
ok(response.status in (302, 303), f"gitea login accepted ({response.status})")
opener.addheaders = [("User-Agent", "heph-acceptance/1.0"), ("Origin", ISSUER)]

verifier = base64.urlsafe_b64encode(secrets.token_bytes(32)).rstrip(b"=").decode()
challenge = base64.urlsafe_b64encode(hashlib.sha256(verifier.encode()).digest()).rstrip(b"=").decode()
state = secrets.token_urlsafe(24)
nonce = secrets.token_urlsafe(24)
query = urllib.parse.urlencode({
    "client_id": CLIENT_ID, "redirect_uri": REDIRECT_URI, "response_type": "code", "scope": SCOPES,
    "state": state, "nonce": nonce, "code_challenge": challenge, "code_challenge_method": "S256"})
response = request(discovery["authorization_endpoint"] + "?" + query)
if response.status == 200:
    page = response.read().decode()
    action = re.search(r'<form[^>]*action="([^"]+)"', page)
    fields = hidden_inputs(page)
    fields["granted"] = "true"
    response = request(urllib.parse.urljoin(ISSUER, action.group(1)), urllib.parse.urlencode(fields).encode(),
                       fields.get("_csrf") or csrf_token())
ok(response.status in (302, 303, 307), f"authorize redirect ({response.status})")
callback = urllib.parse.urlparse(response.headers.get("Location", ""))
code = urllib.parse.parse_qs(callback.query)
if "error" in code:
    sys.exit("authorize failed: %s" % code["error"][0])
token = json.load(request(discovery["token_endpoint"], urllib.parse.urlencode({
    "grant_type": "authorization_code", "code": code["code"][0], "redirect_uri": REDIRECT_URI,
    "client_id": CLIENT_ID, "code_verifier": verifier}).encode()))
id_token = token["id_token"]
ok(bool(id_token), "token exchange returned an id_token")

print("=== whoami and admin role")
req = urllib.request.Request(SERVER + "/api/v1/me", headers={"Authorization": "Bearer " + id_token})
me = json.load(urllib.request.urlopen(req, timeout=30))
ok(me.get("username") == "platform-admin", f"whoami is platform-admin ({me.get('username')})")
ok(me.get("role") == "admin", f"role is admin ({me.get('role')})")

print("=== push a tiny repo to the internal Gitea")
repo = request(ISSUER + "/api/v1/user/repos", urllib.parse.urlencode(
    {"name": "accept-284", "private": "false", "auto_init": "false"}).encode(),
    csrf_token())
ok(repo.status in (200, 201, 409), f"repo create via session ({repo.status})")
work = "/tmp/accept-repo"
subprocess.run(["rm", "-rf", work], check=True)
os.makedirs(work)
env = dict(os.environ, GIT_TERMINAL_PROMPT="0")
auth_url = REPO_URL.replace("http://", f"http://platform-admin:{PASSWORD}@")
open(work + "/verify.py", "w").write(
    "import platform, hashlib\nprint(platform.python_version())\n"
    "assert hashlib.sha256(b'accept-284').hexdigest().startswith('e6c3'), 'determinism check'\nprint('VERIFY-OK')\n")
open(work + "/README.md", "w").write("# accept-284\n")
for cmd in (["git", "init", "-b", "main"], ["git", "add", "."],
            ["git", "-c", "user.email=accept@local", "-c", "user.name=accept", "commit", "-m", "accept-284"],
            ["git", "push", auth_url, "main"]):
    p = subprocess.run(cmd, cwd=work, env=env, capture_output=True, text=True)
    if p.returncode:
        sys.exit("git step failed: %s %s" % (cmd[-1], p.stderr[-300:]))
sha = subprocess.run(["git", "rev-parse", "HEAD"], cwd=work, capture_output=True, text=True).stdout.strip()
ok(bool(re.fullmatch(r"[0-9a-f]{40}", sha)), f"commit pushed ({sha[:10]})")

print("=== submit a CPU job and wait for Succeeded")
def call(method, path, body=None):
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(SERVER + path, data=data, method=method, headers={
        "Authorization": "Bearer " + id_token, "Content-Type": "application/json", "Origin": SERVER})
    try:
        with urllib.request.urlopen(req, timeout=90) as resp:
            return resp.status, json.load(resp)
    except urllib.error.HTTPError as err:
        return err.code, json.loads(err.read().decode() or "{}")

st, body = call("POST", "/api/v1/jobs", {
    "name": "accept-284", "flavor": "cpu-small", "image": "pytorch-cpu",
    "command": ["sh", "-c", "python3 /workspace/src/verify.py"],
    "git": {"repo_url": REPO_URL, "commit_sha": sha}})
ok(st in (200, 201, 202), f"job submitted ({st}: {json.dumps(body)[:160]})")

deadline = time.time() + 900
final = {}
while time.time() < deadline:
    st, job = call("GET", "/api/v1/jobs/accept-284")
    final = job if st == 200 else final
    status = (final or {}).get("status", "")
    if status in ("Succeeded", "Failed", "JobSetFailed"):
        break
    time.sleep(10)
ok(final.get("status") == "Succeeded", f"job Succeeded ({final.get('status')})")

print()
print("RESULT:", ("ALL PASS" if not fails else f"{len(fails)} FAILED"))
sys.exit(1 if fails else 0)
