"""Keep-alive connection pool for every upstream.

open() replaces urllib.request.urlopen for them: same return shape (status, headers, read/read1/readline/iteration) and the
same HTTPError on status >= 400, but the TCP+TLS connection is reused (~120 ms saved per request on a remote host).
A connection goes back to the pool only after its body was read to the end; one abandoned mid-stream (client hung up) is closed.
Redirects are not followed (none expected from these APIs).
"""
import http.client, threading, time, urllib.error, urllib.parse

IDLE_TTL, MAX_IDLE = 25.0, 8  # servers drop idle connections after ~60 s; a stale pick is also retried once
_pool, _lock = {}, threading.Lock()


def _take(key):
    now = time.monotonic()
    with _lock:
        idle = _pool.get(key, [])
        while idle:
            conn, at = idle.pop()
            if now - at < IDLE_TTL:
                return conn
            conn.close()
    return None


def _give(key, conn):
    with _lock:
        idle = _pool.setdefault(key, [])
        if len(idle) < MAX_IDLE:
            idle.append((conn, time.monotonic()))
            return
    conn.close()


class _Body:
    """Response wrapper that returns its connection to the pool once the body has been consumed."""

    def __init__(self, resp, conn, key):
        self._resp, self._conn, self._key, self._open = resp, conn, key, True
        self.status, self.reason, self.headers = resp.status, resp.reason, resp.msg

    def _end(self):
        if self._open:
            self._open = False
            if self._resp.isclosed() and not self._resp.will_close:
                _give(self._key, self._conn)
            else:
                self._conn.close()

    def _after(self, data):
        if not data or self._resp.isclosed():
            self._end()
        return data

    def read(self, n=-1):
        # Python 3.11's HTTPResponse.read(-1) reads to EOF and blocks on a keep-alive connection; None means "to the end of the body"
        return self._after(self._resp.read(None if n is None or n < 0 else n))

    def read1(self, n=-1):
        return self._after(self._resp.read1(n))

    def readline(self, n=-1):
        return self._after(self._resp.readline(n))

    def __iter__(self):
        while line := self.readline():
            yield line

    def close(self):
        if self._open:  # not read to the end: the connection state is unknown
            self._open = False
            self._conn.close()

    def __del__(self):
        try:
            self.close()
        except Exception:
            pass


def open(url, data=None, headers=None, method=None, timeout=900):
    u = urllib.parse.urlsplit(url)
    key = (u.scheme, u.netloc)
    path = u.path + (f"?{u.query}" if u.query else "")
    method = method or ("POST" if data is not None else "GET")
    cls = http.client.HTTPSConnection if u.scheme == "https" else http.client.HTTPConnection
    for attempt in (0, 1):
        conn = _take(key) if attempt == 0 else None
        reused = conn is not None
        if reused:
            conn.timeout = timeout
            conn.sock.settimeout(timeout)
        else:
            conn = cls(u.netloc, timeout=timeout)
        try:
            conn.request(method, path, body=data, headers=headers or {})
            resp = conn.getresponse()
            break
        except (ConnectionError, http.client.BadStatusLine):  # includes RemoteDisconnected
            conn.close()
            if not reused:
                raise
        except BaseException:
            conn.close()
            raise
    body = _Body(resp, conn, key)
    if resp.status >= 400:
        raise urllib.error.HTTPError(url, resp.status, resp.reason, resp.msg, body)
    return body
