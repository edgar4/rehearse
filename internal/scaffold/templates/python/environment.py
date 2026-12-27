import hmac
import shutil


def places(params):
    folder = os.path.join(params["dataDir"], params["runId"])
    return folder, folder + ".owner"


def prepare(params):
    """Creates a new, empty and private folder. The mark with the token comes
    first and goes last, so that an interrupted run can always be recognized."""
    folder, mark = places(params)
    if os.path.lexists(folder):
        raise Failure("UNSAFE_PATH", "the folder already exists")
    with open(os.open(mark, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600), "w") as f:
        f.write(params["token"])
        f.flush()
        os.fsync(f.fileno())
    try:
        os.mkdir(folder, 0o700)
    except OSError:
        os.remove(mark)  # Whatever is there is not ours.
        raise
    return {"path": folder}


def inspect(params):
    folder, mark = places(params)
    if not os.path.lexists(mark):
        return {"ownership": "unproven" if os.path.lexists(folder) else "absent"}
    with open(mark) as f:
        return {"ownership": "proven" if hmac.compare_digest(f.read(), params["token"]) else "unproven"}


def destroy(params):
    """Deletes only what carries the same token. Repeating it succeeds."""
    owned = inspect(params)["ownership"]
    if owned == "absent":
        return
    if owned != "proven":
        raise Failure("CLEANUP_INCOMPLETE", "the folder belongs to another run")
    folder, mark = places(params)
    if os.path.lexists(folder):
        shutil.rmtree(folder)
    os.remove(mark)


CAPABILITIES = ["workspace.containment", "cleanup.ownership", "limits.bytes", "limits.files"]
HANDLERS = {"environment.prepare": prepare, "environment.inspect": inspect, "environment.destroy": destroy}
