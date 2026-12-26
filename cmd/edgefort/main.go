// Command edgefort publishes a folder, a .zip or a file to an Edgefort Pages site from a terminal or a CI job
// (docs/pages.md, "From a script"). It reads the deploy token from EDGEFORT_TOKEN; the token names the site.
//
//	edgefort deploy ./dist
package main

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var version = "dev" // set at build time from VERSION or the release tag

const usage = `Edgefort: publish a site on Edgefort Pages.

Usage:
  edgefort deploy <folder | file.zip | file>   publish it
  edgefort version

Options for deploy:
  --site NAME   stop unless the token publishes this site
  --json        print the result as JSON
  --quiet       print only the address

Left out: names starting with a dot (.env, .git, ...) except .well-known, __MACOSX, Thumbs.db, desktop.ini.

Environment:
  EDGEFORT_TOKEN   the site's deploy token (create one on the site's page in Edgefort)
  EDGEFORT_API     the Edgefort app, default https://app.edgefort.net
`

func main() {
	if bi, ok := debug.ReadBuildInfo(); ok && version == "dev" && strings.HasPrefix(bi.Main.Version, "v") {
		version = strings.TrimPrefix(bi.Main.Version, "v") // go install ...@vX.Y.Z
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "deploy":
		os.Exit(deployCmd(ctx, os.Args[2:]))
	case "version", "--version", "-v":
		fmt.Println("edgefort " + version)
	case "help", "--help", "-h":
		fmt.Print(usage)
	default:
		fmt.Fprintf(os.Stderr, "edgefort: unknown command %q\n\n%s", os.Args[1], usage)
		os.Exit(2)
	}
}

func deployCmd(ctx context.Context, args []string) int {
	fl := flag.NewFlagSet("deploy", flag.ContinueOnError)
	site := fl.String("site", "", "")
	asJSON := fl.Bool("json", false, "")
	quiet := fl.Bool("quiet", false, "")
	fl.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	// flags may come after the folder too
	var rest []string
	for len(args) > 0 {
		if err := fl.Parse(args); errors.Is(err, flag.ErrHelp) {
			return 0
		} else if err != nil {
			return 2
		}
		args = fl.Args()
		if len(args) > 0 {
			rest = append(rest, args[0])
			args = args[1:]
		}
	}
	if len(rest) > 1 {
		fmt.Fprintln(os.Stderr, "edgefort: deploy takes one folder, .zip or file")
		return 2
	}
	if len(rest) == 0 {
		fmt.Fprintln(os.Stderr, "edgefort: name what to publish, for example: edgefort deploy ./dist")
		return 2
	}
	src := rest[0]
	token := strings.TrimSpace(os.Getenv("EDGEFORT_TOKEN"))
	if token == "" {
		fmt.Fprintln(os.Stderr, "edgefort: set EDGEFORT_TOKEN to the site's deploy token (create one on the site's page in Edgefort)")
		return 2
	}
	api := strings.TrimSuffix(os.Getenv("EDGEFORT_API"), "/")
	if api == "" {
		api = "https://app.edgefort.net"
	}
	if err := secureURL(api); err != nil {
		fmt.Fprintln(os.Stderr, "edgefort: EDGEFORT_API "+err.Error())
		return 2
	}
	// no redirects: the token goes only where it was meant to
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	d := &deployer{api: api, token: token, quiet: *quiet || *asJSON, http: &http.Client{Timeout: 5 * time.Minute, CheckRedirect: stay},
		files: &http.Client{CheckRedirect: stay}}
	res, err := d.run(ctx, src, *site)
	if err != nil {
		fmt.Fprintln(os.Stderr, "edgefort: "+err.Error())
		return 1
	}
	switch {
	case *asJSON:
		b, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(b))
	case *quiet:
		fmt.Println(res.URL)
	}
	return 0
}

type result struct {
	Site   string `json:"site"`
	URL    string `json:"url"`
	State  string `json:"state"`
	Note   string `json:"note,omitempty"`
	Deploy string `json:"deploy"`
	Files  int    `json:"files"`
	Sent   int    `json:"sent"`
	Bytes  int64  `json:"bytes"`
}

type deployer struct {
	api, token string
	quiet      bool
	http       *http.Client // the app
	files      *http.Client // the uploads: no limit on the whole, see stallAfter
	warned     bool
}

func (d *deployer) say(format string, a ...any) {
	if !d.quiet {
		fmt.Fprintf(os.Stderr, format+"\n", a...)
	}
}

// file is one file to publish; open gives its content again for each try.
type file struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Hash string `json:"hash"`
	open func() (io.ReadCloser, error)
}

func (d *deployer) run(ctx context.Context, src, want string) (*result, error) {
	var site struct {
		Name, URL, Page string
	}
	if err := d.call(ctx, http.MethodGet, "/api/v1/pages/site", nil, &site); err != nil {
		return nil, err
	}
	if want != "" && want != site.Name {
		return nil, fmt.Errorf("this token publishes %s, not %s", site.Name, want)
	}
	files, hidden, done, err := collect(src)
	defer done()
	if err != nil {
		return nil, err
	}
	if len(hidden) > 0 {
		d.say("Left out %d %s whose name starts with a dot, such as %s", len(hidden), plural(len(hidden), "file or folder", "files and folders"), hidden[0])
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s has no files to publish", src)
	}
	start := time.Now()
	if err := hashAll(ctx, files); err != nil {
		return nil, err
	}
	var total int64
	for _, f := range files {
		total += f.Size
	}
	d.say("Publishing %d %s (%s) to %s", len(files), plural(len(files), "file", "files"), size(total), site.Name)
	var created struct {
		Deploy string   `json:"deploy"`
		Send   []string `json:"send"`
		Kept   int      `json:"kept"`
	}
	if err := d.call(ctx, http.MethodPost, "/api/v1/pages/deploys", map[string]any{"files": files}, &created); err != nil {
		return nil, err
	}
	if !deployID.MatchString(created.Deploy) {
		return nil, fmt.Errorf("unexpected answer from %s: no deploy id", d.api)
	}
	byPath := map[string]*file{}
	for i := range files {
		byPath[files[i].Path] = &files[i]
	}
	var sent int64
	for i := 0; i < len(created.Send); i += 200 {
		batch := created.Send[i:min(i+200, len(created.Send))]
		var urls struct {
			Uploads []struct {
				Path    string            `json:"path"`
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"uploads"`
		}
		if err := d.call(ctx, http.MethodPost, "/api/v1/pages/deploys/"+created.Deploy+"/urls", map[string]any{"paths": batch}, &urls); err != nil {
			return nil, err
		}
		if err := checkUploads(batch, len(urls.Uploads), func(i int) (string, string) { return urls.Uploads[i].Path, urls.Uploads[i].URL }); err != nil {
			return nil, err
		}
		jobs := make(chan int)
		errs := make(chan error, len(urls.Uploads))
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for j := range jobs {
					u := urls.Uploads[j]
					f := byPath[u.Path]
					if f == nil {
						errs <- fmt.Errorf("the server asked for %s, which is not in the deploy", u.Path)
						continue
					}
					if err := d.upload(ctx, f, u.URL, u.Headers); err != nil {
						errs <- err
					}
				}
			}()
		}
		for j := range urls.Uploads {
			jobs <- j
		}
		close(jobs)
		wg.Wait()
		close(errs)
		if err := <-errs; err != nil {
			return nil, err
		}
		for _, p := range batch {
			if f := byPath[p]; f != nil {
				sent += f.Size
			}
		}
		d.say("  sent %d of %d changed %s", min(i+200, len(created.Send)), len(created.Send), plural(len(created.Send), "file", "files"))
	}
	var pub struct {
		URL   string `json:"url"`
		State string `json:"state"`
		Why   string `json:"why"`
	}
	if err := d.call(ctx, http.MethodPost, "/api/v1/pages/deploys/"+created.Deploy+"/publish", map[string]any{}, &pub); err != nil {
		return nil, err
	}
	res := &result{Site: site.Name, URL: pub.URL, State: pub.State, Note: pub.Why, Deploy: created.Deploy, Files: len(files), Sent: len(created.Send), Bytes: total}
	if pub.Why != "" {
		d.say("Published, but the site is %s: %s", pub.State, pub.Why)
	} else {
		d.say("Published in %s: %d changed, %d unchanged (%s sent). Visitors get it within a minute.",
			time.Since(start).Round(100*time.Millisecond), len(created.Send), created.Kept, size(sent))
	}
	if !d.quiet {
		fmt.Println(pub.URL)
	}
	return res, nil
}

// call sends one API request with the token and decodes the JSON answer; it tries again when the app is busy.
func (d *deployer) call(ctx context.Context, method, p string, in, out any) error {
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	var last error
	var after time.Duration
	for try := range 4 {
		if try > 0 {
			pause := time.Duration(1<<try)*time.Second + time.Duration(rand.Int64N(int64(time.Second)))
			if after > pause {
				pause = after
			}
			if err := wait(ctx, pause); err != nil {
				return err
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, d.api+p, bytes.NewReader(body))
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+d.token)
		req.Header.Set("User-Agent", "edgefort-cli/"+version+" ("+runtime.GOOS+"/"+runtime.GOARCH+")")
		req.Header.Set("Accept", "application/json")
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := d.http.Do(req)
		if err != nil {
			last = err
			continue
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
		resp.Body.Close()
		if err != nil {
			last = err
			continue
		}
		if exp := resp.Header.Get("Edgefort-Token-Expires"); exp != "" && !d.warned {
			d.warned = true
			fmt.Fprintf(os.Stderr, "edgefort: warning: this deploy token expires on %s; create a new one on the site's page\n", exp[:min(10, len(exp))])
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusBadGateway ||
			resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusGatewayTimeout {
			last = apiErr(resp.StatusCode, raw)
			after = 0
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
				after = time.Duration(min(s, 60)) * time.Second
			}
			continue
		}
		if resp.StatusCode != http.StatusOK {
			return apiErr(resp.StatusCode, raw)
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("unexpected answer from %s: %w", d.api, err)
			}
		}
		return nil
	}
	return last
}

func apiErr(status int, raw []byte) error {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(raw, &e) == nil && e.Error != "" {
		return errors.New(e.Error)
	}
	s := strings.TrimSpace(string(raw))
	if len(s) > 200 {
		s = s[:200]
	}
	return fmt.Errorf("the app answered %d: %s", status, s)
}

// stallAfter is how long an upload may stand still before it is given up. The whole upload has no limit: a big file on a
// slow line takes as long as it takes.
var stallAfter = 2 * time.Minute

// moving is an upload's body; every piece taken from it puts the stall timer back.
type moving struct {
	io.ReadCloser
	timer *time.Timer
}

func (m moving) Read(p []byte) (int, error) {
	m.timer.Reset(stallAfter)
	return m.ReadCloser.Read(p)
}

// put sends one file once; the answer's body is cut to what an error message needs.
func (d *deployer) put(ctx context.Context, rc io.ReadCloser, size int64, url string, headers map[string]string) (int, string, error) {
	stalled := fmt.Errorf("the upload stood still for %s", stallAfter)
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	timer := time.AfterFunc(stallAfter, func() { stop(stalled) })
	defer timer.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, url, moving{rc, timer})
	if err != nil {
		return 0, "", err
	}
	req.ContentLength = size
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := d.files.Do(req)
	if err != nil {
		if context.Cause(ctx) == stalled {
			err = stalled
		}
		return 0, "", redact(err)
	}
	defer resp.Body.Close()
	msg, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
	return resp.StatusCode, strings.TrimSpace(string(msg)), nil
}

// upload puts one file to its presigned address, three tries.
func (d *deployer) upload(ctx context.Context, f *file, url string, headers map[string]string) error {
	if err := secureURL(url); err != nil {
		return fmt.Errorf("%s: the upload address %w", f.Path, err)
	}
	var last error
	for try := range 3 {
		if try > 0 {
			if err := wait(ctx, time.Duration(try)*2*time.Second); err != nil {
				return err
			}
		}
		rc, err := f.open()
		if err != nil {
			return err
		}
		status, msg, err := d.put(ctx, rc, f.Size, url, headers)
		rc.Close()
		if err != nil {
			last = err
			continue
		}
		if status >= 200 && status < 300 {
			return nil
		}
		last = fmt.Errorf("status %d: %s", status, msg)
		if status < 500 && status != http.StatusTooManyRequests {
			break
		}
	}
	return fmt.Errorf("%s did not upload: %w", f.Path, last)
}

func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// junk is left out, as in the browser (ui/pages.js)
var junk = regexp.MustCompile(`(?i)(^|/)(\.DS_Store|Thumbs\.db|desktop\.ini|\.git/.*|__MACOSX/.*)$`)

var deployID = regexp.MustCompile(`^[0-9A-Za-z_-]{10,40}$`)

// hiddenName is a name that starts with a dot (.env, .git, .npmrc); .well-known is a site's own folder.
func hiddenName(name string) bool {
	return strings.HasPrefix(name, ".") && name != ".well-known"
}

// hiddenPath tells whether a path has a hidden name in it, and that name's part of the path.
func hiddenPath(p string) (string, bool) {
	parts := strings.Split(p, "/")
	for i, seg := range parts {
		if hiddenName(seg) {
			return strings.Join(parts[:i+1], "/"), true
		}
	}
	return "", false
}

// collect lists what src holds: a folder's files by their path in it, a .zip's entries (one folder they all share
// left out), or one file. hidden lists what was left out for its dot name; done closes a zip.
func collect(src string) (files []file, hidden []string, done func(), err error) {
	done = func() {}
	st, err := os.Stat(src)
	if err != nil {
		return nil, nil, done, err
	}
	var out []file
	switch {
	case st.IsDir():
		root, err := filepath.EvalSymlinks(src)
		if err != nil {
			return nil, nil, done, err
		}
		err = filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(src, p)
			rel = filepath.ToSlash(rel)
			if rel == "." {
				return nil
			}
			if e.IsDir() && (e.Name() == ".git" || e.Name() == "__MACOSX") {
				return filepath.SkipDir
			}
			if !e.IsDir() && junk.MatchString(rel) {
				return nil // known clutter, left out without a word
			}
			if hiddenName(e.Name()) {
				hidden = append(hidden, rel)
				if e.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if e.IsDir() {
				return nil
			}
			if e.Type()&fs.ModeSymlink != 0 {
				real, err := filepath.EvalSymlinks(p)
				if err != nil {
					return fmt.Errorf("%s: %w", rel, err)
				}
				if in, _ := filepath.Rel(root, real); in == ".." || strings.HasPrefix(in, ".."+string(filepath.Separator)) || filepath.IsAbs(in) {
					return fmt.Errorf("%s links to a file outside %s; only what is inside the folder is published", rel, src)
				}
			}
			info, err := os.Stat(p) // a link inside the folder counts as the file
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			full := p
			out = append(out, file{Path: rel, Size: info.Size(), open: func() (io.ReadCloser, error) { return os.Open(full) }})
			return nil
		})
		if err != nil {
			return nil, nil, done, err
		}
	case strings.EqualFold(filepath.Ext(src), ".zip"):
		out, hidden, done, err = fromZip(src)
		if err != nil {
			return nil, nil, done, err
		}
	default:
		if hiddenName(filepath.Base(src)) {
			return nil, nil, done, fmt.Errorf("%s starts with a dot; such files are never published", filepath.Base(src))
		}
		full := src
		out = []file{{Path: filepath.Base(src), Size: st.Size(), open: func() (io.ReadCloser, error) { return os.Open(full) }}}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out, hidden, done, nil
}

func fromZip(src string) ([]file, []string, func(), error) {
	zr, err := zip.OpenReader(src)
	if err != nil {
		return nil, nil, func() {}, fmt.Errorf("%s is not a zip file we can read: %w", src, err)
	}
	done := func() { zr.Close() }
	var out []file
	var hidden []string
	seen := map[string]bool{}
	for _, zf := range zr.File {
		name := strings.TrimLeft(strings.ReplaceAll(zf.Name, "\\", "/"), "/")
		if zf.FileInfo().IsDir() || name == "" || junk.MatchString(name) || !zf.Mode().IsRegular() {
			continue
		}
		clean := path.Clean(name)
		if clean == ".." || strings.HasPrefix(clean, "../") {
			return nil, nil, done, fmt.Errorf("%s has an entry outside its folder: %s", src, zf.Name)
		}
		z := zf
		out = append(out, file{Path: clean, Size: int64(z.UncompressedSize64), open: func() (io.ReadCloser, error) { return z.Open() }})
	}
	if len(out) > 0 && strings.Contains(out[0].Path, "/") {
		top := out[0].Path[:strings.Index(out[0].Path, "/")+1]
		all := true
		for _, f := range out {
			all = all && strings.HasPrefix(f.Path, top)
		}
		if all {
			for i := range out {
				out[i].Path = strings.TrimPrefix(out[i].Path, top)
			}
		}
	}
	kept := out[:0]
	for _, f := range out {
		if h, ok := hiddenPath(f.Path); ok {
			if !seen[h] {
				seen[h] = true
				hidden = append(hidden, h)
			}
			continue
		}
		kept = append(kept, f)
	}
	return kept, hidden, done, nil
}

// secureURL accepts https, and http only to this machine (a local test server).
func secureURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("is not an address: %q", raw)
	}
	if u.Scheme == "https" {
		return nil
	}
	if h := u.Hostname(); u.Scheme == "http" && (h == "localhost" || h == "127.0.0.1" || h == "::1") {
		return nil
	}
	return fmt.Errorf("must start with https:// (http only for localhost)")
}

// redact leaves the signature of a presigned address out of an error, so CI logs do not keep it.
func redact(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		if u, perr := url.Parse(ue.URL); perr == nil {
			u.RawQuery, u.Fragment = "", ""
			return &url.Error{Op: ue.Op, URL: u.String(), Err: ue.Err}
		}
	}
	return err
}

// checkUploads makes sure the app gave exactly one address for each path asked for.
func checkUploads(asked []string, n int, at func(int) (string, string)) error {
	want := map[string]bool{}
	for _, p := range asked {
		want[p] = true
	}
	for i := range n {
		p, u := at(i)
		if !want[p] || u == "" {
			return fmt.Errorf("unexpected answer from the app: an upload address for %q", p)
		}
		delete(want, p)
	}
	if len(want) > 0 {
		return fmt.Errorf("unexpected answer from the app: %d %s got no upload address", len(want), plural(len(want), "file", "files"))
	}
	return nil
}

// hashAll fills in each file's SHA-256, several at a time.
func hashAll(ctx context.Context, files []file) error {
	jobs := make(chan int)
	errs := make(chan error, len(files))
	var wg sync.WaitGroup
	for range max(2, runtime.NumCPU()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				rc, err := files[i].open()
				if err != nil {
					errs <- err
					continue
				}
				h := sha256.New()
				n, err := io.Copy(h, rc)
				rc.Close()
				if err != nil {
					errs <- fmt.Errorf("%s: %w", files[i].Path, err)
					continue
				}
				files[i].Size = n
				files[i].Hash = hex.EncodeToString(h.Sum(nil))
			}
		}()
	}
	for i := range files {
		if ctx.Err() != nil {
			break
		}
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	close(errs)
	if err := <-errs; err != nil {
		return err
	}
	return ctx.Err()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func size(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(b)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", b)
}
