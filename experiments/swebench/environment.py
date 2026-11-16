"""Pinned official SWE-bench assets and isolated, credential-free grading.

The ordinary runner needs only the standard library. The official evaluator and
its dependencies live in a private virtual environment beneath the chosen state.
"""

import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time
import urllib.request
import uuid


EVALUATOR_COMMIT = "02e7a74ffd0b707aab73d203fe87bdc7c76afc8e"
TASK_COMMIT = "3d07b464b7b311a0cbfb5ed5b2d8a3b96f84a33d"
MIN_FREE_BYTES = 12 << 30
PILOT = {
    "instance_id": "pallets__flask-4045",
    "repo": "pallets/flask",
    "base_commit": "d8c37f43724cd9fb0870f77877b7c4c7e38a19e0",
    "image": "swebench/sweb.eval.x86_64.pallets_1776_flask-4045:latest",
}
TASKS = {PILOT["instance_id"]: PILOT,
         "django__django-11333": {
             "instance_id": "django__django-11333",
             "repo": "django/django",
             "base_commit": "55b68de643b5c2d5f0a8ea7587ab3b2966021ccc",
             "image": "swebench/sweb.eval.x86_64.django_1776_django-11333:latest",
         }}


def validate_task(task):
    if task != TASKS.get(task.get("instance_id")):
        raise ValueError("task does not match a pinned benchmark task")


TASK_FILES = ("task.yaml", "tests.json", "problem_statement.md", "gold.patch",
              "test.patch", "eval.sh", "Dockerfile", "environment.yml")


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def child_environment(home):
    """Pass Docker connectivity and basic process settings, never provider keys."""
    allowed = ("PATH", "LANG", "LC_ALL", "DOCKER_HOST", "DOCKER_CONTEXT",
               "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH", "DOCKER_CONFIG")
    env = {key: os.environ[key] for key in allowed if key in os.environ}
    env.update(HOME=str(home), PYTHONNOUSERSITE="1", PIP_DISABLE_PIP_VERSION_CHECK="1",
               PIP_NO_CACHE_DIR="1", PYTHON_DOTENV_DISABLED="1",
               GIT_CONFIG_NOSYSTEM="1", GIT_CONFIG_GLOBAL=os.devnull)
    return env


def download(url, path):
    """Fetch a single immutable-revision asset without extracting archives."""
    with urllib.request.urlopen(url, timeout=60) as response:
        path.write_bytes(response.read())


def _run(args, *, home, timeout=600, cwd=None):
    return subprocess.run(args, cwd=cwd, env=child_environment(home), timeout=timeout,
                          capture_output=True, text=True, check=True)


def _python(home):
    for candidate in ("python3.12", "python3.11", "python3.13", "python3.14", "python3.10", "python3"):
        executable = shutil.which(candidate)
        if executable:
            version = _run([executable, "-I", "-c", "import sys;print(sys.version_info.major,sys.version_info.minor)"], home=home)
            if tuple(map(int, version.stdout.split())) >= (3, 10):
                return executable
    raise ValueError("official SWE-bench evaluation requires Python 3.10 or newer")


def prepare(state, task, root):
    """Prepare one fresh pilot state, stopping before large operations on low disk.

    Existing directories are never reused. A failed or blocked setup remains on
    disk with diagnostics; create a new state directory for the next attempt.
    """
    validate_task(task)
    state = Path(state).resolve()
    state.mkdir(mode=0o700, parents=True, exist_ok=False)
    setup = {"status": "failed", "task": dict(task), "evaluator_commit": EVALUATOR_COMMIT,
             "task_commit": TASK_COMMIT, "state": str(state), "zenloop_source": str(Path(root).resolve())}
    started = time.monotonic()
    try:
        setup["free_bytes"] = shutil.disk_usage(state).free
        setup["required_free_bytes"] = MIN_FREE_BYTES
        if setup["free_bytes"] < MIN_FREE_BYTES:
            setup["status"] = "blocked"
            raise ValueError("at least 12 GiB of free disk space is required before preparing SWE-bench images")
        home = state / "evaluation-home"
        home.mkdir(mode=0o700)
        interpreter = _python(home)
        task_dir = state / "tasks" / "tasks" / task["instance_id"]
        task_dir.mkdir(parents=True)
        base = "https://raw.githubusercontent.com/SWE-bench/swe-bench-tasks/" + TASK_COMMIT + "/tasks/" + task["instance_id"] + "/"
        for filename in TASK_FILES:
            download(base + filename, task_dir / filename)
        setup["task_repo"] = str(state / "tasks")
        setup["task_dir"] = str(task_dir)
        setup["task_sha256"] = {name: hashlib.sha256((task_dir / name).read_bytes()).hexdigest() for name in TASK_FILES}

        evaluator = state / "evaluator"
        _run(["git", "init", str(evaluator)], home=home)
        _run(["git", "-C", str(evaluator), "remote", "add", "origin", "https://github.com/SWE-bench/SWE-bench.git"], home=home)
        _run(["git", "-C", str(evaluator), "fetch", "--depth", "1", "origin", EVALUATOR_COMMIT], home=home)
        _run(["git", "-C", str(evaluator), "checkout", "--detach", "FETCH_HEAD"], home=home)
        revision = _run(["git", "-C", str(evaluator), "rev-parse", "HEAD"], home=home).stdout.strip()
        if revision != EVALUATOR_COMMIT:
            raise ValueError("evaluator revision does not match the pinned commit")
        _run([interpreter, "-I", "-m", "venv", str(state / "venv")], home=home)
        python = state / "venv" / "bin" / "python"
        setup["python"] = str(python)
        _run([str(python), "-I", "-m", "pip", "install", str(evaluator)], home=home, timeout=1200)
        locked = _run([str(python), "-I", "-m", "pip", "freeze", "--all"], home=home).stdout
        (state / "requirements.lock").write_text(locked, encoding="utf-8")
        setup["dependencies_sha256"] = hashlib.sha256(locked.encode()).hexdigest()

        inspection = subprocess.run(["docker", "image", "inspect", task["image"]],
                                    env=child_environment(home), capture_output=True, text=True, timeout=30)
        if inspection.returncode:
            _run(["docker", "pull", "--platform", "linux/amd64", task["image"]], home=home, timeout=1200)
            inspection = _run(["docker", "image", "inspect", task["image"]], home=home, timeout=30)
        image = json.loads(inspection.stdout)[0]
        if image.get("Os") != "linux" or image.get("Architecture") != "amd64":
            raise ValueError("official pilot image must be linux/amd64")
        if not re.fullmatch(r"sha256:[a-f0-9]{64}", image.get("Id", "")):
            raise ValueError("Docker did not return an immutable image ID")
        digests = image.get("RepoDigests") or []
        if not digests:
            raise ValueError("official image has no registry digest")
        setup.update(image_identity=image["Id"], image_digest=digests[0],
                     image_platform="linux/amd64", image_size_bytes=image.get("Size"))
        setup["status"] = "ready"
        return setup
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        setup["error"] = str(exc)
        raise ValueError(str(exc)) from exc
    finally:
        setup["elapsed_seconds"] = round(time.monotonic() - started, 3)
        write_json(state / "setup.json", setup)


def classify_grade(report, observed, expected, *, baseline=False):
    """Require observed test cases; setup errors cannot masquerade as a baseline."""
    failure = lambda message: {"status": "error", "error": message}
    f2p, p2p = expected.get("FAIL_TO_PASS"), expected.get("PASS_TO_PASS")
    if not f2p or not p2p or not report.get("patch_successfully_applied"):
        return failure("official evaluation did not produce usable test results")
    if any(test not in observed for test in f2p + p2p):
        return failure("official evaluation is missing expected test cases")
    if any(observed[test] == "ERROR" for test in f2p + p2p):
        return failure("official evaluation reported setup or collection errors")
    p2p_ok = all(observed[test] in ("PASSED", "XFAIL", "SKIPPED") for test in p2p)
    f2p_ok = all(observed[test] in ("PASSED", "XFAIL") for test in f2p)
    if baseline:
        if not p2p_ok or not all(observed[test] == "FAILED" for test in f2p):
            return failure("unchanged baseline must fail the expected regressions and preserve existing tests")
        return {"status": "baseline_verified"}
    if report.get("resolved") and not (f2p_ok and p2p_ok):
        return failure("official resolved flag disagrees with observed test outcomes")
    return {"status": "resolved" if report.get("resolved") else "unresolved"}


def load_setup(state):
    state = Path(state).resolve()
    setup = json.loads((state / "setup.json").read_text())
    if setup.get("status") != "ready":
        raise ValueError("SWE-bench state is not prepared; inspect setup.json")
    validate_task(setup.get("task", {}))
    if not re.fullmatch(r"sha256:[a-f0-9]{64}", setup.get("image_identity", "")):
        raise ValueError("prepared state does not identify the pinned pilot and image")
    if set(setup.get("task_sha256", {})) != set(TASK_FILES):
        raise ValueError("prepared state is missing task checksums")
    for name, digest in setup.get("task_sha256", {}).items():
        if name not in TASK_FILES or hashlib.sha256((Path(setup["task_dir"]) / name).read_bytes()).hexdigest() != digest:
            raise ValueError("prepared task assets changed: " + name)
    return setup


def _cleanup(container_name, home):
    inspect = subprocess.run(["docker", "container", "inspect", "--format", "{{.Id}}", container_name],
                             env=child_environment(home), capture_output=True, text=True, timeout=20)
    if inspect.returncode:
        if "No such" in inspect.stderr:
            return
        raise ValueError("could not verify evaluator container cleanup: " + inspect.stderr.strip())
    identity = inspect.stdout.strip()
    if not re.fullmatch(r"[a-f0-9]{64}", identity):
        raise ValueError("Docker returned an invalid evaluator container ID")
    _run(["docker", "rm", "--force", identity], home=home, timeout=20)


def evaluate(state, patch, output, label, *, baseline=False, timeout=600):
    """Grade one patch in a fresh official container and retain every diagnostic."""
    setup = load_setup(state)
    output = Path(output).resolve()
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    if not isinstance(patch, str) or timeout <= 0:
        raise ValueError("patch must be text and evaluation timeout must be positive")
    run_id = "zenloop-pilot-" + uuid.uuid4().hex
    container_name = "sweb.eval." + setup["task"]["instance_id"].lower() + "." + run_id
    request = {"setup": setup, "patch": patch, "run_id": run_id, "baseline": baseline,
               "timeout": timeout, "label": label, "output": str(output)}
    write_json(output / "request.json", request)
    result = {"status": "error", "run_id": run_id, "container_name": container_name}
    started = time.monotonic()
    if not patch.strip() and not baseline:
        result.update(status="unresolved", reason="empty patch", elapsed_seconds=0)
        write_json(output / "grade.json", result)
        return result
    home = Path(state).resolve() / "evaluation-home"
    try:
        with (output / "stdout.log").open("w") as stdout, (output / "stderr.log").open("w") as stderr:
            subprocess.run([setup["python"], "-I", str(Path(__file__).resolve()), "_grade", str(output / "request.json")],
                           cwd=output, env=child_environment(home), stdout=stdout, stderr=stderr,
                           timeout=timeout + 60, check=True)
        bridge = json.loads((output / "official.json").read_text())
        result.update(classify_grade(bridge["report"], bridge["observed"], bridge["expected"], baseline=baseline))
        result["official"] = bridge
    except (OSError, ValueError, KeyError, subprocess.SubprocessError) as exc:
        result["error"] = "official evaluation failed: " + str(exc)
    finally:
        try:
            _cleanup(container_name, home)
        except (OSError, ValueError, subprocess.SubprocessError) as exc:
            result.update(status="error", cleanup_error=str(exc))
        result["elapsed_seconds"] = round(time.monotonic() - started, 3)
        write_json(output / "grade.json", result)
    return result


CANDIDATE_COMMANDS = {
    "django__django-11333": ["python", "tests/runtests.py", "urlpatterns", "--parallel=1", "-v", "2"],
}


def validate_candidate(state, patch, output, *, timeout=180):
    """Run the complete candidate's tests without the official test-file reset."""
    setup = load_setup(state)
    command = CANDIDATE_COMMANDS.get(setup["task"]["instance_id"])
    if command is None:
        return {"status": "unavailable", "reason": "no qualified candidate test command"}
    output = Path(output).resolve()
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    name = "zenloop-candidate-" + uuid.uuid4().hex
    home = Path(state).resolve() / "evaluation-home"
    result = {"status": "error", "command": command}
    started = time.monotonic()
    args = ["docker", "create", "--pull=never", "--platform", "linux/amd64",
            "--name", name, "--network=none", "--user", f"{os.getuid()}:{os.getgid()}",
            "--cap-drop=ALL", "--security-opt=no-new-privileges", "--workdir", "/testbed"]
    for key, value in {"LANG": "C.UTF-8", "LC_ALL": "C.UTF-8", "PYTHONIOENCODING": "utf-8",
                       "GIT_CONFIG_GLOBAL": "/dev/null", "GIT_CONFIG_NOSYSTEM": "1",
                       "PYTHONDONTWRITEBYTECODE": "1"}.items():
        args += ["--env", key + "=" + value]
    try:
        _run(args + [setup["solver_image"]], home=home)
        _run(["docker", "start", name], home=home)
        _run(["docker", "exec", name, "python", "-c", "print('Unicode: \u2713')"], home=home)
        if patch:
            subprocess.run(["docker", "exec", "--interactive", name, "git", "-c", "safe.directory=/testbed", "apply", "--binary", "-"],
                           input=patch.encode("utf-8"), capture_output=True, check=True,
                           timeout=30, env=child_environment(home))
        with (output / "stdout.log").open("w") as stdout, (output / "stderr.log").open("w") as stderr:
            process = subprocess.run(["docker", "exec", name, *command], stdout=stdout, stderr=stderr,
                                     timeout=timeout, env=child_environment(home))
        result.update(status="passed" if process.returncode == 0 else "failed", returncode=process.returncode)
    except subprocess.TimeoutExpired:
        result.update(status="timeout", error="candidate validation exceeded its deadline")
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        result["error"] = str(exc)
        if isinstance(exc, subprocess.CalledProcessError):
            error = exc.stderr or b""
            if isinstance(error, str):
                error = error.encode("utf-8")
            (output / "setup-stderr.log").write_bytes(error)
    finally:
        try:
            _cleanup(name, home)
        except (OSError, ValueError, subprocess.SubprocessError) as exc:
            result.update(status="error", cleanup_error=str(exc))
        result["elapsed_seconds"] = round(time.monotonic() - started, 3)
        write_json(output / "validation.json", result)
    return result


def qualify_environment(state, output, *, timeout=600):
    """Establish unchanged-fails and reference-passes before spending model tokens."""
    setup = load_setup(state)
    output = Path(output).resolve()
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    result = {"status": "failed", "task": setup["task"]["instance_id"],
              "image_identity": setup["image_identity"]}
    try:
        result["baseline"] = evaluate(state, "", output / "baseline", "baseline", baseline=True, timeout=timeout)
        if result["baseline"]["status"] != "baseline_verified":
            raise ValueError("unchanged baseline did not qualify")
        patch = (Path(setup["task_dir"]) / "gold.patch").read_text()
        result["reference"] = evaluate(state, patch, output / "reference", "reference", timeout=timeout)
        if result["reference"]["status"] != "resolved":
            raise ValueError("official reference patch did not resolve the task")
        if setup["task"]["instance_id"] in CANDIDATE_COMMANDS:
            result["candidate_baseline"] = validate_candidate(state, "", output / "candidate-baseline", timeout=timeout)
            if result["candidate_baseline"]["status"] != "passed":
                raise ValueError("candidate test command failed on unchanged baseline")
        result["status"] = "passed"
    except (OSError, ValueError) as exc:
        result["error"] = str(exc)
    finally:
        write_json(output / "qualification.json", result)
    return result


def _grade(request_path):
    """Run only in the isolated evaluator interpreter, with no provider credentials."""
    os.environ["PYTHON_DOTENV_DISABLED"] = "1"
    import docker
    from swebench.harness.grading import get_logs_eval
    from swebench.harness.run_evaluation import run_instance
    from swebench.harness.utils import make_test_spec
    from swebench.task.repo import load_task

    request = json.loads(Path(request_path).read_text())
    setup = request["setup"]
    instance = load_task(setup["task_dir"])
    for key in ("instance_id", "repo", "base_commit"):
        if instance[key] != setup["task"][key]:
            raise ValueError("official task disagrees with manifest: " + key)
    instance["image"] = setup["image_identity"]
    spec = make_test_spec(instance)
    prediction = {"instance_id": instance["instance_id"], "model_name_or_path": "pilot",
                  "model_patch": request["patch"]}
    client = docker.from_env(timeout=30)
    try:
        result = run_instance(spec, prediction, client, request["run_id"], timeout=request["timeout"],
                              skip_patch=request["baseline"], task_repo=setup["task_repo"])
        if not result:
            raise ValueError("official evaluator produced no report; inspect logs/evaluation")
        _, report = result
        logs = Path("logs/evaluation") / request["run_id"] / "pilot" / instance["instance_id"]
        observed, found = get_logs_eval(spec, str(logs / "test_output.txt"))
        if not found:
            raise ValueError("official test output is missing or invalid")
        write_json(Path(request["output"]) / "official.json", {
            "report": report[instance["instance_id"]], "observed": observed,
            "expected": {key: instance[key] for key in ("FAIL_TO_PASS", "PASS_TO_PASS")},
            "logs": str(logs.resolve()),
        })
    finally:
        client.close()


if __name__ == "__main__":
    if len(sys.argv) == 3 and sys.argv[1] == "_grade":
        _grade(sys.argv[2])
    else:
        raise SystemExit("use run.py prepare, qualify, or compare")
