# SPDX-License-Identifier: Apache-2.0
"""Synthetic shop. It keeps orders in Redis and asks an external payment
service, which the recovery replaces by this same program with the argument
"payments"."""
import json
import socket
import sys
import urllib.request
from http.server import BaseHTTPRequestHandler, HTTPServer


def redis(*command):
    with socket.create_connection(("cache", 6379), timeout=5) as s:
        s.sendall(b"*%d\r\n" % len(command) + b"".join(b"$%d\r\n%s\r\n" % (len(c), c.encode()) for c in command))
        answer = s.makefile("rb")
        size = answer.readline()
        return answer.read(int(size[1:])).decode() if size[:1] == b"$" and size[1:2] != b"-" else None


def payments():
    with urllib.request.urlopen("http://payments.example.com:8080/status", timeout=5) as answer:
        return json.load(answer)["status"]


class Shop(BaseHTTPRequestHandler):
    def do_GET(self):
        try:
            if sys.argv[1:] == ["payments"]:
                body = {"status": "stand-in"}
            elif self.path == "/ready":
                body = {"payments": payments()}
            elif self.path == "/orders/1":
                body = {"order": redis("GET", "order:1")}
            else:
                self.send_error(404)
                return
        except OSError:
            self.send_error(503)
            return
        content = json.dumps(body).encode()
        self.send_response(200)
        self.send_header("Content-Length", str(len(content)))
        self.end_headers()
        self.wfile.write(content)


HTTPServer(("", 8080), Shop).serve_forever()
