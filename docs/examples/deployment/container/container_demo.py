#!/usr/bin/env python3
"""Run the whole Code CLI in Docker with runtime environment credentials."""

import argparse
import json
import os
from pathlib import Path
import subprocess
import sys
import time
import uuid

from ..local_keychain import repository_demo as demo


def command(image, output, name, *, test_endpoint=False):
    args = ["docker", "run", "--pull=never", "--name", name, "--interactive",
            "--user", f"{os.getuid()}:{os.getgid()}", "--cap-drop=ALL",
            "--security-opt=no-new-privileges", "--env", "ANTHROPIC_API_KEY",
            "--mount", f"type=bind,src={output / 'workspace'},dst=/workspace",
            "--mount", f"type=bind,src={output / 'transcripts'},dst=/artifacts"]
    if test_endpoint:
        args += ["--add-host", "host.docker.internal:host-gateway"]
    return args + [image, "--cwd", "/workspace", "--transcript-dir",
                   "/artifacts", "--json", "--verbose"]


def run_demo(image, model, output, timeout=180, *, base_url=None):
    if not image.strip() or image.startswith("-") or not model.strip() or timeout <= 0:
        raise ValueError("an image, model, and positive timeout are required")
    if os.getuid() == 0:
        raise ValueError("run this demo as a nonroot host user")
    if not os.environ.get("ANTHROPIC_API_KEY", "").strip():
        raise ValueError("ANTHROPIC_API_KEY must be supplied through the environment")
    output = output.resolve()
    demo.prepare(output, model, source="env", base_url=base_url)
    config_path = output / "workspace/.zenloop/config.yaml"
    config = json.loads(config_path.read_text())
    config["session"]["clients"]["anthropic"]["connection"]["credential"]["variable"] = "ANTHROPIC_API_KEY"
    demo.write_json(config_path, config)
    (output / "transcripts").mkdir(mode=0o700)
    name = "zenloop-demo-" + uuid.uuid4().hex
    metadata = {"mode": "deterministic-container-http" if base_url else "live-container-env",
                "provider": "anthropic", "model": model, "credential_source": "env",
                "credential_variable": "ANTHROPIC_API_KEY", "container_name": name,
                "image": image, "host_platform": "/".join((os.uname().sysname, os.uname().machine))}
    demo.write_json(output / "run.json", metadata)
    started = time.monotonic()
    validation = {"status": "failed"}
    pending_error = None
    try:
        info = subprocess.run(["docker", "image", "inspect", image, "--format",
                               "{{.Id}} {{.Os}}/{{.Architecture}}"],
                              capture_output=True, text=True, check=True, timeout=15)
        metadata["image_identity"] = info.stdout.strip()
        demo.write_json(output / "run.json", metadata)
        with (output / "result.json").open("w") as stdout, (output / "stderr.log").open("w") as stderr:
            process = subprocess.run(command(image, output, name, test_endpoint=base_url is not None),
                                     input=demo.PROMPT, text=True, stdout=stdout, stderr=stderr,
                                     timeout=max(0.001, timeout - (time.monotonic() - started)))
        if process.returncode:
            raise ValueError("Code container failed; inspect result.json and stderr.log")
        validation = demo.validate(output, container_workspace="/workspace")
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        pending_error = ValueError(str(exc))
        validation = {"status": "failed", "error": str(exc)}
    finally:
        try:
            cleanup = subprocess.run(["docker", "rm", "--force", name],
                                     capture_output=True, text=True, timeout=15)
            if cleanup.returncode and "No such container" not in cleanup.stderr:
                raise ValueError("container cleanup failed; remove " + name)
        except (OSError, ValueError, subprocess.SubprocessError) as exc:
            validation = {"status": "failed", "error": str(exc)}
            pending_error = ValueError(str(exc))
        validation["elapsed_seconds"] = round(time.monotonic() - started, 3)
        demo.write_json(output / "validation.json", validation)
    if pending_error:
        raise pending_error
    if validation["status"] == "passed":
        try:
            (output / "report.md").write_text(json.loads((output / "result.json").read_text())["text"] + "\n")
        except (OSError, ValueError) as exc:
            validation.update(status="failed", error=str(exc))
            demo.write_json(output / "validation.json", validation)
            raise ValueError(str(exc)) from exc
    return validation


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--image", required=True)
    parser.add_argument("--model", required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--timeout", type=float, default=180)
    args = parser.parse_args()
    if os.environ.get("ZENLOOP_LIVE_TESTS") != "1":
        parser.error("set ZENLOOP_LIVE_TESTS=1 to enable this paid demo")
    try:
        print(json.dumps(run_demo(args.image, args.model, args.output, args.timeout), indent=2))
    except (OSError, ValueError) as exc:
        print(str(exc), file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
