#!/usr/bin/env python3
"""Wait for addons.mozilla.org to sign an uploaded version, then download the XPI.

Usage: amo-signed-xpi.py ADDON_ID VERSION OUT_DIR WAIT_SECONDS
Env:   WEB_EXT_API_KEY, WEB_EXT_API_SECRET (the AMO JWT issuer and secret)

AMO signs an unlisted version only after its validation and sometimes a
review pass, which can take longer than web-ext waits. The version stays on
AMO, so this polls for it by its number and fetches the signed file once it
is public. It exits 0 with OUT_DIR/<name>.xpi written, 1 when the wait ran
out or AMO rejected the version, 2 when the version does not exist on AMO.
"""
import base64
import hashlib
import hmac
import json
import os
import sys
import time
import urllib.error
import urllib.parse
import urllib.request
import uuid

API = "https://addons.mozilla.org/api/v5"


def token(key, secret):
    def b64(b):
        return base64.urlsafe_b64encode(b).rstrip(b"=")

    now = int(time.time())
    head = b64(json.dumps({"alg": "HS256", "typ": "JWT"}).encode())
    body = b64(json.dumps({"iss": key, "jti": str(uuid.uuid4()), "iat": now, "exp": now + 240}).encode())
    sig = b64(hmac.new(secret.encode(), head + b"." + body, hashlib.sha256).digest())
    return (head + b"." + body + b"." + sig).decode()


def get(url, key, secret):
    req = urllib.request.Request(url, headers={"Authorization": "JWT " + token(key, secret)})
    with urllib.request.urlopen(req, timeout=60) as r:
        return r.read()


def main():
    addon, version, out, wait = sys.argv[1:5]
    key, secret = os.environ["WEB_EXT_API_KEY"], os.environ["WEB_EXT_API_SECRET"]
    deadline = time.time() + int(wait)
    url = "%s/addons/addon/%s/versions/%s/" % (API, urllib.parse.quote(addon, safe="@"), urllib.parse.quote(version))
    last = None
    seen = False
    while True:
        try:
            v = json.loads(get(url, key, secret))
            seen = True
            f = v.get("file") or {}
            state = (f.get("status"), v.get("validation_url") and "validated")
            if state != last:
                print("AMO version %s: file status %s" % (version, f.get("status")), flush=True)
                last = state
            if f.get("status") == "public" and f.get("url"):
                os.makedirs(out, exist_ok=True)
                name = os.path.join(out, "talaria-signed-%s.xpi" % version)
                with open(name, "wb") as fh:
                    fh.write(get(f["url"], key, secret))
                print("wrote", name)
                return 0
            if f.get("status") in ("disabled", "rejected", "unreviewed-rejected"):
                print("::error::AMO rejected version %s (file status %s)" % (version, f.get("status")))
                return 1
        except urllib.error.HTTPError as e:
            if e.code == 404:
                if not seen:
                    print("AMO has no version %s of %s yet" % (version, addon), flush=True)
            elif e.code in (401, 403):
                print("::error::AMO refused the credentials: HTTP %d" % e.code)
                return 1
            else:
                print("AMO answered HTTP %d, will retry" % e.code, flush=True)
        except (urllib.error.URLError, TimeoutError) as e:
            print("AMO request failed (%s), will retry" % e, flush=True)
        if time.time() >= deadline:
            print("::error::AMO did not sign version %s within %ss%s" % (version, wait, "" if seen else " and does not list it"))
            return 1 if seen else 2
        time.sleep(30)


if __name__ == "__main__":
    sys.exit(main())
