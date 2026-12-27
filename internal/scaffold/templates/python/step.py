import shutil


def restore(params):
    """Restores something. What is written to params["output"] is checked and
    then added to the workspace.

    To load a database instead, set executionScoped in the manifest, add an
    image to the configSchema, and use the recovery environment:

        ask("runtime.startService", {"name": "db", "image": config["image"]})
        ask("runtime.waitPort", {"service": "db", "port": 1234})
        code, output = run("db", ["load"], stdin={"artifact": config["source"]})
    """
    config = params["config"]
    target = os.path.join(params["output"], *config["destination"].split("/"))
    os.makedirs(os.path.dirname(target), exist_ok=True)
    shutil.copyfile(params["artifacts"][config["source"]], target)


CAPABILITIES = []
HANDLERS = {"step.run": restore}
