"""Patch provenance tests using hostile Git metadata and ordinary Git application."""

import io
import os
from pathlib import Path
import subprocess
import tarfile
import tempfile
import unittest
from unittest import mock

import patches


def archive(entries):
    stream = io.BytesIO()
    with tarfile.open(fileobj=stream, mode="w") as tar:
        for name, value in entries:
            info = tarfile.TarInfo(name)
            if isinstance(value, str):
                info.type = tarfile.SYMTYPE
                info.linkname = value
                tar.addfile(info)
            else:
                info.size = len(value)
                tar.addfile(info, io.BytesIO(value))
    stream.seek(0)
    return stream


class SnapshotTests(unittest.TestCase):
    def test_git_metadata_and_generated_configuration_are_never_candidate_source(self):
        files = patches.read_snapshot(archive([
            ("./.git/config", b"[filter]\nmalicious"), ("./.git/HEAD", b"invalid"),
            ("./.zenloop/config.yaml", b"configuration"), ("./testbed/nested.py", b"nested"),
            ("./main.py", b"source"), ("./link", "../../outside")]))
        self.assertEqual(files, {"testbed/nested.py": ("100644", b"nested"),
                                 "main.py": ("100644", b"source"),
                                 "link": ("120000", b"../../outside")})

    def test_unsafe_and_duplicate_tar_paths_fail_without_extracting(self):
        for entries in ([("../escape", b"bad")], [("/absolute", b"bad")],
                        [("same", b"one"), ("same", b"two")]):
            with self.subTest(entries=entries), self.assertRaises(ValueError):
                patches.read_snapshot(archive(entries))

    def test_workspace_copy_has_an_outer_deadline(self):
        with mock.patch.object(patches.subprocess, "run", side_effect=subprocess.TimeoutExpired("docker", 30)) as run:
            with self.assertRaises(subprocess.TimeoutExpired):
                patches.capture("a" * 64)
        self.assertEqual(run.call_args.kwargs["timeout"], 30)


class PatchTests(unittest.TestCase):
    def test_add_delete_binary_executable_symlink_and_ignored_file_apply(self):
        before = {"delete.py": ("100644", b"old\n"), "change.py": ("100644", b"one\n"),
                  ".gitignore": ("100644", b"ignored.txt\n")}
        after = {"change.py": ("100644", b"two\n"), "new.py": ("100755", b"print('new')\n"),
                 "binary": ("100644", b"\0binary\xff"), "link": ("120000", b"change.py"),
                 ".gitignore": before[".gitignore"], "ignored.txt": ("100644", b"intentional\n")}
        patch = patches.create_patch(before, after)
        with tempfile.TemporaryDirectory() as temp:
            cwd = Path(temp)
            subprocess.run(["git", "init", "--template=", temp], check=True, capture_output=True)
            for name, (_, content) in before.items():
                (cwd / name).write_bytes(content)
            applied = subprocess.run(["git", "apply", "--binary", "-"], cwd=cwd, input=patch.encode(), capture_output=True)
            self.assertEqual(applied.returncode, 0, applied.stderr)
            self.assertFalse((cwd / "delete.py").exists())
            for name, (mode, content) in after.items():
                if mode == "120000":
                    self.assertEqual(os.readlink(cwd / name).encode(), content)
                else:
                    self.assertEqual((cwd / name).read_bytes(), content)
            self.assertTrue((cwd / "new.py").stat().st_mode & 0o111)

    def test_repository_attributes_cannot_execute_a_host_filter(self):
        with tempfile.TemporaryDirectory() as temp:
            sentinel = Path(temp) / "executed"
            attrs = ("* filter=bad diff=bad\n").encode()
            before = {".gitattributes": ("100644", attrs), "source": ("100644", b"old\n")}
            after = dict(before, source=("100644", b"new\n"))
            hostile = {"GIT_CONFIG_COUNT": "2", "GIT_CONFIG_KEY_0": "filter.bad.clean",
                       "GIT_CONFIG_VALUE_0": "touch " + str(sentinel),
                       "GIT_CONFIG_KEY_1": "diff.bad.command", "GIT_CONFIG_VALUE_1": "touch " + str(sentinel)}
            with mock.patch.dict(os.environ, hostile):
                result = patches.create_patch(before, after)
            self.assertIn("+new", result)
            self.assertFalse(sentinel.exists())

    def test_unusual_paths_payloads_and_tree_shape_changes_apply(self):
        before = {"file": ("100644", b"old"), "dir/child": ("100644", b"old"),
                  "mode": ("100644", b"unchanged")}
        after = {"file/child": ("100644", b"new"), "dir": ("100644", b"new"),
                 "mode": ("100755", b"unchanged"), "empty": ("100644", b""),
                 "link": ("120000", b"target\nname")}
        for name in ('space name', 'tab\tname', 'line\nname', 'quote"name',
                     'back\\slash', 'café'):
            after[name] = ("100644", b"\x00\xff\ncommit refs/heads/injected\ndata 99\n")
        patch = patches.create_patch(before, after)
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            subprocess.run(["git", "init", "--template=", temp], check=True, capture_output=True)
            for name, (_, contents) in before.items():
                target = root / name
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_bytes(contents)
            subprocess.run(["git", "apply", "--binary", "-"], cwd=root,
                           input=patch.encode(), check=True, capture_output=True)
            actual = {path.relative_to(root).as_posix() for path in root.rglob('*')
                      if '.git' not in path.relative_to(root).parts and (path.is_file() or path.is_symlink())}
            self.assertEqual(actual, set(after))
            for name, (mode, contents) in after.items():
                target = root / name
                if mode == "120000":
                    self.assertEqual(os.readlink(target).encode(), contents)
                else:
                    self.assertEqual(target.read_bytes(), contents)
                    self.assertEqual(bool(target.stat().st_mode & 0o111), mode == "100755")

    def test_non_utf8_text_uses_binary_patch_without_losing_bytes(self):
        before = {"source": ("100644", b"old\xff\n")}
        after = {"source": ("100755", b"new\xfe\n")}
        patch = patches.create_patch(before, after)
        self.assertIn("GIT binary patch", patch)
        with tempfile.TemporaryDirectory() as temp:
            target = Path(temp) / "source"
            target.write_bytes(before["source"][1])
            subprocess.run(["git", "init", "--template=", temp], check=True, capture_output=True)
            subprocess.run(["git", "apply", "--binary", "-"], cwd=temp,
                           input=patch.encode(), check=True, capture_output=True)
            self.assertEqual(target.read_bytes(), after["source"][1])
            self.assertTrue(target.stat().st_mode & 0o111)

    def test_invalid_snapshot_is_rejected_before_import(self):
        for name, mode in (("", "100644"), (".", "100644"), ("../escape", "100644"),
                           ("/absolute", "100644"), (".git/config", "100644"),
                           ("bad\x00name", "100644"), ("a/../b", "100644"),
                           ("source", "160000")):
            with self.subTest(name=name), mock.patch.object(patches.subprocess, "run") as run:
                run.return_value = subprocess.CompletedProcess([], 0, stdout=b"", stderr=b"")
                with self.assertRaises(ValueError):
                    patches.create_patch({}, {name: (mode, b"data")})
                self.assertFalse(any('fast-import' in call.args[0] for call in run.call_args_list))

    def test_git_process_count_does_not_grow_with_files(self):
        counts = []
        execute = subprocess.run
        for size in (1, 1000):
            before = {f"src/f{i}": ("100644", b"before") for i in range(size)}
            after = dict(before, **{"src/f0": ("100644", b"after")})
            with mock.patch.object(patches.subprocess, "run", wraps=execute) as run:
                result = patches.create_patch(before, after)
            self.assertIn("+after", result)
            counts.append(run.call_count)
        self.assertEqual(counts[0], counts[1])
        self.assertLessEqual(counts[1], 5)

    def test_identical_snapshot_returns_empty_patch(self):
        files = {"source": ("100644", b"same\n")}
        self.assertEqual(patches.create_patch(files, files), "")


if __name__ == "__main__":
    unittest.main()
