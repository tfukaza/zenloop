"""Validate resource summaries using synthetic measurements, without processes."""
import copy
import unittest

from integrated_summarize import summarize


CASE = {"scenario": "history", "provider": "openai", "mode": "remote",
        "processes": 2, "agents": 4, "active": 1, "logging": False}


def trial(repeat=0):
    row = {
        "case": copy.deepcopy(CASE), "repeat": repeat,
        "client_pids": [101, 102], "fixture_pid": 201,
        "service_pid": 301, "valkey_pid": 302,
        "phases": {
            "startup": {"peak_rss": {"101": 10_000_000, "102": 11_000_000,
                                       "201": 90_000_000, "301": 50_000_000,
                                       "302": 40_000_000},
                        "simultaneous_runtime_peak_rss": 111_000_000,
                        "simultaneous_with_fixture_peak_rss": 201_000_000,
                        "first": {}, "last": {}},
            "active": {"peak_rss": {"101": 20_000_000, "102": 21_000_000,
                                      "201": 99_000_000, "301": 55_000_000,
                                      "302": 45_000_000},
                       "simultaneous_runtime_peak_rss": 141_000_000,
                       "simultaneous_with_fixture_peak_rss": 240_000_000,
                       "first": {}, "last": {}},
        },
        "closed": [{"stats": {"high_water_rss": 22_000_000, "exit_high_water_rss": 22_000_000}},
                   {"stats": {"high_water_rss": 23_000_000, "exit_high_water_rss": 23_000_000}}],
        "fixture": {"errors": []},
    }
    for name in ["idle", "retained", "shutdown"]:
        row["phases"][name] = copy.deepcopy(row["phases"]["active"])
    return row


class ResourceMeasurementTests(unittest.TestCase):
    def summarize(self, rows, repeats=1):
        return summarize(rows, [copy.deepcopy(CASE)], repeats)

    def test_shared_service_and_fixture_are_reported_separately(self):
        result = self.summarize([trial()])
        self.assertTrue(result["valid"], result["errors"])
        self.assertEqual(result["trials"], 1)
        self.assertEqual(result["maximum_client_peak_rss"], 23_000_000)

    def test_large_memory_measurements_are_valid_without_a_cap(self):
        for peak in [31_999_999, 32_000_000, 1_000_000_000]:
            with self.subTest(peak=peak):
                row = trial()
                row["closed"][1]["stats"]["high_water_rss"] = peak
                result = self.summarize([row])
                self.assertTrue(result["valid"], result["errors"])
                self.assertEqual(result["maximum_client_peak_rss"], peak)
                self.assertTrue({"ram_pass", "target_bytes", "failed_ram_trials", "gate_eligible", "full_gate_pass"}.isdisjoint(result))

    def test_sampled_startup_and_active_peaks_also_count(self):
        for phase in ["startup", "idle", "active", "retained", "shutdown"]:
            with self.subTest(phase=phase):
                row = trial()
                row["phases"][phase]["peak_rss"]["101"] = 34_000_000
                result = self.summarize([row])
                self.assertTrue(result["valid"], result["errors"])
                self.assertEqual(result["maximum_client_peak_rss"], 34_000_000)

    def test_largest_repetition_is_reported_without_averaging(self):
        rows = [trial(repeat) for repeat in range(3)]
        rows[1]["closed"][0]["stats"]["high_water_rss"] = 40_000_000
        result = self.summarize(rows, repeats=3)
        self.assertTrue(result["valid"], result["errors"])
        self.assertEqual(result["maximum_client_peak_rss"], 40_000_000)

    def test_incomplete_or_untrustworthy_trials_are_invalid(self):
        def missing_highwater(row):
            del row["closed"][0]["stats"]["high_water_rss"]

        def missing_exit_highwater(row):
            del row["closed"][0]["stats"]["exit_high_water_rss"]

        def missing_fixture(row):
            del row["fixture"]

        def missing_fixture_verification(row):
            row["fixture"] = {}

        def duplicate_pid(row):
            row["client_pids"][1] = row["client_pids"][0]

        def absent_worker(row):
            row["closed"].pop()

        def missing_sample(row):
            del row["phases"]["active"]["peak_rss"]["101"]

        def worker_error(row):
            row["error"] = "tool result mismatch"

        def fixture_error(row):
            row["fixture"]["errors"] = ["lost opaque signature"]

        for mutate in [missing_highwater, missing_exit_highwater, absent_worker, missing_sample,
                       missing_fixture, missing_fixture_verification, duplicate_pid,
                       worker_error, fixture_error]:
            with self.subTest(defect=mutate.__name__):
                row = trial()
                mutate(row)
                result = self.summarize([row])
                self.assertFalse(result["valid"])
                self.assertTrue(result["errors"])

    def test_exit_highwater_is_included(self):
        for peak in [31_999_999, 32_000_000, 1_000_000_000]:
            with self.subTest(peak=peak):
                row = trial()
                row["closed"][0]["stats"]["exit_high_water_rss"] = peak
                result = self.summarize([row])
                self.assertTrue(result["valid"], result["errors"])
                self.assertEqual(result["maximum_client_peak_rss"], peak)

    def test_every_measurement_phase_is_required(self):
        for phase in ["startup", "idle", "active", "retained", "shutdown"]:
            with self.subTest(phase=phase):
                row = trial()
                del row["phases"][phase]
                result = self.summarize([row])
                self.assertFalse(result["valid"])
                self.assertTrue(result["errors"])
                self.assertEqual(result["groups"], [])

    def test_invalid_trial_does_not_pollute_group_statistics(self):
        bad = trial(repeat=1)
        bad["error"] = "missing tool result"
        bad["closed"][0]["stats"]["exit_high_water_rss"] = 999_000_000
        result = self.summarize([trial(), bad], repeats=2)
        self.assertFalse(result["valid"])
        self.assertEqual(result["trials"], 2)
        self.assertEqual(len(result["groups"]), 1)
        self.assertEqual(result["groups"][0]["trials"], 1)
        self.assertEqual(result["groups"][0]["worst_client_peak_rss"]["max"], 23_000_000)
        self.assertEqual(result["maximum_client_peak_rss"], 23_000_000)

    def test_matrix_requires_exact_cases_and_repetitions(self):
        wrong_case = trial()
        wrong_case["case"]["provider"] = "unexpected"
        out_of_range = trial(repeat=1)
        for label, rows, repeats in [
            ("empty", [], 1),
            ("missing repetition", [trial()], 2),
            ("duplicate", [trial(), trial()], 1),
            ("unknown case", [wrong_case], 1),
            ("invalid repeat", [out_of_range], 1),
        ]:
            with self.subTest(defect=label):
                result = self.summarize(rows, repeats)
                self.assertFalse(result["valid"])
                self.assertTrue(result["errors"])



if __name__ == "__main__":
    unittest.main()
