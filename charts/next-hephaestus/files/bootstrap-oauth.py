import json
import os
import sqlite3
import sys
import time
from contextlib import closing
from pathlib import Path
from urllib.request import urlopen

CLIENT_ID = "next-hephaestus-cli"
REDIRECT_URIS = ["http://127.0.0.1/callback"]


def wait_for_gitea(url):
    for _ in range(60):
        try:
            with urlopen(url, timeout=2) as response:
                if response.status == 200:
                    return
        except OSError:
            pass
        time.sleep(3)
    raise SystemExit("Gitea did not become healthy")


def register(path):
    # Gitea 1.26.2 generates client IDs through its API. Use the pinned
    # SQLite schema to install the same fixed ID on every deployment.
    with closing(sqlite3.connect(path.as_uri() + "?mode=rw", uri=True, timeout=30)) as db, db:
        db.execute("BEGIN IMMEDIATE")
        current = db.execute(
            """SELECT uid, name, client_secret, confidential_client,
                      skip_secondary_authorization, redirect_uris
               FROM oauth2_application WHERE client_id = ?""",
            (CLIENT_ID,),
        ).fetchone()
        browser_callback = os.getenv("HEPH_BROWSER_CALLBACK")
        redirects = REDIRECT_URIS + ([browser_callback] if browser_callback else [])
        desired = (0, CLIENT_ID, "", 0, 0, json.dumps(redirects))
        if current is None:
            now = int(time.time())
            db.execute(
                """INSERT INTO oauth2_application
                   (client_id, uid, name, client_secret, confidential_client,
                    skip_secondary_authorization, redirect_uris, created_unix, updated_unix)
                   VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)""",
                (CLIENT_ID, *desired, now, now),
            )
        elif current == (0, CLIENT_ID, "", 0, 0, json.dumps(REDIRECT_URIS)) and browser_callback:
            db.execute(
                "UPDATE oauth2_application SET redirect_uris = ?, updated_unix = ? WHERE client_id = ?",
                (desired[-1], int(time.time()), CLIENT_ID),
            )
        elif current != desired:
            raise SystemExit(f"Existing OAuth application {CLIENT_ID} differs from the bootstrap configuration")


if __name__ == "__main__":
    health_url = os.getenv("GITEA_HEALTH_URL")
    if health_url:
        wait_for_gitea(health_url)
    register(Path(sys.argv[1]).resolve())
    print(f"Public OAuth application {CLIENT_ID} is ready")
