"""Capture the README screenshots from a running PipelineForge server.

Uses Chromium through PyQt6-WebEngine, so no browser download is needed.
scripts/screenshots.sh prepares the data and calls this; to run it alone:

    pip install PyQt6 PyQt6-WebEngine
    QTWEBENGINE_CHROMIUM_FLAGS="--no-sandbox --disable-gpu" xvfb-run -a \\
        python3 scripts/screenshots.py http://127.0.0.1:8059 TOKEN docs/screenshots

TOKEN is the server's bootstrap token (a local, throwaway value).
"""

import json
import sys
import urllib.request
from pathlib import Path

from PyQt6.QtCore import QTimer, QUrl
from PyQt6.QtWebEngineWidgets import QWebEngineView
from PyQt6.QtWidgets import QApplication

BASE, TOKEN, OUT = sys.argv[1].rstrip("/"), sys.argv[2], Path(sys.argv[3])
OUT.mkdir(parents=True, exist_ok=True)


def api(path: str):
    req = urllib.request.Request(BASE + path, headers={"Authorization": "Bearer " + TOKEN})
    with urllib.request.urlopen(req) as res:
        return json.loads(res.read())


runs = api("/v1/runs")["runs"]
green = next(r for r in runs if r["State"] == "SUCCEEDED" and r["Cached"])
failed = next((r for r in runs if r["State"] == "FAILED"), green)

STEPS = [
    ("hash", "#/", 1600, "overview"),
    ("hash", "#/runs", 1200, "runs"),
    ("hash", f"#/runs/{green['ID']}", 2200, "run-detail"),
    ("hash", f"#/runs/{failed['ID']}", 2200, "run-failed"),
    ("hash", "#/editor", 1800, "pipeline-editor"),
    ("hash", "#/previews", 1400, "previews"),
    ("hash", "#/releases", 1400, "releases"),
    ("hash", "#/admin", 1400, "admin"),
    ("hash", "#/audit", 1200, "audit"),
]

app = QApplication(sys.argv)
view = QWebEngineView()
view.resize(1440, 960)
view.show()


def run_step(i: int = 0) -> None:
    if i == len(STEPS):
        app.quit()
        return
    kind, arg, wait, name = STEPS[i]
    view.page().runJavaScript(f"location.hash = {json.dumps(arg)}; window.scrollTo(0,0)")

    def snap() -> None:
        if name:
            view.grab().save(str(OUT / f"{name}.png"))
            print("saved", name)
        run_step(i + 1)

    QTimer.singleShot(wait, snap)


view.loadFinished.connect(lambda ok: QTimer.singleShot(1500, run_step))
view.load(QUrl(f"{BASE}/#token={TOKEN}"))
app.exec()
