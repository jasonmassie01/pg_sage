"""Compare both trees with the same production-only analyzers on Linux."""
import os
import re
import subprocess
import tarfile
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
APP = ROOT / "sidecar"
TOOL = APP / "tools" / "unwired"


def run(*argv, cwd=TOOL, stdout=None):
    subprocess.run(argv, cwd=cwd, stdout=stdout, check=True)


def inventory(folder, build, output, baseline=False):
    dead = build / ("old.json" if baseline else "new.json")
    with dead.open("wb") as report:
        run(build / "deadcode", "-json", "./...", cwd=folder, stdout=report)
    args = [build / "unwired", "-root", folder, "-deadcode", dead]
    if baseline:
        with output.open("wb") as stream:
            run(*args, "-snapshot", stdout=stream)
    else:
        run(*args, "-base", output)


def main():
    base = os.environ["BASE"]
    if not re.fullmatch("[a-f0-9]{40}", base):
        raise ValueError("BASE must be a full commit SHA")
    with tempfile.TemporaryDirectory() as scratch:
        build = Path(scratch)
        archive = build / "previous.tar"
        run("git", "archive", "-o", archive, base, "--", "sidecar", cwd=ROOT)
        with tarfile.open(archive) as tree:
            tree.extractall(build, filter="data")
        run("go", "test", "-count=1", "-cover", "-v", "./...")
        run("go", "build", "-o", build / "unwired", ".")
        run("go", "build", "-o", build / "deadcode", "golang.org/x/tools/cmd/deadcode")
        report = build / "inventory.json"
        inventory(build / "sidecar", build, report, baseline=True)
        inventory(APP, build, report)


if __name__ == "__main__":
    main()
