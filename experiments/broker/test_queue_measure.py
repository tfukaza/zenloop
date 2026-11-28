import io
import unittest

from queue_measure import bare_drain, bare_empty, bare_fill, body, read_resp, validate_entries


class RESPTests(unittest.TestCase):
    def test_supported_values(self):
        self.assertEqual(read_resp(io.BytesIO(b"*4\r\n+OK\r\n:3\r\n$3\r\na\x00b\r\n$-1\r\n")),
                         [b"OK", 3, b"a\x00b", None])
        self.assertEqual(read_resp(io.BytesIO(b"*0\r\n")), [])

    def test_rejects_errors_and_truncation(self):
        for value in [b"", b"+OK\n", b"-WRONGTYPE\r\n", b"$4\r\nabc\r\n", b"$3\r\nabcXX",
                      b"$-2\r\n", b"*2\r\n+one\r\n", b"?bad\r\n"]:
            with self.subTest(value=value), self.assertRaises((RuntimeError, ValueError)):
                read_resp(io.BytesIO(value))


class Script:
    def __init__(self, steps):
        self.steps = list(steps)

    def command(self, *args):
        if not self.steps:
            raise AssertionError(f"unexpected command {args}")
        expected, response = self.steps.pop(0)
        if args != expected:
            raise AssertionError(f"{args} != {expected}")
        return response


class WorkloadTests(unittest.TestCase):
    def test_body_and_full_entry_validation(self):
        expected = b"00000027:" + b"b" * (1024 - 9)
        self.assertEqual(body(27, 1024), expected)
        ids = [b"1-0", b"2-0"]
        valid = [[ids[i], [b"body", body(i, 1024)]] for i in range(2)]
        validate_entries(valid, ids, 0, 1024, 64)
        bad_cases = [[], valid[::-1], valid + valid, [[b"wrong", valid[0][1]]],
                     [[ids[0], [b"other", body(0, 1024)]]]]
        for at in [0, 8, 9, 512, 1023]:
            value = bytearray(body(0, 1024))
            value[at] = ord("!")
            bad_cases.append([[ids[0], [b"body", bytes(value)]]])
        for bad in bad_cases:
            with self.subTest(bad=str(bad)[:80]), self.assertRaises(RuntimeError):
                validate_entries(bad, ids, 0, 1024, 64)

    def test_fill_and_drain(self):
        ids = [b"1-0", b"2-0"]
        script = Script([
            (("XADD", "queue", "*", "body", body(0, 1024)), ids[0]),
            (("XADD", "queue", "*", "body", body(1, 1024)), ids[1]),
            (("XRANGE", "queue", "-", "+", "COUNT", 64), [[ids[i], [b"body", body(i, 1024)]] for i in range(2)]),
            (("XDEL", "queue", *ids), 2),
            (("XLEN", "queue"), 0),
        ])
        filled, actual_ids = bare_fill(script, 1024, 2)
        self.assertEqual(filled["count"], 2)
        self.assertEqual(actual_ids, ids)
        self.assertEqual(bare_drain(script, 1024, actual_ids)["count"], 2)
        self.assertEqual(script.steps, [])

    def test_drain_rejects_no_progress_and_wrong_delete(self):
        request = ("XRANGE", "queue", "-", "+", "COUNT", 16)
        for steps in [
            [(request, [])],
            [(request, [[b"1-0", [b"body", body(0, 16384)]]]), (("XDEL", "queue", b"1-0"), 0)],
            [(request, [[b"1-0", [b"body", body(0, 16384)]]]), (("XDEL", "queue", b"1-0"), 1), (("XLEN", "queue"), 1)],
        ]:
            with self.subTest(steps=str(steps)[:80]), self.assertRaises(RuntimeError):
                bare_drain(Script(steps), 16384, [b"1-0"])

    def test_empty_reads(self):
        request = ("XRANGE", "queue", "-", "+", "COUNT", 64)
        script = Script([(request, [])] * 128)
        self.assertEqual(bare_empty(script)["count"], 128)
        self.assertEqual(script.steps, [])
        with self.assertRaises(RuntimeError):
            bare_empty(Script([(request, [[b"1-0", [b"body", b"unexpected"]]])]))


if __name__ == "__main__":
    unittest.main()
