"""Writes the hostile LDM record: 1000 identical Message 31s whose REF, VEL and
RHO blocks overlap one 60000-byte gate run (180000 gates from 60000 bytes)."""
import bz2, struct, sys

GATES = 60000
body = bytearray(128 + 28 + GATES)
struct.pack_into(">I", body, 4, 1000)          # collect ms
struct.pack_into(">H", body, 8, 20000)         # days
body[22] = 1                                   # elevation number
struct.pack_into(">H", body, 30, 3)            # block count
for i, ptr in enumerate((72, 100, 128)):
    struct.pack_into(">I", body, 32 + 4 * i, ptr)
for name, ptr in (("REF", 72), ("VEL", 100), ("RHO", 128)):
    body[ptr] = ord("D")
    body[ptr + 1 : ptr + 4] = name.encode()
    struct.pack_into(">H", body, ptr + 8, GATES)
    struct.pack_into(">h", body, ptr + 10, 2000)
    struct.pack_into(">h", body, ptr + 12, 250)
    body[ptr + 19] = 8
    struct.pack_into(">ff", body, ptr + 20, 2.0, 66.0)
body[128 + 28 :] = bytes([100 + i % 100 for i in range(GATES)])
hdr = bytearray(16)
struct.pack_into(">H", hdr, 0, (16 + len(body)) // 2)
hdr[3] = 31
msg = bytes(12) + bytes(hdr) + bytes(body)
assert (16 + len(body)) // 2 * 2 == 16 + len(body)
open(sys.argv[1], "wb").write(bz2.compress(msg * 1000, 9))
