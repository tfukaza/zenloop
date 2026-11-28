#!/usr/bin/env python3
"""Run real-Valkey tests and reject a misleading pass caused by skipped cases."""

import json
import os
from pathlib import Path
import subprocess
import sys


SERVICE_PACKAGE = "github.com/tfukaza/zenloop/code/broker"
SUBPROCESS_FIXTURE = "TestBrokerServiceProcess"


def report_errors(events):
    errors = []
    service_passed = False
    for event in events:
        package = event.get("Package", "")
        test = event.get("Test", "")
        action = event.get("Action")
        if action == "skip" and (package, test) != (SERVICE_PACKAGE, SUBPROCESS_FIXTURE):
            errors.append(f"unexpected skipped case: {package} {test}".rstrip())
        if action == "fail":
            errors.append(f"failed case: {package} {test}".rstrip())
        if action == "pass" and package == SERVICE_PACKAGE and not test:
            service_passed = True
    if not service_passed:
        errors.append("Broker service package did not finish successfully")
    return errors


def events_from(lines):
    for line in lines:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            print(line, end="")
            continue
        output = event.get("Output")
        if output:
            print(output, end="")
        yield event


def main():
    binary = Path(os.environ.get("ZENLOOP_TEST_VALKEY_BINARY", ""))
    if not binary.is_absolute() or not binary.is_file() or not os.access(binary, os.X_OK):
        print("ZENLOOP_TEST_VALKEY_BINARY must name an absolute executable", file=sys.stderr)
        return 1
    directory = Path(__file__).resolve().parents[1]
    command = ["go", "test", "-race", "-count=1", "-json", "."]
    with subprocess.Popen(command, cwd=directory, stdout=subprocess.PIPE,
                          stderr=subprocess.STDOUT, text=True) as process:
        errors = report_errors(events_from(process.stdout))
        if process.wait() != 0:
            errors.append("go test exited unsuccessfully")
    for error in errors:
        print(error, file=sys.stderr)
    return int(bool(errors))


if __name__ == "__main__":
    sys.exit(main())
