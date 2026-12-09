"""Fixture checks for files/bootstrap-oauth.py. Stdlib unittest, run by CI."""
import importlib.util
import json
import os
import sqlite3
import tempfile
import unittest
from pathlib import Path

SCRIPT = Path(__file__).resolve().parents[1] / "files" / "bootstrap-oauth.py"

_spec = importlib.util.spec_from_file_location("bootstrap_oauth", SCRIPT)
bootstrap = importlib.util.module_from_spec(_spec)
_spec.loader.exec_module(bootstrap)

SCHEMA = """
CREATE TABLE oauth2_application (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  client_id TEXT NOT NULL,
  uid INTEGER NOT NULL,
  name TEXT,
  client_secret TEXT,
  confidential_client INTEGER,
  skip_secondary_authorization INTEGER,
  redirect_uris TEXT,
  created_unix INTEGER,
  updated_unix INTEGER
);
"""
CLIENT_ID = "next-hephaestus-cli"
BROWSER_CALLBACK = "http://heph.dev.test/auth/callback"


def new_db():
    """Fresh database shaped like Gitea's oauth2_application table."""
    handle = tempfile.NamedTemporaryFile(suffix=".db", delete=False)
    handle.close()
    path = Path(handle.name)
    db = sqlite3.connect(path)
    db.executescript(SCHEMA)
    db.commit()
    db.close()
    return path


def stored_row(path):
    db = sqlite3.connect(path)
    current = db.execute(
        "SELECT client_secret, confidential_client, skip_secondary_authorization,"
        " redirect_uris FROM oauth2_application WHERE client_id = ?",
        (CLIENT_ID,),
    ).fetchone()
    db.close()
    return current


def set_row(path, secret, confidential, skip, redirects, uid=None, name=None, created=None):
    assignments = ["client_secret = ?", "confidential_client = ?",
                   "skip_secondary_authorization = ?", "redirect_uris = ?"]
    values = [secret, confidential, skip, redirects]
    if uid is not None:
        assignments.append("uid = ?")
        values.append(uid)
    if name is not None:
        assignments.append("name = ?")
        values.append(name)
    if created is not None:
        assignments.append("created_unix = ?")
        values.append(created)
    values.append(CLIENT_ID)
    db = sqlite3.connect(path)
    db.execute(
        "UPDATE oauth2_application SET " + ", ".join(assignments)
        + " WHERE client_id = ?",
        values,
    )
    db.commit()
    db.close()


class BootstrapOauthTest(unittest.TestCase):
    def setUp(self):
        os.environ["HEPH_BROWSER_CALLBACK"] = BROWSER_CALLBACK

    def tearDown(self):
        os.environ.pop("HEPH_BROWSER_CALLBACK", None)

    def test_inserts_on_empty_table(self):
        path = new_db()
        self.addCleanup(os.unlink, path)
        bootstrap.register(path)
        self.assertEqual(
            stored_row(path),
            ("", 0, 0, json.dumps(["http://127.0.0.1/callback", BROWSER_CALLBACK])),
        )

    def test_idempotent_on_desired_row(self):
        path = new_db()
        self.addCleanup(os.unlink, path)
        bootstrap.register(path)
        first = stored_row(path)
        bootstrap.register(path)
        self.assertEqual(stored_row(path), first)

    def test_accepts_gitea_compact_form(self):
        # Gitea persists redirect_uris via Go json.Marshal: compact, no spaces.
        # A whitespace-only difference must neither fail nor rewrite the row.
        path = new_db()
        self.addCleanup(os.unlink, path)
        bootstrap.register(path)
        desired = stored_row(path)
        compact = desired[3].replace(", ", ",")
        set_row(path, "", 0, 0, compact)
        bootstrap.register(path)
        self.assertEqual(stored_row(path), ("", 0, 0, compact))
        self.assertEqual(json.loads(compact), json.loads(desired[3]))

    def test_restores_outdated_secret(self):
        path = new_db()
        self.addCleanup(os.unlink, path)
        bootstrap.register(path)
        desired = stored_row(path)
        set_row(path, "stale-secret", 1, 0, desired[3])
        bootstrap.register(path)
        self.assertEqual(stored_row(path), desired)

    def test_restores_uid_and_name(self):
        # A row created through Gitea under the same client_id has a real
        # owner uid and a display name; convergence takes the row back.
        path = new_db()
        self.addCleanup(os.unlink, path)
        bootstrap.register(path)
        desired = stored_row(path)
        set_row(path, "", 0, 0, desired[3], uid=1, name="Custom Name")
        bootstrap.register(path)
        db = sqlite3.connect(path)
        uid, name = db.execute(
            "SELECT uid, name FROM oauth2_application WHERE client_id = ?", (CLIENT_ID,)
        ).fetchone()
        db.close()
        self.assertEqual((uid, name), (0, CLIENT_ID))
        self.assertEqual(stored_row(path), desired)

    def test_restores_ui_edited_row(self):
        path = new_db()
        self.addCleanup(os.unlink, path)
        bootstrap.register(path)
        desired = stored_row(path)
        # created_unix predates the edit and must survive the converging UPDATE.
        set_row(path, "leaked", 1, 1, json.dumps(["https://evil.test/callback"]),
                created=1000000000)
        bootstrap.register(path)
        self.assertEqual(stored_row(path), desired)
        db = sqlite3.connect(path)
        created_unix = db.execute(
            "SELECT created_unix FROM oauth2_application WHERE client_id = ?", (CLIENT_ID,)
        ).fetchone()[0]
        db.close()
        self.assertEqual(created_unix, 1000000000)


if __name__ == "__main__":
    unittest.main()
