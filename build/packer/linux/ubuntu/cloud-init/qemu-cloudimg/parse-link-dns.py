"""Print the DNS server addresses from a successful resolvectl dns link query."""

import re
import sys
from ipaddress import ip_address


link = sys.argv[1]
lines = sys.stdin.read().splitlines()
if not lines:
    sys.exit(1)

header = lines[0].split()
if (
    len(header) < 3
    or header[0] != "Link"
    or not re.fullmatch(r"[1-9][0-9]*", header[1])
    or header[2] != f"({link}):"
):
    sys.exit(1)

servers = header[3:]
for line in lines[1:]:
    if not line.startswith((" ", "\t")):
        sys.exit(1)
    servers.extend(line.split())

for server in servers:
    # The link is already identified by the header. Require bare addresses.
    if "%" in server:
        sys.exit(1)
    try:
        ip_address(server)
    except ValueError:
        sys.exit(1)

print(" ".join(servers))
