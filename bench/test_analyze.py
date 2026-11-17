import unittest
import json
import tempfile
from pathlib import Path
from unittest.mock import patch
from analyze import acceptance, interval, analyze


class StatisticsTests(unittest.TestCase):
    def rows(self, overhead):
        rows = []
        for p in ("h1", "h2"):
            for pair in range(1, 6):
                for ratio in (0, .1):
                    rows.append({"scenario": {"Group": "core", "Protocol": p, "Pair": pair, "Ratio": ratio},
                                 "valid": True, "P99": 10 * (1+overhead/100 if ratio else 1),
                                 "ErrorRate": 0, "MirrorDrop": 0, "MirrorSuccess": 1})
        return rows

    def test_known_pass_and_fail(self):
        self.assertEqual(acceptance(self.rows(2))["h1"]["status"], "pass")
        self.assertEqual(acceptance(self.rows(8))["h2"]["status"], "fail")

    def test_generator_invalid_cannot_prove_target(self):
        rows = self.rows(-10)
        rows[0]["valid"] = False
        decision = acceptance(rows)["h1"]
        self.assertEqual(decision["status"], "inconclusive")
        self.assertIsNone(decision["overhead_percent"])
        self.assertIsNone(decision["delta_ms"])
        self.assertEqual(decision["valid_pairs"], 4)
        self.assertFalse(decision["pairs"][0]["valid"])

    def test_undefined_drop_and_zero_baseline(self):
        rows = self.rows(2)
        rows[1]["MirrorDrop"] = None
        self.assertEqual(acceptance(rows)["h1"]["status"], "fail")
        rows[0]["P99"] = 0
        self.assertEqual(acceptance(rows)["h1"]["status"], "inconclusive")

    def test_no_iid_request_bootstrap(self):
        self.assertIsNone(interval([2]))
        self.assertEqual(interval([1, 1, 1])["upper"], 1)

    def test_skipping_raw_validation_cannot_pass(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            (directory / "manifest.json").write_text(json.dumps({"suite": "full"}))
            decisions = {p: {"status": "pass", "reasons": []} for p in ("h1", "h2")}
            with patch("analyze.acceptance", return_value=decisions), patch("analyze.figures"):
                result = analyze(directory, raw=False)
            self.assertFalse(result["raw_verified"])
            (directory / "REPORT.md").read_bytes().decode("utf-8")
            self.assertTrue(all(d["status"] == "inconclusive" for d in result["acceptance"].values()))


class ManifestTests(StatisticsTests):
    def test_ten_pairs_and_unplanned_protocol(self):
        rows = [r for r in self.rows(2) if r['scenario']['Protocol'] == 'h1']
        import copy
        extra = copy.deepcopy(rows)
        for r in extra:
            r['scenario']['Pair'] += 5
        decision = acceptance(rows + extra, {'h1': 10})
        self.assertEqual(decision['h1']['status'], 'pass')
        self.assertEqual(decision['h2']['status'], 'not_measured')
        self.assertEqual(acceptance(rows, {'h1': 10})['h1']['status'], 'inconclusive')

    def test_duplicate_and_wrong_pair_ids(self):
        rows = self.rows(2)
        self.assertEqual(acceptance(rows + [rows[0]])['h1']['status'], 'inconclusive')
        rows[0]['scenario']['Pair'] = 6
        self.assertEqual(acceptance(rows)['h1']['status'], 'inconclusive')


class CompletionTests(unittest.TestCase):
    def test_missing_planned_case_cannot_pass(self):
        with tempfile.TemporaryDirectory() as tmp:
            directory = Path(tmp)
            (directory / "manifest.json").write_text(json.dumps({"suite": "acceptance", "expected_pairs": {"h1": 10}, "planned_scenarios": [{"ID": "soak"}]}))
            (directory / "run-status.json").write_text(json.dumps({"completed": True}))
            decisions = {"h1": {"status": "pass", "reasons": []}, "h2": {"status": "not_measured"}}
            with patch("analyze.acceptance", return_value=decisions), patch("analyze.figures"):
                result = analyze(directory)
            self.assertEqual(result["missing_planned_cases"], ["soak"])
            self.assertEqual(result["acceptance"]["h1"]["status"], "inconclusive")
            self.assertEqual(result["acceptance"]["h2"]["status"], "not_measured")

if __name__ == "__main__":
    unittest.main()
