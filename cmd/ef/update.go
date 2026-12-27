package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// downloads is where every build of ef stands, with SHA256SUMS and VERSION (tools/build_cli.py). Replaced in the tests.
var downloads = "https://edgefort.net/cli"

const (
	checkEvery = 24 * time.Hour
	checkWait  = time.Second // what a command waits at its end for the answer, once a day
	maxProgram = 64 << 20
)

// newer tells whether version a is later than b; what is not three numbers never is.
func newer(a, b string) bool {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	if len(x) != 3 || len(y) != 3 {
		return false
	}
	for i := range x {
		m, err1 := strconv.Atoi(x[i])
		n, err2 := strconv.Atoi(y[i])
		if err1 != nil || err2 != nil {
			return false
		}
		if m != n {
			return m > n
		}
	}
	return false
}

func fetch(ctx context.Context, name string, limit int64, got *atomic.Int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, downloads+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent())
	resp, err := (&http.Client{CheckRedirect: stay}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %d", downloads, resp.StatusCode)
	}
	raw, err := io.ReadAll(io.TeeReader(io.LimitReader(resp.Body, limit+1), counter{got}))
	if err == nil && int64(len(raw)) > limit {
		err = fmt.Errorf("%s is larger than it can be", name)
	}
	return raw, err
}

func latest(ctx context.Context) (string, error) {
	raw, err := fetch(ctx, "VERSION", 100, new(atomic.Int64))
	v := strings.TrimSpace(string(raw))
	if err == nil && !newer(v, "0.0.0") {
		err = fmt.Errorf("%s gave no version", downloads)
	}
	return v, err
}

// updateRun replaces this program with the newest one, after checking it as the installer does.
func updateRun(e *env, _ []string, _ any) error {
	ctx, cancel := context.WithTimeout(e, 10*time.Minute)
	defer cancel()
	stop := e.live.during("Looking for a new version")
	defer stop()
	v, err := latest(ctx)
	if err != nil {
		return fmt.Errorf("the newest version could not be found: %w", err)
	}
	if !newer(v, version) {
		stop()
		e.say("ef %s is the newest version.", version)
		return nil
	}
	exe, err := self()
	if err != nil {
		return err
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		return err
	}
	name := "edgefort-" + runtime.GOOS + "-" + runtime.GOARCH
	file := name + ".gz"
	if runtime.GOOS == "windows" {
		name += ".exe"
		file = name
	}
	var got atomic.Int64
	done := e.live.wait(func() string { return fmt.Sprintf("Downloading ef %s, %s", v, size(got.Load())) }, true)
	defer done()
	sums, err := fetch(ctx, "SHA256SUMS", 1<<16, new(atomic.Int64))
	if err != nil {
		return err
	}
	raw, err := fetch(ctx, file, maxProgram, &got)
	if err != nil {
		return err
	}
	if file != name {
		z, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return err
		}
		if raw, err = io.ReadAll(io.LimitReader(z, maxProgram)); err != nil {
			return err
		}
	}
	sum := sha256.Sum256(raw)
	if !strings.Contains("\n"+string(sums), "\n"+hex.EncodeToString(sum[:])+"  "+name+"\n") {
		return errors.New("the download does not match its checksum, nothing was changed. Try again in a few minutes")
	}
	if err := replaceProgram(ctx, exe, v, raw); err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("%s cannot be replaced by you (%w). Install ef again the way you did before", exe, err)
		}
		return err
	}
	freshen(ctx, exe)
	done()
	stop()
	e.say("ef is updated from %s to %s.", version, v)
	return nil
}

// replaceProgram puts the new program in the place of the old one, whole or not at all, and only if it runs.
func replaceProgram(ctx context.Context, exe, v string, raw []byte) error {
	dir := filepath.Dir(exe)
	f, err := os.CreateTemp(dir, ".ef-*"+filepath.Ext(exe))
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(raw)
	if err = errors.Join(err, f.Chmod(0o755), f.Close()); err != nil {
		return err
	}
	if out, err := exec.CommandContext(ctx, f.Name(), "version").Output(); err != nil || strings.TrimSpace(string(out)) != "ef "+v {
		return fmt.Errorf("the new version does not run on this computer, nothing was changed (%q, %v)", strings.TrimSpace(string(out)), err)
	}
	if runtime.GOOS != "windows" {
		return os.Rename(f.Name(), exe)
	}
	// a program that runs cannot be replaced there, but it can be moved out of the way
	old, err := os.MkdirTemp("", "ef-old-")
	if err != nil {
		return err
	}
	moved := filepath.Join(old, "ef.exe")
	if err := os.Rename(exe, moved); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), exe); err != nil {
		return errors.Join(err, os.Rename(moved, exe))
	}
	if other := filepath.Join(dir, "edgefort.exe"); filepath.Base(exe) == "ef.exe" {
		if _, err := os.Stat(other); err == nil {
			return os.WriteFile(other, raw, 0o755)
		}
	}
	return nil
}

// freshen lets the new program write again what the installer had the old one write for the Tab key.
func freshen(ctx context.Context, exe string) {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	for shell, p := range tabFiles(home) {
		if raw, err := os.ReadFile(p); err != nil || !strings.Contains(string(raw), installMark) {
			continue
		}
		if out, err := exec.CommandContext(ctx, exe, "completion", shell).Output(); err == nil && len(out) > 0 {
			_ = os.WriteFile(p, out, 0o644)
		}
	}
}

// tabFiles are the files install.sh writes for the Tab key.
func tabFiles(home string) map[string]string {
	return map[string]string{
		"zsh":  filepath.Join(home, ".edgefort", "completion.zsh"),
		"bash": filepath.Join(home, ".edgefort", "completion.bash"),
		"fish": filepath.Join(home, ".config", "fish", "completions", "ef.fish"),
	}
}

func checkFile(home string) string { return filepath.Join(home, ".edgefort", "checked") }

// lookForNew asks once a day, while a command runs, whether there is a new version, and only for a person at a
// terminal. The returned function says so after the command.
func (e *env) lookForNew(command string) func() {
	nothing := func() {}
	if e.live == nil || os.Getenv("CI") != "" || os.Getenv("EDGEFORT_NO_UPDATE_CHECK") != "" || !newer(version, "0.0.0") ||
		command == "update" || command == "uninstall" || command == "completion" {
		return nothing
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nothing
	}
	file := checkFile(home)
	if st, err := os.Stat(file); err == nil && time.Since(st.ModTime()) < checkEvery {
		return nothing
	}
	if os.MkdirAll(filepath.Dir(file), 0o700) != nil || os.WriteFile(file, nil, 0o600) != nil {
		return nothing // it could not remember that it asked, and would ask every time
	}
	found := make(chan string, 1)
	ctx, stop := context.WithTimeout(e, 10*time.Second)
	go func() {
		v, _ := latest(ctx)
		found <- v
	}()
	return func() {
		defer stop()
		select {
		case v := <-found:
			if newer(v, version) {
				e.say("\nef %s is out, you have %s. Get it with: ef update", v, version)
			}
		case <-time.After(checkWait):
			_ = os.Remove(file) // the next command asks again
		}
	}
}
