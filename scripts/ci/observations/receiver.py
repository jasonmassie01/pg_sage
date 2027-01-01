"""Count only actual digest headers captured by the private stdout fixture."""
import re


def family(line):
    if re.match(rb"^# pg_sage fleet digest(?:[: ]|$)", line):
        return "fleet"
    if re.match(rb"^pg_sage digest(?: \xc2\xb7 [^\r\n]+)? \(", line):
        return "daily"
    if re.match(rb"^Last 7 days(?: \xc2\xb7 [^\r\n]+)? \(", line):
        return "weekly"
    return None
