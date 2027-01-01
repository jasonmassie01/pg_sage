"""Use the existing sandbox and binary builder with a separate study entry point."""
from pathlib import Path
import shutil

BASE = Path("e2e/journey")
HERE = Path(__file__).resolve().parent


def derive(old, new, before, after):
    path = BASE / new
    source = (BASE / old).read_text(encoding="utf8")
    if path.exists() or source.count(before) != 1:
        raise RuntimeError(f"Unexpected fixture entry point in {old}")
    path.write_text(source.replace(before, after), encoding="utf8")


derive("run.sh", "advice.sh", "python e2e/journey/runner.py",
       "python e2e/journey/advice_runner.py")
derive("runner.py", "advice_runner.py",
       "'journey.py', '--runs', count, '--quick', *sys.argv[1:]",
       "'observe.py', *sys.argv[1:]")
for f in HERE.glob("*.py"):
    if f.name != "prepare.py":
        dest = BASE / f.name
        if dest.exists():
            raise RuntimeError(f"Refusing to replace {f.name}")
        shutil.copyfile(f, dest)
