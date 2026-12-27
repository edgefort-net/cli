package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// installMark ends every line install.sh adds to a shell's profile (tools/build_preview.py).
const installMark = "# ef, the command line for Edgefort"

var self = os.Executable // replaced in the tests

// uninstallRun takes back what the installer and "ef login" put on this computer. Nothing changes in Edgefort, except
// that the logins of this computer are disconnected.
func uninstallRun(e *env, _ []string, _ any) error {
	exe, err := self()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	stop := e.live.during("Removing ef")
	defer stop()

	logins := filepath.Join(home, ".edgefort", "logins")
	files, _ := filepath.Glob(filepath.Join(logins, "*.json"))
	left := 0
	for _, f := range files {
		if l, err := readLogin(strings.TrimSuffix(filepath.Base(f), ".json")); err == nil && l != nil && revoke(e, l) != nil {
			left++
		}
	}
	err = errors.Join(os.RemoveAll(logins), os.RemoveAll(filepath.Join(home, ".edgefort", "cache")), os.RemoveAll(checkFile(home)))
	// what makes the Tab key work
	for _, p := range tabFiles(home) {
		if raw, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(raw), installMark) {
			err = errors.Join(err, os.Remove(p))
		}
	}

	// the links to it: beside it under its old name, and in the folders of the PATH
	dirs := append(filepath.SplitList(os.Getenv("PATH")), filepath.Dir(exe), filepath.Join(home, ".local", "bin"), filepath.Join(home, "bin"), "/usr/local/bin", "/opt/homebrew/bin")
	for _, d := range dirs {
		for _, name := range []string{"ef", "edgefort"} {
			p := filepath.Join(d, name)
			if st, serr := os.Lstat(p); serr != nil || st.Mode()&fs.ModeSymlink == 0 {
				continue
			}
			if to, serr := filepath.EvalSymlinks(p); serr == nil && to == exe {
				err = errors.Join(err, os.Remove(p))
			}
		}
	}
	zsh := os.Getenv("ZDOTDIR")
	if zsh == "" {
		zsh = home
	}
	for _, p := range []string{filepath.Join(zsh, ".zshrc"), filepath.Join(home, ".bashrc"), filepath.Join(home, ".bash_profile"), filepath.Join(home, ".profile"),
		filepath.Join(home, ".config", "fish", "conf.d", "edgefort.fish")} {
		err = errors.Join(err, dropLine(p))
	}

	if runtime.GOOS == "windows" {
		// a program that runs cannot be deleted there, but it can be moved out of the way
		old, terr := os.MkdirTemp("", "ef-removed-")
		if terr == nil {
			terr = os.Rename(exe, filepath.Join(old, "ef.exe"))
		}
		err = errors.Join(err, terr)
		if rerr := os.Remove(filepath.Join(filepath.Dir(exe), "edgefort.exe")); rerr != nil && !errors.Is(rerr, fs.ErrNotExist) {
			err = errors.Join(err, rerr)
		}
	} else {
		err = errors.Join(err, os.Remove(exe))
	}
	// the folders, if nothing else is in them
	if filepath.Base(filepath.Dir(exe)) == "bin" && filepath.Base(filepath.Dir(filepath.Dir(exe))) == ".edgefort" {
		_ = os.Remove(filepath.Dir(exe))
	}
	_ = os.Remove(filepath.Join(home, ".edgefort"))
	stop()
	if err != nil {
		return err
	}
	e.say("ef is removed from this computer. Your sites and monitors stay as they are.")
	if left > 0 {
		e.say("Edgefort could not be told that the login ended. Disconnect ef there under Settings, Connected apps.")
	}
	return nil
}

// dropLine takes the installer's lines out of a profile; everything else in it stays as it is.
func dropLine(p string) error {
	p, err := filepath.EvalSymlinks(p) // a profile may be a link to somebody's own collection
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	if !strings.Contains(string(raw), installMark) {
		return nil
	}
	var keep []string
	for _, line := range strings.SplitAfter(string(raw), "\n") {
		if strings.HasSuffix(strings.TrimRight(line, "\r\n"), " "+installMark) {
			if n := len(keep); n > 0 && strings.TrimSpace(keep[n-1]) == "" {
				keep = keep[:n-1] // the empty line the installer put before it
			}
			continue
		}
		keep = append(keep, line)
	}
	out := strings.Join(keep, "")
	if out == "" && filepath.Base(p) == "edgefort.fish" {
		return os.Remove(p)
	}
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".ef-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(out)
	if err = errors.Join(err, f.Chmod(st.Mode().Perm()), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), p)
}
