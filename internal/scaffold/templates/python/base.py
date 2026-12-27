#!/usr/bin/python3 -I
"""NAME for Thawtest. Edit the part above "the protocol"; keep the rest."""
#IMPORTS#


class Failure(Exception):
    """Ends the operation. The message must not contain secrets or paths."""

    def __init__(self, code, message, number=-32001):
        super().__init__(message)
        self.code, self.number = code, number


#HANDLERS#
# --- the protocol, version 2 ---

IDENTITY = {
    "protocolVersion": "2",
    "name": "NAME",
    "kind": "KIND",
    "version": "0.1.0",
    "capabilities": CAPABILITIES,
    "idempotent": True,
}
MAX_FRAME = 1 << 20
sending = threading.Lock()
arrived = threading.Condition()
waiting, answers, cancelled = set(), {}, set()


def send(message):
    with sending:
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", **message}) + "\n")
        sys.stdout.flush()


def ask(method, params):
    """Asks Thawtest for something in the recovery environment."""
    with arrived:
        request = f"p{len(waiting) + 1}"
        waiting.add(request)
    send({"id": request, "method": method, "params": params})
    with arrived:
        arrived.wait_for(lambda: request in answers)
        answer = answers.pop(request)
    if "error" in answer:
        raise Failure(answer["error"].get("data", {}).get("code", "ADAPTER_ERROR"), answer["error"]["message"])
    return answer["result"]


def run(service, command, **more):
    """Runs a program in a service and returns its exit code and output."""
    result = ask("runtime.exec", {"service": service, "command": command, **more})
    return result["exitCode"], base64.b64decode(result["stdout"])


def no_repeats(pairs):
    value = dict(pairs)
    if len(value) != len(pairs):
        raise ValueError("repeated key")
    return value


def handle(method, params):
    if method == "initialize":
        if "2" not in params["protocolVersions"]:
            raise Failure("VERSION_UNSUPPORTED", "only protocol version 2 is supported", -32600)
        return IDENTITY
    if method in ("validate", "shutdown"):
        return {}
    if method == "preflight":
        return {"capabilities": IDENTITY["capabilities"]}
    if method in HANDLERS:
        result = HANDLERS[method](params)
        if params["operationId"] in cancelled:
            raise Failure("CANCELLED", "cancelled")
        return result or {}
    raise Failure(None, "unknown method", -32601)


def serve(request):
    try:
        send({"id": request["id"], "result": handle(request["method"], request.get("params", {}))})
    except Failure as e:
        error = {"code": e.number, "message": str(e)}
        if e.code:
            error["data"] = {"code": e.code}
        send({"id": request["id"], "error": error})
    except Exception as e:
        print(repr(e), file=sys.stderr)
        send({"id": request["id"], "error": {"code": -32001, "message": "the operation failed", "data": {"code": "ADAPTER_ERROR"}}})


def main():
    while True:
        line = sys.stdin.readline(MAX_FRAME + 1)
        if not line:
            return 0
        try:
            message = json.loads(line, object_pairs_hook=no_repeats)
            known = "method" in message or message["id"] in waiting
        except (ValueError, KeyError, TypeError):
            known = False
        if not known:
            send({"id": "", "error": {"code": -32700, "message": "the message is not valid"}})
            return 1
        if "method" not in message:
            with arrived:
                answers[message["id"]] = message
                arrived.notify_all()
        elif "id" not in message:
            if message["method"] == "cancel":
                cancelled.add(message["params"]["operationId"])
        elif message["method"] in HANDLERS:
            threading.Thread(target=serve, args=(message,), daemon=True).start()
        else:
            serve(message)
            if message["method"] == "shutdown":
                return 0


status = main()
sys.stdout.flush()
os._exit(status)
