package main

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type deployOptions struct {
	site, name string
	add, quiet bool
	remove     []string
}

const leftOut = `
Left out: names starting with a dot (.env, .git, ...) except .well-known, __MACOSX, Thumbs.db, desktop.ini.`

var deployCommand = command{Name: "deploy", Args: "<folder | file.zip | file>", Short: "publish a new version of a site", Max: 1, Run: deployRun,
	Flags: func(fl *flag.FlagSet) any {
		o := &deployOptions{}
		fl.StringVar(&o.site, "site", "", "")
		fl.BoolVar(&o.add, "add", false, "")
		fl.Func("remove", "", func(s string) error { o.remove = append(o.remove, s); return nil })
		fl.BoolVar(&o.quiet, "quiet", false, "")
		return o
	},
	Help: `
Options:
  --site NAME     the site: its name, address or id. With a deploy token: stop unless it is this site's
  --add           keep the site's other files, and only add or replace these
  --remove PATH   keep the site's other files, and leave this one out; can be given more than once
  --quiet         print only the address
` + leftOut + `

Environment:
  EDGEFORT_TOKEN  the site's deploy token, for pipelines: then no login is used
  EDGEFORT_API    the Edgefort app, default ` + defaultApp + `

Examples:
  ef deploy ./dist --site my-shop
  ef deploy ./dist --site my-shop --remove old.html`}

// deployRun publishes: with the token of a pipeline if there is one, or else in the name of who is signed in.
func deployRun(e *env, args []string, opts any) error {
	o := opts.(*deployOptions)
	if len(args) == 0 && len(o.remove) == 0 {
		return usagef("name what to publish, for example: ef deploy ./dist --site my-shop")
	}
	src := ""
	if len(args) > 0 {
		src = args[0]
	}
	if o.quiet {
		e.live = nil
	}
	d := &deployer{env: e, quiet: o.quiet || e.json, files: &http.Client{CheckRedirect: stay}, merge: o.add || len(o.remove) > 0, remove: o.remove}
	if t := strings.TrimSpace(os.Getenv("EDGEFORT_TOKEN")); t != "" {
		app, err := appAddress()
		if err != nil {
			return err
		}
		d.client, d.base = &client{app: app, token: t, http: appHTTP(), err: e.err, live: e.live}, "/api/v1/pages/deploys"
		var site struct{ Name string }
		if _, err := d.client.get(e, "/api/v1/pages/site", nil, &site); err != nil {
			return err
		}
		if o.site != "" && o.site != site.Name {
			return fmt.Errorf("this token publishes %s, not %s", site.Name, o.site)
		}
		d.site = site.Name
	} else {
		c, err := e.client()
		if err != nil {
			return fmt.Errorf("%w. In a pipeline, set EDGEFORT_TOKEN to the site's deploy token", err)
		}
		if o.site == "" {
			return usagef("say which site with --site NAME; \"ef pages list\" lists them, and \"ef pages create\" makes a new one")
		}
		var site site
		if _, err := c.get(e, sitePath(o.site), nil, &site); err != nil {
			return err
		}
		d.client, d.site, d.base = c, site.Name, sitePath(site.ID)+"/deploys"
	}
	return d.publish(src)
}

// publish sends what src holds and prints the result.
func (d *deployer) publish(src string) error {
	files, done, err := d.collect(src)
	defer done()
	if err != nil {
		return err
	}
	return d.send(files)
}

func (d *deployer) send(files []file) error {
	res, err := d.run(d.env, files)
	if err != nil {
		return err
	}
	if d.env.json {
		b, _ := json.Marshal(res)
		d.env.answer(b)
	} else {
		d.env.print("%s", res.URL)
	}
	return nil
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
	*client
	env    *env
	site   string
	base   string // the address of the site's deploys
	quiet  bool
	merge  bool // on top of the live version
	remove []string
	files  *http.Client // the uploads: no limit on the whole, see stallAfter
	up     atomic.Int64 // bytes that went out, for the live line
}

func (d *deployer) say(format string, a ...any) {
	if !d.quiet {
		d.env.say(format, a...)
	}
}

// file is one file to publish; open gives its content again for each try.
type file struct {
	Path string `json:"path"`
	Size int64  `json:"size"`
	Hash string `json:"hash"`
	open func() (io.ReadCloser, error)
}

// collect lists what src holds, with each file's hash, and says what was left out.
func (d *deployer) collect(src string) ([]file, func(), error) {
	if src == "" {
		return []file{}, func() {}, nil
	}
	defer d.env.live.during("Reading " + src)()
	files, hidden, done, err := collect(src)
	if err != nil {
		return nil, done, err
	}
	if len(hidden) > 0 {
		d.say("Left out %d %s whose name starts with a dot, such as %s", len(hidden), plural(len(hidden), "file or folder", "files and folders"), hidden[0])
	}
	if len(files) == 0 {
		return nil, done, fmt.Errorf("%s has no files to publish", src)
	}
	return files, done, hashAll(d.env, files)
}

func (d *deployer) run(ctx context.Context, files []file) (*result, error) {
	start := time.Now()
	var total int64
	for _, f := range files {
		total += f.Size
	}
	if len(files) == 0 {
		d.say("Leaving out %d %s of %s", len(d.remove), plural(len(d.remove), "file", "files"), d.site)
	} else {
		d.say("Publishing %d %s (%s) to %s", len(files), plural(len(files), "file", "files"), size(total), d.site)
	}
	in := map[string]any{"files": files}
	if d.merge {
		in["merge"], in["remove"] = true, d.remove
	}
	var created struct {
		Deploy string   `json:"deploy"`
		Send   []string `json:"send"`
		Kept   int      `json:"kept"`
		Bytes  int64    `json:"bytes"` // of the whole version
	}
	if _, err := d.call(ctx, http.MethodPost, d.base, in, &created); err != nil {
		return nil, err
	}
	if !deployID.MatchString(created.Deploy) {
		return nil, fmt.Errorf("unexpected answer from %s: no deploy id", d.app)
	}
	byPath := map[string]*file{}
	for i := range files {
		byPath[files[i].Path] = &files[i]
	}
	var sent, toSend int64
	for _, p := range created.Send {
		if f := byPath[p]; f != nil {
			toSend += f.Size
		}
	}
	var gone atomic.Int64 // files
	stop := d.env.live.wait(func() string {
		return fmt.Sprintf("Sending %s of %s files, %s of %s", number(gone.Load()), number(int64(len(created.Send))), size(min(d.up.Load(), toSend)), size(toSend))
	}, true)
	defer stop()
	for i := 0; i < len(created.Send); i += 200 {
		batch := created.Send[i:min(i+200, len(created.Send))]
		var urls struct {
			Uploads []struct {
				Path    string            `json:"path"`
				URL     string            `json:"url"`
				Headers map[string]string `json:"headers"`
			} `json:"uploads"`
		}
		if _, err := d.call(ctx, http.MethodPost, d.base+"/"+created.Deploy+"/urls", map[string]any{"paths": batch}, &urls); err != nil {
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
						continue
					}
					gone.Add(1)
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
	stop()
	defer d.env.live.during("Publishing")()
	var pub struct {
		URL   string `json:"url"`
		State string `json:"state"`
		Why   string `json:"why"`
	}
	if _, err := d.call(ctx, http.MethodPost, d.base+"/"+created.Deploy+"/publish", map[string]any{}, &pub); err != nil {
		return nil, err
	}
	res := &result{Site: d.site, URL: pub.URL, State: pub.State, Note: pub.Why, Deploy: created.Deploy, Files: len(created.Send) + created.Kept, Sent: len(created.Send), Bytes: max(created.Bytes, total)}
	if pub.Why != "" {
		d.say("Published, but the site is %s: %s", pub.State, pub.Why)
	} else {
		d.say("Published in %s: %d changed, %d unchanged (%s sent). Visitors get it within a minute.",
			time.Since(start).Round(100*time.Millisecond), len(created.Send), created.Kept, size(sent))
	}
	return res, nil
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
		before := counter{new(atomic.Int64)}
		body := struct {
			io.Reader
			io.Closer
		}{io.TeeReader(rc, io.MultiWriter(before, counter{&d.up})), rc}
		status, msg, err := d.put(ctx, body, f.Size, url, headers)
		rc.Close()
		if err != nil || status >= 300 {
			d.up.Add(-before.n.Load()) // it goes again from its start
		}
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
