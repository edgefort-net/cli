package main

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func write(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func paths(fs []file) string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Path)
	}
	return strings.Join(out, ",")
}

func TestCollectLeavesOutHiddenAndJunk(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"index.html", "css/a.css", ".env", ".git/config", "app/.npmrc", ".well-known/security.txt", ".DS_Store", "Thumbs.db"} {
		write(t, filepath.Join(dir, p), "x")
	}
	files, hidden, done, err := collect(dir)
	done()
	if err != nil {
		t.Fatal(err)
	}
	if got := paths(files); got != ".well-known/security.txt,css/a.css,index.html" {
		t.Fatalf("files %s", got)
	}
	if strings.Join(hidden, ",") != ".env,app/.npmrc" {
		t.Fatalf("hidden %v", hidden)
	}
}

func TestCollectRefusesLinksOutside(t *testing.T) {
	dir, out := t.TempDir(), t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "x")
	write(t, filepath.Join(out, "id_rsa"), "secret")
	write(t, filepath.Join(dir, "inside.txt"), "y")
	if err := os.Symlink(filepath.Join(dir, "inside.txt"), filepath.Join(dir, "same.txt")); err != nil {
		t.Skip("no symlinks here")
	}
	files, _, done, err := collect(dir)
	done()
	if err != nil || paths(files) != "index.html,inside.txt,same.txt" {
		t.Fatalf("a link inside the folder: %v %s", err, paths(files))
	}
	if err := os.Symlink(filepath.Join(out, "id_rsa"), filepath.Join(dir, "key")); err != nil {
		t.Fatal(err)
	}
	if _, _, done, err := collect(dir); err == nil || !strings.Contains(err.Error(), "outside") {
		t.Fatalf("a link outside was not refused: %v", err)
	} else {
		done()
	}
}

func TestCollectReportsUnreadable(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "x")
	if err := os.Mkdir(filepath.Join(dir, "locked"), 0o000); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Join(dir, "locked"), 0o755)
	if _, _, done, err := collect(dir); err == nil {
		t.Fatal("an unreadable folder was skipped without a word")
	} else {
		done()
	}
}

func TestZipStripsTopFolderAndRefusesEscapes(t *testing.T) {
	dir := t.TempDir()
	mk := func(name string, entries ...string) string {
		p := filepath.Join(dir, name)
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		zw := zip.NewWriter(f)
		for _, e := range entries {
			w, _ := zw.Create(e)
			w.Write([]byte("x"))
		}
		zw.Close()
		f.Close()
		return p
	}
	files, hidden, done, err := collect(mk("ok.zip", "site/index.html", "site/.env", "site/__MACOSX/x", "site/img/a.png"))
	done()
	if err != nil || paths(files) != "img/a.png,index.html" || strings.Join(hidden, ",") != ".env" {
		t.Fatalf("%v %s %v", err, paths(files), hidden)
	}
	if _, _, done, err := collect(mk("bad.zip", "index.html", "../../etc/passwd")); err == nil {
		t.Fatal("an entry outside the folder was accepted")
	} else {
		done()
	}
}

func TestSecureURL(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://app.edgefort.net": true, "http://localhost:8080": true, "http://127.0.0.1:9": true, "http://[::1]:9": true,
		"http://app.edgefort.net": false, "ftp://x": false, "app.edgefort.net": false, "http://localhost.evil.com": false,
	} {
		if err := secureURL(raw); (err == nil) != ok {
			t.Errorf("%s: %v", raw, err)
		}
	}
}

func TestRedactDropsSignature(t *testing.T) {
	err := redact(&url.Error{Op: "Put", URL: "https://b.s3.amazonaws.com/d/x?X-Amz-Signature=abc&X-Amz-Credential=k", Err: errors.New("reset")})
	if strings.Contains(err.Error(), "Signature") || !strings.Contains(err.Error(), "/d/x") {
		t.Fatal(err)
	}
}

func TestCheckUploads(t *testing.T) {
	asked := []string{"a", "b"}
	ok := [][2]string{{"a", "u1"}, {"b", "u2"}}
	at := func(l [][2]string) func(int) (string, string) {
		return func(i int) (string, string) { return l[i][0], l[i][1] }
	}
	if err := checkUploads(asked, 2, at(ok)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][][2]string{{{"a", "u1"}}, {{"a", "u1"}, {"a", "u2"}}, {{"a", "u1"}, {"c", "u2"}}, {{"a", "u1"}, {"b", ""}}} {
		if checkUploads(asked, len(bad), at(bad)) == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

// TestUploadStall: an upload may take longer than the stall limit as long as it moves, and is given up when it stands.
func TestUploadStall(t *testing.T) {
	old := stallAfter
	stallAfter = 700 * time.Millisecond
	defer func() { stallAfter = old }()
	free := make(chan struct{})
	got := int64(0)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/stand" {
			<-free
			return
		}
		for {
			n, err := io.CopyN(io.Discard, r.Body, 512<<10)
			got += n
			if err != nil {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
	}))
	defer srv.Close()
	defer close(free)
	d := &deployer{files: &http.Client{}}
	body := bytes.Repeat([]byte("x"), 32<<20)
	put := func(p string) (int, error) {
		status, _, err := d.put(context.Background(), io.NopCloser(bytes.NewReader(body)), int64(len(body)), srv.URL+p+"?X-Amz-Signature=abc", nil)
		return status, err
	}
	start := time.Now()
	if status, err := put("/slow"); err != nil || status != 200 || got != int64(len(body)) {
		t.Fatalf("slow upload: %d, %v, %d bytes", status, err, got)
	}
	if took := time.Since(start); took < 2*stallAfter {
		t.Fatalf("the slow upload took only %s, so it shows nothing", took)
	}
	if _, err := put("/stand"); err == nil || !strings.Contains(err.Error(), "stood still") || strings.Contains(err.Error(), "abc") {
		t.Fatalf("standing upload: %v", err)
	}
}
