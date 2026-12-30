---
slug: shared-storage
---

# Shared text storage

ZenLoop shares immutable text between retained messages and prepared provider requests. A prepared request references saved text and encodes only the metadata it needs. Applications can keep using the same message and request APIs while the runtime avoids building a second full copy of a large request.

## Text storage APIs

| API or value | Behavior |
| --- | --- |
| `model.NewMessage` | Prepares immutable message text once when it is constructed. |
| `model.Message.Text()` | Returns the original text, including text escaped for JSON on the wire. |
| `model.PreparedRequest` | Provides the prepared request to model callbacks and providers. |

Plain valid UTF-8 borrows the original string. Escaped text is encoded once at
message construction and retains only that quoted representation. Canonical tool
results similarly retain a prepared envelope. Native JSON is borrowed byte for
byte. Public text and tool-data inspection still returns the original values,
with decoding/allocation on demand for prepared escaped values. Invalid UTF-8 and
noncanonical tool data keep compatibility representations to preserve exact
inspection behavior.

This removes full-body serialization and duplicate retained payloads, not every
CPU operation or network copy. Preparing a message scans/escapes it once; each
request still builds metadata and its reader copies spans into bounded transport
buffers. Standard HTTP/TLS transmission still has its own buffers. Readers have
independent positions, exact ContentLength, and replay through GetBody. There is
no unsafe pointer conversion, shared mutable arena, or global buffer pool.
