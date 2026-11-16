import json
import os
import tempfile
import unittest
import threading
from types import SimpleNamespace

from measure import Protocol


class ProtocolTests(unittest.TestCase):
    def protocol(self, contents):
        file = tempfile.TemporaryFile()
        self.addCleanup(file.close)
        file.write(contents)
        file.seek(0)
        row = {}
        return Protocol(SimpleNamespace(stdout=file), row), row

    def test_coalesced_lines_keep_order(self):
        protocol, row = self.protocol(b'{"kind":"ready"}\n{"kind":"result"}\n')
        self.assertEqual(protocol.line(), {'kind': 'ready'})
        self.assertEqual(protocol.line(), {'kind': 'result'})
        self.assertEqual(len(row['stdout_lines']), 2)
        self.assertEqual(protocol.pending, b'')

    def test_invalid_reply_retains_evidence(self):
        protocol, row = self.protocol(b'not-json\n')
        with self.assertRaises(json.JSONDecodeError):
            protocol.line()
        self.assertEqual(row['stdout_lines'], ['not-json'])

    def test_oversized_reply_is_bounded(self):
        protocol, _ = self.protocol(b'x' * 70000)
        with self.assertRaisesRegex(RuntimeError, 'oversized'):
            protocol.line()
        self.assertLessEqual(len(protocol.pending), 65536 + 4096)

    def test_partial_reply_cannot_bypass_deadline(self):
        reader, writer = os.pipe()
        file = os.fdopen(reader, 'rb', buffering=0)
        self.addCleanup(file.close)
        os.write(writer, b'{"kind":')
        protocol = Protocol(SimpleNamespace(stdout=file), {})
        errors = []
        def read():
            try:
                protocol.line(timeout=.03)
            except Exception as exc:
                errors.append(exc)
        thread = threading.Thread(target=read)
        thread.start()
        try:
            thread.join(timeout=1)
            self.assertFalse(thread.is_alive(), 'partial line bypassed deadline')
            self.assertEqual(len(errors), 1)
            self.assertIn('timeout', str(errors[0]))
            self.assertEqual(protocol.pending, b'{"kind":')
        finally:
            os.close(writer)
            thread.join(timeout=2)

    def test_eof_during_reply_fails(self):
        protocol, _ = self.protocol(b'{"kind":')
        with self.assertRaisesRegex(RuntimeError, 'closed stdout'):
            protocol.line()


if __name__ == '__main__':
    unittest.main()
