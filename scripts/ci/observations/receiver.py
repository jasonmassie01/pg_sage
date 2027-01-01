"""Extract the private receiver's existing heading check for focused tests."""
import re


def family(line):
    if re.match(rb"^# pg_sage (?:fleet )?digest\b", line, re.I):
        return "fleet"
    return None
