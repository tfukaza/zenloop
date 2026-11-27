"""Collect patches without trusting the solver's Git configuration or index."""

import io
import os
from pathlib import Path, PurePosixPath
import subprocess
import tarfile
import tempfile


def read_snapshot(stream):
    """Read a docker-cp tar stream as data; never extract paths or follow links."""
    files = {}
    with tarfile.open(fileobj=stream, mode="r|*") as archive:
        for member in archive:
            path = PurePosixPath(member.name)
            parts = path.parts
            if path.is_absolute() or ".." in parts:
                raise ValueError("unsafe path in workspace archive")
            if parts and parts[0] == ".":
                parts = parts[1:]
            if not parts or parts[0] == ".git" or member.isdir():
                continue
            name = PurePosixPath(*parts).as_posix()
            if name == ".zenloop/config.yaml":
                continue
            if name in files:
                raise ValueError("duplicate path in workspace archive")
            if member.issym():
                files[name] = ("120000", member.linkname.encode())
            elif member.isfile():
                mode = "100755" if member.mode & 0o111 else "100644"
                files[name] = (mode, archive.extractfile(member).read())
            elif member.islnk():
                raise ValueError("hard links in workspace archives are unsupported")
            else:
                raise ValueError("special files in workspace archives are unsupported")
    return files


def capture(container):
    process = subprocess.run(["docker", "cp", container + ":/testbed/.", "-"],
                             capture_output=True, timeout=30, check=True)
    return read_snapshot(io.BytesIO(process.stdout))


def create_patch(before, after):
    """Use a private bare object database; no solver Git metadata is executed."""
    with tempfile.TemporaryDirectory(prefix="zenloop-patch-") as temporary:
        root = Path(temporary)
        env = {"PATH": os.environ.get("PATH", ""), "HOME": str(root),
               "GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull,
               "GIT_ATTR_NOSYSTEM": "1", "GIT_CONFIG_COUNT": "0"}
        gitdir = root / "objects.git"

        def git(*args, stream=None):
            result = subprocess.run(["git", "--git-dir=" + str(gitdir), *args],
                                    stdin=stream, capture_output=True, env=env, timeout=30)
            if result.returncode:
                raise ValueError("trusted patch extraction failed: " + result.stderr.decode(errors="replace"))
            return result.stdout

        git("init", "--bare", "--template=", str(gitdir))

        def quoted_path(name):
            path = PurePosixPath(name)
            if (not path.parts or path.is_absolute() or ".." in path.parts or ".git" in path.parts
                    or "\x00" in name or path.as_posix() != name):
                raise ValueError("invalid workspace snapshot")
            encoded = name.encode("utf-8", errors="surrogateescape")
            return b'"' + b"".join(
                bytes([c]) if 32 <= c < 127 and c not in (34, 92)
                else ("\\%03o" % c).encode() for c in encoded) + b'"'

        # Validate before importing. No candidate paths are extracted on the host.
        for files in (before, after):
            for name, (mode, contents) in files.items():
                quoted_path(name)
                if mode not in ("100644", "100755", "120000") or not isinstance(contents, bytes):
                    raise ValueError("invalid workspace snapshot")

        with tempfile.TemporaryFile() as stream:
            def commit(ref, files, parent=None):
                stream.write(b"commit refs/heads/" + ref + b"\n")
                stream.write(b"committer Pilot <pilot@localhost> 0 +0000\ndata 0\n\n")
                if parent:
                    stream.write(b"from refs/heads/baseline\n")
                    for name in sorted(before.keys() - after.keys()):
                        stream.write(b"D " + quoted_path(name) + b"\n")
                for name, (mode, contents) in sorted(files.items()):
                    if parent and before.get(name) == (mode, contents):
                        continue
                    stream.write(b"M " + mode.encode() + b" inline " + quoted_path(name) + b"\n")
                    stream.write(b"data " + str(len(contents)).encode() + b"\n")
                    stream.write(contents)
                    stream.write(b"\n")
                stream.write(b"\n")

            commit(b"baseline", before)
            commit(b"candidate", after, parent=True)
            stream.write(b"done\n")
            stream.seek(0)
            git("fast-import", "--quiet", "--done", stream=stream)

        diff_args = ("diff", "--binary", "--no-ext-diff", "--no-textconv", "--src-prefix=a/",
                     "--dst-prefix=b/", "refs/heads/baseline", "refs/heads/candidate")
        raw = git(*diff_args)
        try:
            return raw.decode("utf-8")
        except UnicodeDecodeError:
            # Preserve opaque text bytes through the evaluator's Unicode patch API.
            (gitdir / "info").mkdir(exist_ok=True)
            (gitdir / "info" / "attributes").write_text("* -diff\n", encoding="ascii")
            return git(*diff_args).decode("utf-8")
