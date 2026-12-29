"""Report every attempted case, even when the supplied evidence is incomplete."""
import json
import sys

from observations import cases, evaluate, parse


def main():
    major, index, pin = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3]
    case = cases(major)[index]
    raw = sys.stdin.read()
    record = dict(source=major, index=index, case=case, pin=pin)
    try:
        data = parse(raw)
        record["values"] = data
        grade = evaluate(major, case, pin, data)
        record["grade"] = grade
        code = int(bool(grade["issues"] or grade["uncertain"]))
    except (KeyError, TypeError, ValueError) as exc:
        record["ungraded"] = str(exc)
        if "values" not in record:
            record["raw"] = raw.splitlines()
        code = 2
    print("RECORD " + json.dumps(record, separators=(",", ":")))
    return code


if __name__ == "__main__":
    sys.exit(main())
