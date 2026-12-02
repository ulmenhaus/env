"""
Render an HTML file to PDF using a long-lived headless Chromium daemon.

Usage::

    from md2html.pdf import html_to_pdf
    html_to_pdf(pathlib.Path("doc.html"), pathlib.Path("doc.pdf"))

Chromium daemon
---------------
Launching ``chromium --headless`` from scratch costs 2-4 s of browser
startup on every invocation.  Instead we keep a single Chromium process
alive as a background daemon and talk to it over the Chrome DevTools
Protocol (CDP).

On first use the daemon is started automatically with::

    chromium --headless --remote-debugging-port=9222 ...

``start_new_session=True`` places it in its own process group so it is not
killed when the calling script exits or the terminal closes (no SIGHUP).
Subsequent invocations detect the open port with a non-blocking socket probe
and skip the launch entirely; the fast path has no measurable overhead.

Chrome DevTools Protocol (CDP)
-------------------------------
CDP exposes the browser's internals over two transports:

* **HTTP REST** – ``http://localhost:9222/json/*`` for tab management.
* **WebSocket** – one WS connection per tab, used to send commands and
  receive async events.

The print flow:

    1. ``PUT  /json/new``              open a fresh tab, get its WS URL
    2. WS  ``Page.enable``            subscribe to page lifecycle events
    3. WS  ``Page.navigate``          point the tab at the local HTML file
    4. WS  ``Page.loadEventFired``    wait for the page to finish loading
    5. WS  ``Page.printToPDF``        render to PDF; response carries the
                                      PDF as a base64 string
    6. ``GET  /json/close/{id}``      discard the tab when done

WebSocket client
----------------
Neither ``websocket-client`` nor ``websockets`` is guaranteed to be
installed, so the WebSocket handshake and frame codec are implemented here
using only the standard library (``socket``, ``http.client``, ``base64``).

Key points of RFC 6455:
* The opening handshake is an HTTP/1.1 GET with ``Upgrade: websocket``.
* Client→server frames MUST be masked with a random 4-byte key.
* Server→client frames are NOT masked.
* Frame header: 2 bytes (FIN/opcode + MASK/length), then optional extended
  length, then optional mask key, then payload.

Known fragility and fallback
-----------------------------
The daemon+CDP approach is faster but has several known failure modes.  If
any of these bite, the legacy one-shot invocation below can be
restored in under a minute.

1. **CDP HTTP API drift** – Google changes the CDP REST surface without
   versioning.  The ``/json/new`` endpoint already changed from GET to PUT
   once (Chromium ~112).  If you see ``405 Method Not Allowed`` or
   ``404 Not Found`` on any ``/json/*`` call, check the current spec at
   https://chromedevtools.github.io/devtools-protocol/ and update the
   method/path accordingly.

2. **``Page.loadEventFired`` never arriving** – ``cdp_recv_until`` has no
   timeout, so if the load event is never fired (e.g. a future Chrome
   change defers or renames it) the script hangs forever.  Symptom: the
   script blocks indefinitely after the navigation step.  Fix: add a
   ``socket.settimeout`` on the underlying socket, or listen for
   ``Page.frameStoppedLoading`` as an alternative event.

3. **Stale daemon** – if the Chromium process crashes after the port is
   opened but before this script runs, the socket probe returns "up" but
   subsequent CDP calls fail immediately.  Symptom: ``ConnectionRefusedError``
   or ``EOFError`` inside ``html_to_pdf``.  Fix: kill any process on port
   9222 (``fuser -k 9222/tcp``) and re-run; the script will restart the
   daemon automatically.

4. **WebSocket edge cases** – the minimal WS client skips fragmented frames
   and server-initiated close handshakes.  These have never been observed
   from Chromium's CDP, but a future version could introduce them.
   Symptom: garbled JSON or ``UnicodeDecodeError`` in ``ws.recv()``.

Fallback to legacy one-shot Chromium
--------------------------------------
If the daemon approach breaks and you need a quick fix, replace the body of
``html_to_pdf`` with the original single subprocess call::

    # Legacy fallback — slow but has no moving parts
    subprocess.run(
        ["chromium", "--headless", f"--print-to-pdf={pdf_out}", str(html_path)],
        check=True,
    )

No other changes are needed; callers are unaffected.
"""

import base64
import json
import os
import pathlib
import socket
import subprocess
import time
import urllib.request

CDP_PORT = 9222

# Resolves once every <img> has finished loading or failed, to the srcs of the
# ones that failed (complete but with no decoded pixels).
_WAIT_FOR_IMAGES_JS = """
Promise.all(Array.from(document.images, img => img.complete ? null :
    new Promise(done => { img.onload = img.onerror = done; })))
  .then(() => Array.from(document.images)
    .filter(img => img.naturalWidth === 0)
    .map(img => img.currentSrc || img.src))
"""


# ---------------------------------------------------------------------------
# Minimal WebSocket client (RFC 6455)
# ---------------------------------------------------------------------------

class _MinimalWS:
    """
    A just-enough WebSocket client for sending and receiving CDP text frames.

    Only the subset of RFC 6455 that CDP actually uses is implemented:
      - Sending masked UTF-8 text frames (client→server frames must be masked).
      - Receiving unmasked UTF-8 text frames from the server.
      - Replying to server Ping frames with a Pong (rare, but correct).
      - Sending a Close frame on shutdown.

    Fragmented messages and binary frames are not needed because CDP never
    sends them.
    """

    def __init__(self, sock: socket.socket) -> None:
        self._sock = sock

    def send(self, text: str) -> None:
        """Send one UTF-8 text frame with a random masking key."""
        payload = text.encode("utf-8")
        mask_key = os.urandom(4)
        masked = bytes(b ^ mask_key[i % 4] for i, b in enumerate(payload))

        length = len(payload)
        # Byte 0: FIN=1, RSV=000, opcode=0001 (text) → 0x81
        header = bytearray([0x81])
        # Byte 1: MASK=1, then 7-bit length (or 126/127 for extended lengths)
        if length <= 125:
            header.append(0x80 | length)
        elif length <= 65535:
            header.append(0x80 | 126)
            header += length.to_bytes(2, "big")
        else:
            header.append(0x80 | 127)
            header += length.to_bytes(8, "big")
        header += mask_key

        self._sock.sendall(bytes(header) + masked)

    def recv(self) -> str:
        """
        Block until one complete text frame arrives, return its payload.

        Ping frames are answered automatically.  A Close frame raises
        ``EOFError``.
        """
        while True:
            b0, b1 = self._recv_exact(2)
            opcode = b0 & 0x0F
            is_masked = bool(b1 & 0x80)
            length = b1 & 0x7F

            if length == 126:
                length = int.from_bytes(self._recv_exact(2), "big")
            elif length == 127:
                length = int.from_bytes(self._recv_exact(8), "big")

            mask_key = self._recv_exact(4) if is_masked else b""
            payload = bytearray(self._recv_exact(length))
            if is_masked:
                for i in range(len(payload)):
                    payload[i] ^= mask_key[i % 4]

            if opcode == 0x8:  # Close
                raise EOFError("WebSocket closed by server")

            if opcode == 0x9:  # Ping → reply with Pong (opcode 0xA)
                # Pong must echo the ping payload, masked like any client frame.
                pong_mask = os.urandom(4)
                pong_body = bytes(b ^ pong_mask[i % 4] for i, b in enumerate(payload))
                self._sock.sendall(
                    bytes([0x8A, 0x80 | len(payload)]) + pong_mask + pong_body
                )
                continue

            # opcode 0x1 (text) or 0x0 (continuation) — return as string
            return payload.decode("utf-8")

    def close(self) -> None:
        """Send a Close frame and shut down the socket."""
        try:
            # Close frame: FIN=1, opcode=0x8, MASK=1, payload length=0
            self._sock.sendall(bytes([0x88, 0x80]) + os.urandom(4))
        except OSError:
            pass
        self._sock.close()

    def _recv_exact(self, n: int) -> bytes:
        """Read exactly ``n`` bytes, blocking until they arrive."""
        buf = bytearray()
        while len(buf) < n:
            chunk = self._sock.recv(n - len(buf))
            if not chunk:
                raise EOFError("Connection closed unexpectedly")
            buf += chunk
        return bytes(buf)


def _ws_connect(ws_url: str) -> _MinimalWS:
    """
    Perform the HTTP→WebSocket upgrade handshake for ``ws_url`` and return a
    connected ``_MinimalWS``.

    ``ws_url`` is a ``ws://host:port/path`` string as returned by CDP's
    ``/json/new`` endpoint.
    """
    # Parse ws://host:port/path — no scheme-stripping needed beyond prefix.
    without_scheme = ws_url.removeprefix("ws://")
    host_port, _, path = without_scheme.partition("/")
    path = "/" + path
    host, _, port_str = host_port.partition(":")
    port = int(port_str) if port_str else 80

    sock = socket.create_connection((host, port))

    # RFC 6455 §4.1: the handshake is an HTTP/1.1 GET with specific headers.
    # The Sec-WebSocket-Key is a random 16-byte value encoded as base64; the
    # server echoes it back (hashed) in Sec-WebSocket-Accept, which we don't
    # bother verifying since we trust the local daemon.
    ws_key = base64.b64encode(os.urandom(16)).decode()
    handshake = (
        f"GET {path} HTTP/1.1\r\n"
        f"Host: {host_port}\r\n"
        f"Upgrade: websocket\r\n"
        f"Connection: Upgrade\r\n"
        f"Sec-WebSocket-Key: {ws_key}\r\n"
        f"Sec-WebSocket-Version: 13\r\n"
        "\r\n"
    )
    sock.sendall(handshake.encode())

    # Read until the end of the HTTP response headers.
    resp = b""
    while b"\r\n\r\n" not in resp:
        chunk = sock.recv(4096)
        if not chunk:
            raise EOFError("Connection closed during WebSocket handshake")
        resp += chunk

    status_line = resp.split(b"\r\n", 1)[0]
    if b"101" not in status_line:
        raise RuntimeError(
            f"WebSocket upgrade failed: {status_line.decode(errors='replace')!r}"
        )

    return _MinimalWS(sock)


# ---------------------------------------------------------------------------
# Chromium daemon
# ---------------------------------------------------------------------------

def _ensure_chromium_daemon() -> None:
    """
    Guarantee that a headless Chromium daemon is listening on ``CDP_PORT``.

    Fast path: if the port is already open, return immediately (one
    non-blocking socket probe, negligible cost).

    Slow path (first call only): launch Chromium as a detached background
    process, then poll its HTTP endpoint until it is ready.  The daemon
    outlives this process and all subsequent invocations use the fast path.
    """
    probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
    probe.settimeout(0.2)
    already_up = probe.connect_ex(("127.0.0.1", CDP_PORT)) == 0
    probe.close()
    if already_up:
        return

    subprocess.Popen(
        [
            "chromium",
            "--headless",
            f"--remote-debugging-port={CDP_PORT}",
            "--disable-gpu",
            # --no-sandbox is required when running as root (e.g. in some
            # containers) and is harmless when running as a normal user.
            "--no-sandbox",
        ],
        # start_new_session=True puts Chromium in a new process group and
        # session, so it does not receive SIGHUP when the terminal closes or
        # the parent process exits.
        start_new_session=True,
        stdin=subprocess.DEVNULL,
        stdout=subprocess.DEVNULL,
        stderr=subprocess.DEVNULL,
    )

    # Poll /json/version until the browser accepts connections.  On a warm
    # machine this typically takes well under 1 s.
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        try:
            urllib.request.urlopen(
                f"http://127.0.0.1:{CDP_PORT}/json/version", timeout=0.5
            ).read()
            return
        except Exception:
            time.sleep(0.1)

    raise RuntimeError(
        f"Chromium daemon did not become ready on port {CDP_PORT} within 10 s"
    )


def html_to_pdf(html_path: pathlib.Path, pdf_out: pathlib.Path) -> None:
    """
    Render ``html_path`` to ``pdf_out`` using the Chromium daemon, starting
    the daemon first if it is not already running.

    A fresh tab is created for each call and discarded afterwards so that the
    daemon stays clean across repeated invocations.
    """
    _ensure_chromium_daemon()
    base_url = f"http://127.0.0.1:{CDP_PORT}"

    # /json/new opens a new tab and returns JSON with the tab's id and the
    # WebSocket URL (webSocketDebuggerUrl) used to drive it.
    # Newer Chromium requires PUT here; GET returns 405 Method Not Allowed.
    req = urllib.request.Request(f"{base_url}/json/new", method="PUT")
    with urllib.request.urlopen(req) as resp:
        tab = json.loads(resp.read())

    ws = _ws_connect(tab["webSocketDebuggerUrl"])
    msg_id = 0

    def cdp_send(method: str, params: dict = None) -> int:
        nonlocal msg_id
        msg_id += 1
        ws.send(json.dumps({"id": msg_id, "method": method, "params": params or {}}))
        return msg_id

    # requestId -> url, so failures (which only carry the requestId) can be
    # reported by url.
    request_urls = {}
    failed_requests = []

    def cdp_recv_until(predicate) -> dict:
        """
        Discard incoming messages until ``predicate(msg)`` is true, recording
        failed network requests along the way.
        """
        while True:
            msg = json.loads(ws.recv())
            method = msg.get("method")
            params = msg.get("params", {})
            if method == "Network.requestWillBeSent":
                request_urls[params["requestId"]] = params["request"]["url"]
            elif method == "Network.loadingFailed":
                reason = params.get("blockedReason") or params.get("errorText")
                url = request_urls.get(params["requestId"], params["requestId"])
                failed_requests.append(f"{url}: {reason}")
            if predicate(msg):
                return msg

    try:
        # Enable Page domain events (required to receive Page.loadEventFired)
        # and Network events (to report subresources that fail to load).
        for domain in ("Page.enable", "Network.enable"):
            enable_id = cdp_send(domain)
            cdp_recv_until(lambda m: m.get("id") == enable_id)

        # Navigate the tab to the local HTML file.
        cdp_send("Page.navigate", {"url": f"file://{html_path.resolve()}"})
        # Wait for the load event rather than the navigation response; the
        # load event fires after all subresources have been fetched, which
        # is the right moment to print.
        cdp_recv_until(lambda m: m.get("method") == "Page.loadEventFired")

        # Images added or swapped in by scripts after the load event (e.g. by
        # the template's JS) aren't covered by it, so also wait for every image
        # to settle, then collect any that ended up broken.
        eval_id = cdp_send("Runtime.evaluate", {
            "expression": _WAIT_FOR_IMAGES_JS,
            "awaitPromise": True,
            "returnByValue": True,
        })
        result = cdp_recv_until(lambda m: m.get("id") == eval_id)
        broken_images = result.get("result", {}).get("result", {}).get("value") or []

        problems = [f"failed to load {failure}" for failure in failed_requests]
        problems += [f"broken image {src}" for src in broken_images]
        if problems:
            raise RuntimeError(
                f"{html_path} did not render cleanly:\n  " + "\n  ".join(problems)
            )

        # Ask Chromium to render the page as a PDF.  The response carries the
        # entire PDF as a base64-encoded string in result["data"].
        pdf_id = cdp_send("Page.printToPDF", {
            "printBackground": True,
            "preferCSSPageSize": True,
        })
        result = cdp_recv_until(lambda m: m.get("id") == pdf_id)
        if "error" in result:
            raise RuntimeError(f"Page.printToPDF failed: {result['error']}")

        pdf_out.write_bytes(base64.b64decode(result["result"]["data"]))

    finally:
        ws.close()
        # Always close the tab so idle tabs don't accumulate in the daemon.
        urllib.request.urlopen(f"{base_url}/json/close/{tab['id']}").read()
