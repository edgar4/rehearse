def verify(params):
    """Says whether something is true. An exception means that it is unknown."""
    config = params["config"]
    root = os.path.realpath(params["workspace"])
    path = os.path.realpath(os.path.join(root, config["path"]))
    if os.path.commonpath([root, path]) != root:
        raise Failure("UNSAFE_PATH", "the path leaves the workspace")
    if os.path.isfile(path) and os.path.getsize(path) >= config["minimumBytes"]:
        return {"status": "passed", "code": "OK"}
    return {"status": "failed", "code": "ASSERTION_FAILED", "message": "the file is missing or too small"}


CAPABILITIES = []
HANDLERS = {"check.verify": verify}
