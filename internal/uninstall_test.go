package internal

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// uninstallFixture registers package "fixture" with existing build, install
// and source directories under a temporary root.
func uninstallFixture(t *testing.T) (root, pwd string, pkg *Pkg) {
	t.Helper()
	root = t.TempDir()
	pwd = filepath.Join(root, "work")
	pkg = &Pkg{
		Name:       "fixture",
		BuildDir:   filepath.Join(root, "build"),
		InstallDir: filepath.Join(root, "install"),
		SourceDir:  filepath.Join(root, "src"),
	}
	for _, dir := range []string{pwd, pkg.BuildDir, pkg.InstallDir, pkg.SourceDir} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	old := easifem_pkgs
	t.Cleanup(func() { easifem_pkgs = old })
	easifem_pkgs = map[string]*Pkg{"fixture": pkg}
	return root, pwd, pkg
}

func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, output)
	}
}

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
}

func TestUninstallDeclineRemovesNothing(t *testing.T) {
	_, pwd, pkg := uninstallFixture(t)
	if err := writeSourceMarker(pkg.SourceDir, "example"); err != nil {
		t.Fatal(err)
	}
	for _, answer := range []string{"n\n", "\n", "", "maybe\n"} {
		var out bytes.Buffer
		if err := runUninstall([]string{"fixture"}, pwd, false, strings.NewReader(answer), &out); err != nil {
			t.Fatal(err)
		}
		for _, dir := range []string{pkg.BuildDir, pkg.InstallDir, pkg.SourceDir} {
			if !exists(dir) {
				t.Fatalf("answer %q removed %s", answer, dir)
			}
		}
		if !strings.Contains(out.String(), "Aborted") {
			t.Fatalf("answer %q: no abort message:\n%s", answer, out.String())
		}
	}
}

func TestUninstallConfirmRemovesMarkedSource(t *testing.T) {
	_, pwd, pkg := uninstallFixture(t)
	if err := writeSourceMarker(pkg.SourceDir, "example"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := runUninstall([]string{"fixture"}, pwd, false, strings.NewReader("yes\n"), &out); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{pkg.BuildDir, pkg.InstallDir, pkg.SourceDir} {
		if exists(dir) {
			t.Fatalf("%s survived:\n%s", dir, out.String())
		}
	}
}

func TestUninstallKeepsUnmarkedSourceUnlessForced(t *testing.T) {
	_, pwd, pkg := uninstallFixture(t)
	var out bytes.Buffer
	if err := runUninstall([]string{"fixture"}, pwd, false, strings.NewReader("y\n"), &out); err != nil {
		t.Fatal(err)
	}
	if exists(pkg.BuildDir) || exists(pkg.InstallDir) {
		t.Fatal("build or install directory survived")
	}
	if !exists(pkg.SourceDir) || !strings.Contains(out.String(), "keep") {
		t.Fatalf("unmarked source not kept:\n%s", out.String())
	}

	// --force removes it without reading any answer.
	out.Reset()
	if err := runUninstall([]string{"fixture"}, pwd, true, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if exists(pkg.SourceDir) {
		t.Fatal("--force kept the source")
	}
	if strings.Contains(out.String(), "Proceed?") {
		t.Fatal("--force asked for confirmation")
	}
}

func TestUninstallKeepsDirtyGitSource(t *testing.T) {
	requireGit(t)
	_, pwd, pkg := uninstallFixture(t)
	runGit(t, pkg.SourceDir, "init", "-q")
	if err := writeSourceMarker(pkg.SourceDir, "example"); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(pkg.SourceDir, ".git", easifem_source_marker)) {
		t.Fatal("marker of a git checkout is not inside .git")
	}
	if keep, reason := sourceKeepReason(pkg.SourceDir); keep {
		t.Fatalf("clean marked checkout kept: %s", reason)
	}
	if err := os.WriteFile(filepath.Join(pkg.SourceDir, "edit.f90"), nil, 0644); err != nil {
		t.Fatal(err)
	}
	plan, err := planUninstall("fixture", pwd, false)
	if err != nil {
		t.Fatal(err)
	}
	if plan.keptSource != pkg.SourceDir || plan.keptReason != "has local changes" {
		t.Fatalf("dirty checkout not kept: %+v", plan)
	}
}

func TestUninstallRejectsBeforeRemovingAnything(t *testing.T) {
	root, _, pkg := uninstallFixture(t)
	if err := writeSourceMarker(pkg.SourceDir, "example"); err != nil {
		t.Fatal(err)
	}
	// Running from inside the source directory makes it unsafe.
	if err := runUninstall([]string{"fixture"}, pkg.SourceDir, true, nil, &bytes.Buffer{}); err == nil {
		t.Fatal("removed a directory containing the current directory")
	}
	if !exists(pkg.BuildDir) || !exists(pkg.InstallDir) {
		t.Fatal("removed directories before rejecting the plan")
	}
	if err := runUninstall([]string{"fixture", "missing"}, filepath.Join(root, "work"), true, nil, &bytes.Buffer{}); err == nil {
		t.Fatal("unknown package accepted")
	}
	if !exists(pkg.BuildDir) {
		t.Fatal("removed directories before rejecting an unknown package")
	}
}

func TestUninstallNothingToRemoveDoesNotAsk(t *testing.T) {
	root := t.TempDir()
	old := easifem_pkgs
	t.Cleanup(func() { easifem_pkgs = old })
	easifem_pkgs = map[string]*Pkg{"fixture": {
		BuildDir:   filepath.Join(root, "build"),
		InstallDir: filepath.Join(root, "install"),
		SourceDir:  filepath.Join(root, "src"),
	}}
	var out bytes.Buffer
	if err := runUninstall([]string{"fixture"}, t.TempDir(), false, strings.NewReader(""), &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "Proceed?") || !strings.Contains(out.String(), "nothing to remove") {
		t.Fatalf("unexpected output:\n%s", out.String())
	}
}

func TestSourceMarkerOutsideGit(t *testing.T) {
	dir := t.TempDir()
	if err := writeSourceMarker(dir, "example"); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(dir, "."+easifem_source_marker)) {
		t.Fatal("marker missing")
	}
}

// A clone made while upstream used master keeps origin/HEAD -> origin/master
// after upstream renames it to main; refreshGitOriginHead must follow main.
func TestRefreshGitOriginHeadFollowsRenamedDefaultBranch(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	upstream := filepath.Join(root, "upstream")
	if err := os.Mkdir(upstream, 0700); err != nil {
		t.Fatal(err)
	}
	runGit(t, upstream, "init", "-q", "-b", "master")
	runGit(t, upstream, "commit", "-q", "--allow-empty", "-m", "first")
	runGit(t, root, "clone", "-q", upstream, "local")
	runGit(t, upstream, "branch", "-m", "master", "main")

	local := filepath.Join(root, "local")
	refreshGitOriginHead(local)
	cmd := exec.Command("git", "symbolic-ref", "refs/remotes/origin/HEAD")
	cmd.Dir = local
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(output)); got != "refs/remotes/origin/main" {
		t.Fatalf("origin/HEAD = %s, want refs/remotes/origin/main", got)
	}
}
