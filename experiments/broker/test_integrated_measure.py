"""Exercise ownership of probe processes using short local subprocesses."""
import os
import platform
import resource
import subprocess
from pathlib import Path
import sys
import tempfile
import time
import unittest
from unittest.mock import patch

import psutil

from integrated_measure import Monitor, Process


@unittest.skipUnless(hasattr(os, "killpg"), "requires POSIX process groups")
class ProcessCleanupTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)

    def process(self, source):
        process = Process([sys.executable, "-c", source], self.directory / "stderr")
        self.addCleanup(process.stop)
        return process

    def wait_zombie(self, pid):
        # This bounded lifecycle check intentionally does not reap the owned PID.
        deadline = time.monotonic() + 5
        process = psutil.Process(pid)
        while process.status() != psutil.STATUS_ZOMBIE:
            if time.monotonic() >= deadline:
                self.fail("leader did not exit before lifecycle deadline")
            time.sleep(.01)

    def assert_finished(self, child):
        _, alive = psutil.wait_procs([child], timeout=5)
        running = [p for p in alive if p.status() != psutil.STATUS_ZOMBIE]
        self.assertEqual(running, [], "exited leader left its owned child running")

    def descendant(self):
        source = """
import subprocess
import sys
child_code = "import signal,time; signal.signal(signal.SIGTERM,signal.SIG_IGN); print('ready',flush=True); time.sleep(60)"
child = subprocess.Popen([sys.executable, '-c', child_code],
                         stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                         stderr=subprocess.DEVNULL)
child.stdout.readline()
child.stdout.close()
print(child.pid, flush=True)
"""
        process = self.process(source)
        child = psutil.Process(int(process.line(timeout=5)))

        def cleanup_child():
            try:
                child.kill()
            except psutil.NoSuchProcess:
                pass
            psutil.wait_procs([child], timeout=5)

        self.addCleanup(cleanup_child)
        self.wait_zombie(process.pid)
        self.assertTrue(child.is_running())
        self.assertNotEqual(child.status(), psutil.STATUS_ZOMBIE)
        return process, child

    def test_stop_terminates_descendant_while_leader_pid_is_reserved(self):
        process, child = self.descendant()
        killpg = os.killpg

        def signal_reserved_group(pid, signal):
            self.assertEqual(psutil.Process(pid).status(), psutil.STATUS_ZOMBIE,
                             "group signal used an already reaped leader PID")
            return killpg(pid, signal)

        with patch("integrated_measure.os.killpg", side_effect=signal_reserved_group):
            process.stop()
        self.assert_finished(child)
        with patch("integrated_measure.os.killpg") as signal_group:
            process.stop()
            signal_group.assert_not_called()

    def test_reap_cleans_descendants_and_prevents_later_group_signals(self):
        process, child = self.descendant()
        peak_rss = process.reap(timeout=5)
        self.assertIsInstance(peak_rss, int)
        self.assertGreater(peak_rss, 0)
        self.assertEqual(process.proc.returncode, 0)
        self.assert_finished(child)
        with patch("integrated_measure.os.killpg") as signal_group:
            process.stop()
            signal_group.assert_not_called()

    def test_visible_external_reap_prevents_group_signals(self):
        process = self.process("pass")
        self.wait_zombie(process.pid)
        process.proc.wait(timeout=5)
        with patch("integrated_measure.os.killpg") as signal_group:
            process.stop()
            signal_group.assert_not_called()

    def test_unwrapped_target_is_owned_process(self):
        process = self.process("import sys; print('ready', flush=True); sys.stdin.readline()")
        self.assertEqual(process.line(timeout=5), "ready")
        self.assertEqual(process.target_pid(), process.pid)

    def test_stdout_eof_does_not_reap_leader(self):
        process = self.process("pass")
        with patch.object(process.proc, "poll", side_effect=AssertionError("EOF reaped leader")):
            with self.assertRaises(RuntimeError):
                process.line(timeout=5)
        self.assertIsNone(process.proc.returncode)
        self.wait_zombie(process.pid)


class MeasurementClockTests(unittest.TestCase):
    def test_clock_discontinuity_invalidates_trial_without_sleeping(self):
        for gap in [0, 2, -2, 3, -3]:
            with self.subTest(wall_minus_monotonic=gap):
                with patch("integrated_measure.threading.Thread"), \
                     patch("integrated_measure.container_memory", return_value=None), \
                     patch("integrated_measure.time.time", return_value=1000) as wall, \
                     patch("integrated_measure.time.monotonic", return_value=100) as monotonic:
                    monitor = Monitor()
                    wall.return_value = 1005 + gap
                    monotonic.return_value = 105
                    if abs(gap) > 2:
                        with self.assertRaises(RuntimeError):
                            monitor.finish()
                    else:
                        self.assertEqual(monitor.finish()["startup"]["seconds"], 5)


def gnu_time_available():
    if platform.system() != "Linux" or not Path("/usr/bin/time").is_file():
        return False
    result = subprocess.run(["/usr/bin/time", "--version"], capture_output=True,
                            text=True, timeout=5)
    return result.returncode == 0 and "GNU" in result.stdout


@unittest.skipUnless(gnu_time_available(), "requires Linux and GNU time")
class LinuxChildUsageTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.directory = Path(directory.name)

    def process(self, source):
        usage = self.directory / "child-maxrss"
        process = Process([sys.executable, "-c", source], self.directory / "stderr",
                          rusage_file=usage)
        self.addCleanup(process.stop)
        return process, usage

    def test_actual_child_peak_excludes_inherited_python_launcher_peak(self):
        padding = bytearray(64 << 20)
        for offset in range(0, len(padding), 4096):
            padding[offset] = 1
        self.assertGreaterEqual(resource.getrusage(resource.RUSAGE_SELF).ru_maxrss * 1024,
                                len(padding))
        source = """
import json
import os
import resource
import sys
print(json.dumps(dict(pid=os.getpid(), self_hwm=resource.getrusage(resource.RUSAGE_SELF).ru_maxrss * 1024)), flush=True)
sys.stdin.readline()
"""
        process, _ = self.process(source)
        ready = process.receive()
        self.assertNotEqual(ready["pid"], process.pid)
        self.assertEqual(process.target_pid(), ready["pid"])
        process.send({"done": True})
        actual_peak = process.reap(timeout=5)
        self.assertGreaterEqual(actual_peak, ready["self_hwm"])
        self.assertLess(actual_peak, len(padding))
        self.assertGreaterEqual(process.launcher_high_water_rss, len(padding))
        with patch("integrated_measure.os.killpg") as signal_group:
            process.stop()
            signal_group.assert_not_called()

    def test_invalid_child_usage_report_never_falls_back_to_launcher(self):
        for label, contents in [("missing", None), ("empty", ""),
                                ("not an integer", "invalid"), ("zero", "0")]:
            with self.subTest(report=label):
                process, usage = self.process("pass")
                process.wait_exited(timeout=5)
                if contents is None:
                    usage.unlink(missing_ok=True)
                else:
                    usage.write_text(contents)
                with self.assertRaises((RuntimeError, ValueError, OSError)):
                    process.reap(timeout=5)
                with patch("integrated_measure.os.killpg") as signal_group:
                    process.stop()
                    signal_group.assert_not_called()


if __name__ == "__main__":
    unittest.main()
