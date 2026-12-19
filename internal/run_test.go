// Copyright (C) 2026 Vikas Sharma. Licensed under the repository LICENSE.
package internal

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// This starts only a Go test helper, never CMake or a Fortran example.
func TestRunRunCmdPropagatesExitFailure(t *testing.T) {
	t.Setenv("EASIFEM_TEST_HELPER_EXIT", "1")
	err := runRunCmd([]string{os.Args[0], "-test.run=^TestRunCommandExitHelper$"}, true)
	if err == nil {
		t.Fatal("subprocess failure was discarded")
	}
}

func TestRunCommandExitHelper(t *testing.T) {
	if os.Getenv("EASIFEM_TEST_HELPER_EXIT") == "1" {
		os.Exit(7)
	}
}

// fakeCMake puts a cmake on PATH that logs its calls and creates the
// files a real configure and build would leave behind.
func fakeCMake(t *testing.T) (calls func() []string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("needs a POSIX shell")
	}
	bin := t.TempDir()
	logFile := filepath.Join(bin, "calls")
	script := `#!/bin/sh
if [ "$1" = --build ]; then
  echo "build" >>"$FAKE_CMAKE_LOG"
  printf '#!/bin/sh\necho ok 1\n' >"$2/main.out"
  chmod +x "$2/main.out"
  exit 0
fi
fresh=
while [ $# -gt 0 ]; do
  [ "$1" = -B ] && dir=$2
  [ "$1" = --fresh ] && fresh=" fresh"
  shift
done
echo "configure$fresh" >>"$FAKE_CMAKE_LOG"
mkdir -p "$dir"
touch "$dir/CMakeCache.txt" "$dir/build.ninja"
exit "${FAKE_CMAKE_EXIT:-0}"
`
	if err := os.WriteFile(filepath.Join(bin, "cmake"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_CMAKE_LOG", logFile)
	return func() []string {
		data, _ := os.ReadFile(logFile)
		_ = os.Remove(logFile)
		return strings.Fields(strings.ReplaceAll(string(data), " ", "+"))
	}
}

func TestRunSkipsUnchangedConfiguration(t *testing.T) {
	calls := fakeCMake(t)
	oldCache, oldEnv := easifem_cache, easifem_current_env_name
	t.Cleanup(func() { easifem_cache, easifem_current_env_name = oldCache, oldEnv })
	easifem_cache = Cache{INSTALL_DIRS: []string{"/i/base"}}
	easifem_current_env_name = "dev"

	dir := t.TempDir()
	build := filepath.Join(dir, "build")
	config := func(extra string) {
		t.Helper()
		text := fmt.Sprintf("BuildDir = %q\n%s\n", build, extra)
		if err := os.WriteFile(filepath.Join(dir, "runner.toml"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	check := func(what, file, want string) {
		t.Helper()
		if err := run(file, dir); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got := strings.Join(calls(), " "); got != want {
			t.Fatalf("%s: cmake calls = %q, want %q", what, got, want)
		}
	}

	config("")
	check("first run", "a.F90", "configure build")
	check("same file again", "a.F90", "build")
	check("another file", "b.F90", "configure build")
	check("back to the first file", "a.F90", "configure build")
	config(`BuildType = "Debug"`)
	check("other build type", "a.F90", "configure build")
	check("same build type", "a.F90", "build")
	config("BuildType = \"Debug\"\nCacheClean = true")
	check("cache clean", "a.F90", "configure+fresh build")
	config(`BuildType = "Debug"`)
	easifem_current_env_name = "release"
	check("other environment", "a.F90", "configure+fresh build")
	if err := os.Remove(filepath.Join(build, "build.ninja")); err != nil {
		t.Fatal(err)
	}
	check("incomplete build directory", "a.F90", "configure build")

	// A failed configuration must be repeated, also for the earlier recipe.
	t.Setenv("FAKE_CMAKE_EXIT", "3")
	if err := run("b.F90", dir); err == nil {
		t.Fatal("configuration failure was ignored")
	}
	if got := strings.Join(calls(), " "); got != "configure" {
		t.Fatalf("after a failed configuration: cmake calls = %q", got)
	}
	t.Setenv("FAKE_CMAKE_EXIT", "0")
	check("after a failure", "a.F90", "configure build")
}

func TestWriteCmakeFileKeepsIdenticalFile(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "CMakeLists.txt")
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	for _, step := range []struct {
		lines []string
		kept  bool
	}{{[]string{"a\n", "b\n"}, false}, {[]string{"a\n", "b\n"}, true}, {[]string{"a\n"}, false}} {
		if err := writeCmakeFile(step.lines, dir); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(file)
		if err != nil {
			t.Fatal(err)
		}
		if kept := info.ModTime().Equal(old); kept != step.kept {
			t.Fatalf("%q: kept = %v, want %v", step.lines, kept, step.kept)
		}
		if data, _ := os.ReadFile(file); string(data) != strings.Join(step.lines, "") {
			t.Fatalf("content = %q", data)
		}
		if err := os.Chtimes(file, old, old); err != nil {
			t.Fatal(err)
		}
	}
}

func TestBuildEnvOmitsLibraryPathOnlyOnMacOS(t *testing.T) {
	old := easifem_cache
	t.Cleanup(func() { easifem_cache = old })
	easifem_cache = Cache{LD_LIBRARY_PATH: []string{"/i/base/lib"}}
	if got := libraryPathOf(t, runtimeEnv()); got[0] != "/i/base/lib" {
		t.Fatalf("program library path = %q", got)
	}
	if runtime.GOOS == "darwin" {
		if env := buildEnv(); env != nil {
			t.Fatalf("build steps must inherit the environment, got %q", env)
		}
	} else if got := libraryPathOf(t, buildEnv()); got[0] != "/i/base/lib" {
		t.Fatalf("build library path = %q", got)
	}
}
