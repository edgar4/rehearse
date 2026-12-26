# SPDX-License-Identifier: Apache-2.0
"""A tiny application for tests: one database record that refers to one file."""
import http.server
import json
import os
import socket
import struct


def query(sql):
    """Return the first column of the first row, over the PostgreSQL protocol."""
    with socket.create_connection((os.environ["DATABASE_HOST"], 5432), 5) as conn:
        stream = conn.makefile("rwb")
        body = struct.pack("!i", 196608) + b"user\0postgres\0database\0app\0\0"
        stream.write(struct.pack("!i", len(body) + 4) + body)
        stream.write(b"Q" + struct.pack("!i", len(sql) + 5) + sql.encode() + b"\0")
        stream.flush()
        value = None
        ready = 0
        while ready < 2:
            kind, size = struct.unpack("!ci", stream.read(5))
            data = stream.read(size - 4)
            if kind == b"E":
                raise RuntimeError("the query failed")
            if kind == b"D" and value is None:
                length = struct.unpack("!i", data[2:6])[0]
                value = data[6 : 6 + length].decode()
            ready += kind == b"Z"
        return value


class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/health":
            return self.answer(200, {"status": "ok"})
        if self.path == "/documents/1":
            name = query("SELECT file FROM documents WHERE id = 1")
            path = os.path.join(os.environ["UPLOADS"], name)
            return self.answer(200, {"available": os.path.isfile(path)})
        self.answer(404, {})

    def answer(self, status, value):
        body = json.dumps(value).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


http.server.ThreadingHTTPServer(("", 8080), Handler).serve_forever()
