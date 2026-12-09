import json
import os
import sqlite3
import sys
import time
from contextlib import closing
from pathlib import Path

CLIENT_ID = "next-hephaestus-cli"
REDIRECT_URIS = ["http://127.0.0.1/callback"]


def register(path):
    # Gitea 1.26.2 generates client IDs through its API. Use the pinned
    # SQLite schema to install the same fixed ID on every deployment, and
    # converge uid, name, client_secret, confidential_client,
    # skip_secondary_authorization and redirect_uris back to the bootstrap
    # shape whenever Gitea or a user edits them. created_unix is kept.
    browser_callback = os.getenv("HEPH_BROWSER_CALLBACK")
    redirects = REDIRECT_URIS + ([browser_callback] if browser_callback else [])
    with closing(sqlite3.connect(path.as_uri() + "?mode=rw", uri=True, timeout=30)) as db, db:
        db.execute("BEGIN IMMEDIATE")
        row = db.execute(
            """SELECT uid, name, client_secret, confidential_client,
                      skip_secondary_authorization, redirect_uris
               FROM oauth2_application WHERE client_id = ?""",
            (CLIENT_ID,),
        ).fetchone()
        matches = False
        if row is not None:
            try:
                matches = (
                    row[0] == 0
                    and row[1] == CLIENT_ID
                    and row[2:5] == ("", 0, 0)
                    and json.loads(row[5]) == redirects
                )
            except (ValueError, TypeError):
                matches = False
        now = int(time.time())
        if row is None:
            db.execute(
                """INSERT INTO oauth2_application
                   (client_id, uid, name, client_secret, confidential_client,
                    skip_secondary_authorization, redirect_uris, created_unix, updated_unix)
                   VALUES (?, 0, ?, ?, ?, ?, ?, ?, ?)""",
                (CLIENT_ID, CLIENT_ID, "", 0, 0, json.dumps(redirects), now, now),
            )
        elif not matches:
            db.execute(
                """UPDATE oauth2_application
                   SET uid = ?, name = ?, client_secret = ?, confidential_client = ?,
                       skip_secondary_authorization = ?, redirect_uris = ?, updated_unix = ?
                   WHERE client_id = ?""",
                (0, CLIENT_ID, "", 0, 0, json.dumps(redirects), now, CLIENT_ID),
            )


if __name__ == "__main__":
    register(Path(sys.argv[1]).resolve())
    print(f"Public OAuth application {CLIENT_ID} is ready")
