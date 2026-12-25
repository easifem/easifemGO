package internal

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

// Marker written by `easifem install` into a source directory that it created
// by downloading. Only marked sources are removed by `easifem uninstall`, so a
// local checkout that happens to live in sourceDir is never deleted.
const easifem_source_marker = "easifem-source"

var uninstallForce bool

var uninstallCmd = &cobra.Command{
	Use:   "uninstall pkgname... [--force]",
	Short: "Remove a package's build and install directories and its downloaded source, after confirmation",
	Long:  easifem_uninstall_intro,
	Args:  cobra.MinimumNArgs(1),
	ValidArgsFunction: func(
		cmd *cobra.Command,
		args []string,
		toComplete string,
	) ([]string, cobra.ShellCompDirective) {
		candidates := pkgGetAllNames()
		candidates = append(candidates, "extpkgs")
		return candidates, cobra.ShellCompDirectiveDefault
	},
	SilenceUsage:  true,
	SilenceErrors: true,
	RunE: func(cmd *cobra.Command, args []string) error {
		pwd, err := os.Getwd()
		if err != nil {
			return err
		}
		var names []string
		for _, arg := range args {
			if arg == "extpkgs" {
				names = append(names, pkgGetExtPkgs()...)
			} else {
				names = append(names, arg)
			}
		}
		return runUninstall(names, pwd, uninstallForce, os.Stdin, os.Stderr)
	},
}

// uninstallPlan lists what uninstalling one package removes and keeps.
type uninstallPlan struct {
	name       string
	remove     []string // existing directories to delete
	keptSource string   // existing source directory that is kept
	keptReason string
}

// runUninstall plans every package first, so an unknown package or an unsafe
// path aborts before anything is deleted, then asks once for confirmation.
// force skips the question and also removes sources that would be kept.
func runUninstall(names []string, pwd string, force bool, in io.Reader, out io.Writer) error {
	var plans []uninstallPlan
	total := 0
	for _, name := range names {
		plan, err := planUninstall(name, pwd, force)
		if err != nil {
			return err
		}
		plans = append(plans, plan)
		total += len(plan.remove)
	}

	for _, plan := range plans {
		fmt.Fprintf(out, "%s:\n", plan.name)
		for _, dir := range plan.remove {
			fmt.Fprintf(out, "  remove  %s\n", dir)
		}
		if plan.keptSource != "" {
			fmt.Fprintf(out, "  keep    %s (%s)\n", plan.keptSource, plan.keptReason)
		}
		if len(plan.remove) == 0 && plan.keptSource == "" {
			fmt.Fprintln(out, "  nothing to remove")
		}
	}
	if total == 0 {
		return nil
	}

	if !force {
		ok, err := confirmUninstall(in, out)
		if err != nil {
			return err
		}
		if !ok {
			fmt.Fprintln(out, "Aborted; nothing was removed.")
			return nil
		}
	}

	for _, plan := range plans {
		for _, dir := range plan.remove {
			if err := os.RemoveAll(dir); err != nil {
				return fmt.Errorf("uninstall %s: remove %s: %w", plan.name, dir, err)
			}
		}
	}
	noun := "directories"
	if total == 1 {
		noun = "directory"
	}
	fmt.Fprintf(out, "Removed %d %s.\n", total, noun)
	return nil
}

// confirmUninstall accepts only "y" or "yes"; anything else, including end
// of input, declines.
func confirmUninstall(in io.Reader, out io.Writer) (bool, error) {
	fmt.Fprint(out, "Proceed? [y/N] ")
	line, err := bufio.NewReader(in).ReadString('\n')
	if err != nil && err != io.EOF {
		return false, fmt.Errorf("read confirmation: %w", err)
	}
	if err == io.EOF {
		fmt.Fprintln(out)
	}
	answer := strings.ToLower(strings.TrimSpace(line))
	return answer == "y" || answer == "yes", nil
}

func planUninstall(name, pwd string, force bool) (uninstallPlan, error) {
	pkg, ok := easifem_pkgs[name]
	if !ok || pkg == nil {
		return uninstallPlan{}, fmt.Errorf("unknown package %q", name)
	}
	plan := uninstallPlan{name: name}

	add := func(dir string) error {
		if err := validateCleanPath(dir, pwd); err != nil {
			return fmt.Errorf("uninstall %s: %w", name, err)
		}
		if _, err := os.Lstat(dir); err == nil {
			plan.remove = append(plan.remove, dir)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("uninstall %s: %w", name, err)
		}
		return nil
	}
	for _, dir := range []string{pkg.BuildDir, pkg.InstallDir} {
		if err := add(dir); err != nil {
			return plan, err
		}
	}

	if strings.TrimSpace(pkg.SourceDir) == "" {
		return plan, nil
	}
	if _, err := os.Stat(pkg.SourceDir); os.IsNotExist(err) {
		return plan, nil
	} else if err != nil {
		return plan, fmt.Errorf("uninstall %s: %w", name, err)
	}
	if keep, reason := sourceKeepReason(pkg.SourceDir); keep && !force {
		plan.keptSource, plan.keptReason = pkg.SourceDir, reason
		return plan, nil
	}
	if err := add(pkg.SourceDir); err != nil {
		return plan, err
	}
	return plan, nil
}

// sourceKeepReason reports whether a source directory must be kept: it was
// not downloaded by `easifem install`, or it is a Git checkout with local
// changes (or whose state cannot be read).
func sourceKeepReason(dir string) (bool, string) {
	if _, err := os.Stat(sourceMarkerPath(dir)); err != nil {
		return true, "not downloaded by easifem install; remove it yourself if you no longer need it"
	}
	if !isGitCheckout(dir) {
		return false, ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "status", "--porcelain")
	cmd.Dir = dir
	output, err := cmd.Output()
	if err != nil {
		return true, fmt.Sprintf("cannot check it for local changes: %v", err)
	}
	if len(strings.TrimSpace(string(output))) > 0 {
		return true, "has local changes"
	}
	return false, ""
}

func isGitCheckout(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil && info.IsDir()
}

// sourceMarkerPath keeps the marker inside .git for Git checkouts, so it does
// not show up as an untracked file.
func sourceMarkerPath(dir string) string {
	if isGitCheckout(dir) {
		return filepath.Join(dir, ".git", easifem_source_marker)
	}
	return filepath.Join(dir, "."+easifem_source_marker)
}

func writeSourceMarker(dir, url string) error {
	content := "# Created by `easifem install`; `easifem uninstall` may remove this directory.\n" + url + "\n"
	if err := os.WriteFile(sourceMarkerPath(dir), []byte(content), 0644); err != nil {
		return fmt.Errorf("write source marker: %w", err)
	}
	return nil
}

func init() {
	uninstallCmd.Flags().BoolVar(&uninstallForce, "force", false, "remove without asking, including source directories that would otherwise be kept")
	rootCmd.AddCommand(uninstallCmd)
}
