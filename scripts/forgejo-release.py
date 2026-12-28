"""Publish a verified tag from the GLX Forgejo runner, keeping partial releases private."""
import json
import os
from pathlib import Path
import re
import subprocess
import urllib.parse

env = os.environ
tag = env["GITHUB_REF"].removeprefix("refs/tags/")
if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag) or not env["RELEASE_TOKEN"]:
    raise SystemExit("Expected a stable tag and the Actions token")
api = f'{env["GLX_FORGE"]}/api/v1/repos/{env["GITHUB_REPOSITORY"]}/releases'


def request(method, path="", data=None, asset=None):
    args = ["curl", "-fsS", "--max-time", "180", "-X", method, "-H", "@-"]
    if asset:
        args += ["-F", f"attachment=@{asset}"]
    if data is not None:
        args += ["-H", "Content-Type: application/json", "-d", json.dumps(data)]
    auth = f'Authorization: token {env["RELEASE_TOKEN"]}\n'
    response = subprocess.check_output(args + [api + path], input=auth.encode())
    return json.loads(response) if response else None


files = [Path("dist/SHA256SUMS")]
for entry in files[0].read_text().splitlines():
    files.append(Path("dist") / entry.split()[1])
for name in ("install.sh", "install.ps1"):
    output = Path("dist") / name
    output.write_text((Path("scripts") / name).read_text().replace(
        "https://github.com/Kourosh37/GoLiveX/releases/latest/download",
        f"https://git.dev37.ir/kourosh/GoLiveX/releases/download/{tag}"))
    files.append(output)

release = request("POST", data={"tag_name": tag, "name": f"GoLiveX {tag}", "draft": True})
path = f'/{release["id"]}'
try:
    for asset in files:
        print(f"Uploading {asset.name}", flush=True)
        result = request("POST", path + "/assets?name=" + urllib.parse.quote(asset.name), asset=asset)
        if result["size"] != asset.stat().st_size:
            raise RuntimeError(f"Size mismatch for {asset.name}")
except Exception:
    request("DELETE", path)
    raise
print(request("PATCH", path, {"draft": False})["html_url"])
