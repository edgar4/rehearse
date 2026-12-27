import hashlib
import shutil


def digest(path):
    h = hashlib.sha256()
    with open(path, "rb") as f:
        while chunk := f.read(1 << 20):
            h.update(chunk)
    return h.hexdigest()


def discover(params):
    """Selects one backup and writes nothing.

    recoveredAt is the moment that the backup represents. Leave it out if it is
    unknown. With a credential role, params["credentials"] holds the secret.
    """
    path = params["hostPaths"]["path"]
    sha256 = digest(path)
    return {"id": "sha256:" + sha256, "sizeBytes": os.path.getsize(path), "sha256": sha256, "locator": sha256}


def fetch(params):
    """Copies exactly the backup that discover selected."""
    path = params["hostPaths"]["path"]
    if digest(path) != params["point"]["locator"]:
        raise Failure("SOURCE_CHANGED", "the backup changed")
    shutil.copyfile(path, params["destination"])


CAPABILITIES = []
HANDLERS = {"source.discover": discover, "source.fetch": fetch}
