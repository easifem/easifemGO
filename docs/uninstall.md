# Command: uninstall

```sh
easifem uninstall pkgname... [--force]
easifem uninstall extpkgs [--force]
```

Remove packages: each package's configured build directory, install
directory and, when `easifem install` downloaded it, its source directory.

```text
$ easifem uninstall lis
lis:
  remove  /home/me/.easifem/build/easifem/lis
  remove  /home/me/.easifem/install/easifem/lis
  remove  /home/me/.easifem/src/easifem/lis
Proceed? [y/N]
```

The command plans every named package first, prints what it will remove and
what it keeps, then asks once. Only `y` or `yes` proceeds; anything else,
including end of input, removes nothing. Nothing is asked when there is
nothing to remove.

## Which source directories are removed

`easifem install` (without `--no-download`) writes a download marker when it
creates a package's `sourceDir`: `.git/easifem-source` in a Git checkout,
otherwise `.easifem-source`. Without `--force`, a source directory is
**kept**, with the reason printed, when:

- it has no marker: it is a local checkout, or it was downloaded by an older
  CLI version before markers existed; or
- it is a Git checkout with local changes (`git status --porcelain` is not
  empty), or its state cannot be read.

An existing directory updated by `easifem install` never gets a marker, so a
local checkout stays protected even if you install from it with downloads on.

## `--force`

`--force` removes without asking **and** removes source directories that
would otherwise be kept. It can delete a local checkout with uncommitted or
unpushed work; check the configured `sourceDir` first.

## Safety checks

Applied to every path before anything is removed; a failure aborts the whole
command:

- An empty path is refused.
- A path equal to, or containing, the current directory is refused (symlinks
  are resolved first).
- An unknown package name is an error.

`extpkgs` uses the environment's `extpkgs` list when the configuration sets
one; otherwise it selects every active plugin with `isExtPkg = true`.

Compared with [`clean`](clean.md): `clean` removes the build and install
directories without asking and never touches sources.
