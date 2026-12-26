#!/usr/bin/python3
# SPDX-License-Identifier: Apache-2.0
"""Example plugin: checks that a restored text file contains a given text.

It uses only the Python standard library and shows the whole protocol.
"""
import json
import os
import sys

IDENTITY = {
    "protocolVersion": "1",
    "name": "example.text-contains",
    "kind": "verify",
    "version": "0.1.0",
    "capabilities": [],
    "idempotent": True,
}
MAX_FRAME = 1 << 20


class Failure(Exception):
    def __init__(self, code, message, number=-32001):
        super().__init__(message)
        self.code, self.number = code, number


def no_repeats(pairs):
    value = dict(pairs)
    if len(value) != len(pairs):
        raise ValueError("repeated key")
    return value


def verify(params):
    config = params["config"]
    root = os.path.realpath(params["workspace"])
    path = os.path.realpath(os.path.join(root, config["path"]))
    if os.path.commonpath([root, path]) != root:
        raise Failure("UNSAFE_PATH", "the path leaves the workspace")
    try:
        with open(path, encoding="utf-8") as f:
            found = config["text"] in f.read(config["maxCharacters"])
    except FileNotFoundError:
        found = False
    if found:
        return {"status": "passed", "code": "OK"}
    return {"status": "failed", "code": "ASSERTION_FAILED", "message": "the text was not found"}


def handle(method, params):
    if method == "initialize":
        if "1" not in params["protocolVersions"]:
            raise Failure("VERSION_UNSUPPORTED", "only protocol version 1 is supported", -32600)
        return IDENTITY
    if method in ("validate", "shutdown"):
        return {}
    if method == "preflight":
        return {"capabilities": IDENTITY["capabilities"]}
    if method == "check.verify":
        return verify(params)
    raise Failure(None, "unknown method", -32601)


def send(message):
    sys.stdout.write(json.dumps({"jsonrpc": "2.0", **message}) + "\n")
    sys.stdout.flush()


def main():
    while True:
        line = sys.stdin.readline(MAX_FRAME + 1)
        if not line:
            return 0
        try:
            request = json.loads(line, object_pairs_hook=no_repeats)
            method = request["method"]
        except (ValueError, KeyError, TypeError):
            send({"id": "", "error": {"code": -32700, "message": "the message is not valid"}})
            return 1
        if "id" not in request:
            continue
        try:
            send({"id": request["id"], "result": handle(method, request.get("params", {}))})
        except Failure as e:
            error = {"code": e.number, "message": str(e)}
            if e.code:
                error["data"] = {"code": e.code}
            send({"id": request["id"], "error": error})
        except Exception as e:
            print(repr(e), file=sys.stderr)
            send({"id": request["id"], "error": {"code": -32001, "message": "the operation failed", "data": {"code": "ADAPTER_ERROR"}}})
        if method == "shutdown":
            return 0


sys.exit(main())
