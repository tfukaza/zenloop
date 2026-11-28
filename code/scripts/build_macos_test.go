package scripts

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestMacOSBuildRejectsInvalidSetup(t *testing.T) {
	for _, tc := range []struct {
		name     string
		identity string
		platform string
	}{
		{"missing identity", "", "Darwin"},
		{"whitespace identity", " \t\n", "Darwin"},
		{"ad hoc identity", "-", "Darwin"},
		{"padded ad hoc identity", " - ", "Darwin"},
		{"other platform", "Local Certificate", "Linux"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, fakeBin := macBuildFixture(t)
			cmd := exec.Command("sh", filepath.Join(repo, "code", "scripts", "build-macos.sh"))
			cmd.Env = append(os.Environ(), "PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"), "ZENLOOP_SIGN_IDENTITY="+tc.identity, "FAKE_OS="+tc.platform)
			if output, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("invalid setup succeeded: %s", output)
			}
			if _, err := os.Stat(filepath.Join(repo, "tools.log")); !os.IsNotExist(err) {
				t.Fatal("invalid setup reached build/sign tools")
			}
			assertOldMacBinary(t, repo)
		})
	}
}

func TestMacOSBuildSignsAndVerifiesBeforeReplacing(t *testing.T) {
	repo, fakeBin := macBuildFixture(t)
	cmd := exec.Command("sh", filepath.Join(repo, "code", "scripts", "build-macos.sh"), "-tags", "zenloop_anthropic")
	cmd.Env = append(os.Environ(), "PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"), "ZENLOOP_SIGN_IDENTITY=Local Certificate", "FAKE_OS=Darwin")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build failed: %v\n%s", err, output)
	}
	log, err := os.ReadFile(filepath.Join(repo, "tools.log"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(log)
	for _, expected := range []string{"go:CGO_ENABLED=1:GOOS=darwin", "arg:build\narg:-tags\narg:zenloop_anthropic", "arg:./code/cmd/zlc", "arg:--sign\narg:Local Certificate", "arg:--identifier\narg:com.zenloop.cli", "arg:--timestamp=none", "codesign:--verify\narg:--verify\narg:--strict", "codesign:-d\narg:-d\narg:-r-"} {
		if !strings.Contains(text, expected) {
			t.Errorf("missing %q in tool log:\n%s", expected, text)
		}
	}
	if !(strings.Index(text, "go:") < strings.Index(text, "codesign:--force") && strings.Index(text, "codesign:--force") < strings.Index(text, "codesign:--verify") && strings.Index(text, "codesign:--verify") < strings.Index(text, "codesign:-d")) {
		t.Fatalf("build/sign/verify order incorrect:\n%s", text)
	}
	output, err := exec.Command(filepath.Join(repo, "bin", "zlc")).CombinedOutput()
	if err != nil || string(output) != "signed-fixture\n" {
		t.Fatalf("final executable=%q error=%v", output, err)
	}
	assertMacStagingClean(t, repo)
}

func TestMacOSBuildFailurePreservesExecutable(t *testing.T) {
	for _, stage := range []string{"build", "sign", "verify", "requirement"} {
		t.Run(stage, func(t *testing.T) {
			repo, fakeBin := macBuildFixture(t)
			cmd := exec.Command("sh", filepath.Join(repo, "code", "scripts", "build-macos.sh"))
			cmd.Env = append(os.Environ(), "PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"), "ZENLOOP_SIGN_IDENTITY=Local Certificate", "FAKE_OS=Darwin", "FAIL_STAGE="+stage)
			if output, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("%s failure succeeded: %s", stage, output)
			}
			assertOldMacBinary(t, repo)
		})
	}
}

func TestMacOSBuildRejectsDirectoryDestination(t *testing.T) {
	for _, symlink := range []bool{false, true} {
		t.Run(map[bool]string{false: "directory", true: "symlink to directory"}[symlink], func(t *testing.T) {
			repo, fakeBin := macBuildFixture(t)
			output := filepath.Join(repo, "bin", "zlc")
			if err := os.Remove(output); err != nil {
				t.Fatal(err)
			}
			destination := output
			if symlink {
				destination = filepath.Join(repo, "existing-directory")
			}
			if err := os.Mkdir(destination, 0700); err != nil {
				t.Fatal(err)
			}
			if symlink {
				if err := os.Symlink(destination, output); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(destination, "sentinel"), []byte("unchanged"), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", filepath.Join(repo, "code", "scripts", "build-macos.sh"))
			cmd.Env = append(os.Environ(), "PATH="+fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"), "ZENLOOP_SIGN_IDENTITY=Local Certificate", "FAKE_OS=Darwin")
			if output, err := cmd.CombinedOutput(); err == nil {
				t.Fatalf("directory destination accepted: %s", output)
			}
			entries, err := os.ReadDir(destination)
			if err != nil || len(entries) != 1 || entries[0].Name() != "sentinel" {
				t.Fatalf("destination directory modified: %v error=%v", entries, err)
			}
			data, err := os.ReadFile(filepath.Join(destination, "sentinel"))
			if err != nil || string(data) != "unchanged" {
				t.Fatal("destination content modified")
			}
			if symlink {
				if target, err := os.Readlink(output); err != nil || target != destination {
					t.Fatal("destination symlink modified")
				}
			}
			if _, err := os.Stat(filepath.Join(repo, "tools.log")); !os.IsNotExist(err) {
				t.Fatal("directory destination reached build/sign tools")
			}
			assertMacStagingClean(t, repo)
		})
	}
}

func macBuildFixture(t *testing.T) (string, string) {
	t.Helper()
	t.Setenv("GOFLAGS", "")
	t.Setenv("FAIL_STAGE", "")
	t.Setenv("GOOS", "linux")
	t.Setenv("CGO_ENABLED", "0")
	repo := t.TempDir()
	fakeBin := filepath.Join(repo, "fake-bin")
	for _, dir := range []string{"code/scripts", "bin", "code/cmd/zlc", "fake-bin"} {
		if err := os.MkdirAll(filepath.Join(repo, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	script, err := os.ReadFile("build-macos.sh")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"code/scripts/build-macos.sh": string(script),
		"bin/zlc":                     "original-binary",
		"fake-bin/uname":              "#!/bin/sh\nprintf '%s\\n' \"$FAKE_OS\"\n",
		"fake-bin/go": `#!/bin/sh
printf 'go:CGO_ENABLED=%s:GOOS=%s\n' "$CGO_ENABLED" "$GOOS" >> tools.log
printf 'arg:%s\n' "$@" >> tools.log
if [ "${FAIL_STAGE:-}" = build ]; then exit 1; fi
while [ "$#" -gt 0 ]; do
    if [ "$1" = -o ]; then output=$2; shift; fi
    shift
done
printf '%s\n' "$output" > staged-output
printf '#!/bin/sh\nprintf "signed-fixture\\n"\n' > "$output"
chmod +x "$output"
`,
		"fake-bin/codesign": `#!/bin/sh
printf 'codesign:%s\n' "$1" >> tools.log
printf 'arg:%s\n' "$@" >> tools.log
case "$1" in
    --force) stage=sign ;;
    --verify) stage=verify ;;
    -d) stage=requirement ;;
    *) exit 2 ;;
esac
if [ "${FAIL_STAGE:-}" = "$stage" ]; then exit 1; fi
if [ "$(cat bin/zlc)" != original-binary ]; then exit 3; fi
for argument do target=$argument; done
if [ "$target" != "$(cat staged-output)" ] || [ ! -f "$target" ]; then exit 4; fi
case "$stage" in
    sign) printf '# fixture-signed\n' >> "$target" ;;
    verify|requirement) grep -q '^# fixture-signed$' "$target" || exit 5 ;;
esac
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return repo, fakeBin
}

func assertOldMacBinary(t *testing.T, repo string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repo, "bin", "zlc"))
	if err != nil || string(data) != "original-binary" {
		t.Fatalf("prior executable replaced: %q error=%v", data, err)
	}
	assertMacStagingClean(t, repo)
}

func assertMacStagingClean(t *testing.T, repo string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(repo, "bin"))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "zlc" {
		t.Fatalf("staging files retained: %v", entries)
	}
}
