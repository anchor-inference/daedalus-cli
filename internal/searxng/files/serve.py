"""Runs SearXNG for as long as a program of this machine holds a lease of it.

Written by dae when it installs SearXNG; changes made here are lost with the next installation.
"""
import json
import logging
import os
import secrets
import socket
import sys
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
ENDPOINT = os.path.join(HERE, "endpoint.json")
# How long it waits for the next program once the last is gone.
IDLE = 60.0

# Out of the group of the terminal: Ctrl+C there, or the end of the program that happened to start it,
# is not for an instance that others use.
if hasattr(os, "setsid"):
    try:
        os.setsid()
    except OSError:
        pass

mark = os.environ.pop("DAE_MARK")
lock = threading.Lock()
leases = set()
last = time.monotonic()
port = None


def hold(connection):
    """One program. Its connection closes when it ends, however it ends."""
    global last
    try:
        with lock:
            leases.add(connection)
            hello = mark + "\n" + (f"{port}\n" if port else "")
            connection.sendall(hello.encode())
        with connection.makefile("r", encoding="utf-8", errors="replace") as lines:
            for line in lines:
                if line.strip() == "stop " + mark:
                    leave()
    except OSError:
        pass
    finally:
        with lock:
            leases.discard(connection)
            last = time.monotonic()
        connection.close()


def leave():
    try:
        with open(ENDPOINT, encoding="utf-8") as file:
            if json.load(file).get("mark") == mark:
                os.remove(ENDPOINT)
    except (OSError, ValueError):
        pass
    os._exit(0)


def watch():
    while True:
        time.sleep(1)
        with lock:
            idle = not leases and time.monotonic() - last > IDLE
        if idle:
            leave()


def accept(listener):
    while True:
        connection, _ = listener.accept()
        threading.Thread(target=hold, args=(connection,), daemon=True).start()


listener = socket.create_server(("127.0.0.1", 0))
half = ENDPOINT + ".part"
with open(half, "w", encoding="utf-8") as file:
    json.dump({"lease": listener.getsockname()[1], "mark": mark}, file)
os.replace(half, ENDPOINT)
threading.Thread(target=accept, args=(listener,), daemon=True).start()
threading.Thread(target=watch, daemon=True).start()

sys.path.insert(0, os.path.join(HERE, "src"))
if os.name == "nt":
    import types

    # searx.valkeydb imports pwd for a message that only a configured Valkey prints, and Windows has no
    # such module.
    sys.modules.setdefault("pwd", types.ModuleType("pwd"))
# It refuses to start with the key of its defaults. Nothing it signs outlives it, so a new one each time.
os.environ["SEARXNG_SECRET"] = secrets.token_hex(32)

from searx.webapp import app  # noqa: E402
from werkzeug.serving import make_server  # noqa: E402

# Both name the address of every request, and with it what the person searched for.
for name in ("werkzeug", "searx.network"):
    logging.getLogger(name).setLevel(logging.ERROR)

server = make_server("127.0.0.1", 0, app, threaded=True)
with lock:
    port = server.server_port
    for connection in leases:
        try:
            connection.sendall(f"{port}\n".encode())
        except OSError:
            pass
server.serve_forever()
