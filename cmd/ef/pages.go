package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

var pagesCommands = []command{
	deployCommand,
	{Name: "pages list", Short: "list your sites", Run: pagesList},
	{Name: "pages show", Args: "<site>", Short: "show a site, its domains and its versions", Min: 1, Max: 1, Run: pagesShow},
	{Name: "pages create", Args: "<folder | file.zip | file>", Short: "publish as a new site", Min: 1, Max: 1, Run: pagesCreate,
		Flags: func(fl *flag.FlagSet) any {
			o := &deployOptions{}
			fl.StringVar(&o.name, "name", "", "")
			fl.BoolVar(&o.quiet, "quiet", false, "")
			return o
		},
		Help: `
Options:
  --name NAME   the first part of the address, on the Pro and Business plans; otherwise a random one
  --quiet       print only the address
` + leftOut},
	{Name: "pages rollback", Args: "<site> <version>", Short: "make an earlier version live again", Min: 2, Max: 2, Run: pagesRollback,
		Help: `"ef pages show" lists the versions.`},
	{Name: "pages files", Args: "<site>", Short: "list a site's files", Min: 1, Max: 1, Run: pagesFiles,
		Flags: func(fl *flag.FlagSet) any {
			o := &filesOptions{}
			fl.StringVar(&o.version, "version", "", "")
			fl.StringVar(&o.folder, "folder", "", "")
			return o
		},
		Help: `
Options:
  --version ID    of an earlier version; "ef pages show" lists them
  --folder PATH   only the files under this folder`},
	{Name: "pages cat", Args: "<site> <file>", Short: "print one file of a site", Min: 2, Max: 2, Run: pagesCat, Flags: versionFlag,
		Help: `
Options:
  --version ID    of an earlier version; "ef pages show" lists them

Example:
  ef pages cat my-shop index.html > index.html`},
	{Name: "pages download", Args: "<site> [folder]", Short: "save a whole site to a new folder", Min: 1, Max: 2, Run: pagesDownload, Flags: versionFlag,
		Help: `
The folder must be new or empty; without one, it gets the site's name.

Options:
  --version ID    of an earlier version; "ef pages show" lists them`},
}

type filesOptions struct{ version, folder string }

func versionFlag(fl *flag.FlagSet) any {
	o := &filesOptions{}
	fl.StringVar(&o.version, "version", "", "")
	return o
}

type site struct {
	ID, Name, URL, State, Why, Version, Page string
	Files                                    int
	Bytes                                    int64
	Published                                *time.Time
}

// stateWord is how a site's state reads.
func (s *site) stateWord() string {
	switch s.State {
	case "down":
		return "taken down"
	case "empty":
		return "not published"
	}
	return s.State
}

func sitePath(name string) string {
	// an address works too, with or without https:// and a path
	if _, rest, ok := strings.Cut(name, "://"); ok {
		name = rest
	}
	name, _, _ = strings.Cut(name, "/")
	return "/api/v1/pages/sites/" + url.PathEscape(name)
}

func pagesList(e *env, _ []string, _ any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var in struct{ Sites []site }
	raw, err := c.get(e, "/api/v1/pages/sites", nil, &in)
	if err != nil || e.answer(raw) {
		return err
	}
	if len(in.Sites) == 0 {
		e.say("No sites yet. Publish the first one: ef pages create ./dist")
		return nil
	}
	t := &table{head: []string{"NAME", "STATE", "FILES", "SIZE", "PUBLISHED", "ADDRESS"}}
	for _, s := range in.Sites {
		t.add(s.Name, s.stateWord(), number(int64(s.Files)), size(s.Bytes), at(s.Published), s.URL)
	}
	e.table(t)
	for _, s := range in.Sites {
		if s.Why != "" {
			e.say("\n%s: %s", s.Name, s.Why)
		}
	}
	return nil
}

func pagesShow(e *env, args []string, _ any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var s struct {
		site
		Address  string
		Password bool
		Ends     *time.Time
		Domains  []struct {
			Domain, State, Text, Problem string
			Main                         bool
			Records                      []struct{ Type, Name, Value string }
		}
		Versions []struct {
			ID, By  string
			Live    bool
			Created *time.Time
			Files   int
			Bytes   int64
		}
	}
	raw, err := c.get(e, sitePath(args[0]), nil, &s)
	if err != nil || e.answer(raw) {
		return err
	}
	t := &table{}
	t.add("Site", s.Name)
	t.add("Address", s.URL)
	if s.Address != s.URL {
		t.add("On Edgefort", s.Address)
	}
	t.add("State", s.stateWord())
	if s.Version != "" {
		t.add("Live", fmt.Sprintf("%s %s, %s, published %s", number(int64(s.Files)), plural(s.Files, "file", "files"), size(s.Bytes), at(s.Published)))
	}
	if s.Password {
		t.add("Password", "yes")
	}
	if s.Ends != nil {
		t.add("Ends", at(s.Ends)+", then it is deleted")
	}
	t.add("Open", s.Page)
	e.table(t)
	if s.Why != "" {
		e.print("\n%s", s.Why)
	}
	for _, d := range s.Domains {
		e.print("\n%s: %s", d.Domain, strings.TrimSpace(d.Text+" "+d.Problem))
		if len(d.Records) > 0 {
			r := &table{head: []string{"TYPE", "NAME", "VALUE"}}
			for _, x := range d.Records {
				r.add(x.Type, x.Name, x.Value)
			}
			e.table(r)
		}
	}
	if len(s.Versions) > 0 {
		e.print("")
		v := &table{head: []string{"VERSION", "PUBLISHED", "FILES", "SIZE", "BY", ""}}
		for _, x := range s.Versions {
			live := ""
			if x.Live {
				live = "live"
			}
			v.add(x.ID, at(x.Created), number(int64(x.Files)), size(x.Bytes), or(x.By, "-"), live)
		}
		e.table(v)
	}
	return nil
}

func pagesCreate(e *env, args []string, opts any) error {
	o := opts.(*deployOptions)
	c, err := e.client()
	if err != nil {
		return err
	}
	if o.quiet {
		e.live, c.live = nil, nil
	}
	d := &deployer{client: c, env: e, quiet: o.quiet || e.json, files: &http.Client{CheckRedirect: stay}}
	files, done, err := d.collect(args[0])
	defer done()
	if err != nil {
		return err
	}
	var s site
	if _, err := c.call(e, http.MethodPost, "/api/v1/pages/sites", map[string]any{"name": o.name, "files": files}, &s, true); err != nil {
		return err
	}
	d.site, d.base = s.Name, sitePath(s.ID)+"/deploys"
	if err := d.send(files); err != nil {
		return fmt.Errorf("the site %s was made, but its files were not published: %w. Try again: ef deploy %s --site %s", s.Name, err, args[0], s.Name)
	}
	return nil
}

func pagesRollback(e *env, args []string, _ any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var s struct {
		site
		Changed bool
		Before  string `json:"version_before"`
	}
	raw, err := c.call(e, http.MethodPost, sitePath(args[0])+"/rollback", map[string]string{"version": args[1]}, &s)
	if err != nil || e.answer(raw) {
		return err
	}
	if !s.Changed {
		e.say("That version is live already.")
	} else {
		e.say("The earlier version is live again; visitors get it within a minute.")
		if s.Before != "" {
			e.say("To undo it: ef pages rollback %s %s", s.Name, s.Before)
		}
	}
	e.print("%s", s.URL)
	return nil
}

type siteFile struct {
	Path, Hash, URL string
	Size            int64
	Data            []byte
}

type siteFiles struct {
	Site, Version string
	Files         []siteFile
}

func filesQuery(o *filesOptions) url.Values {
	q := url.Values{}
	if o.version != "" {
		q.Set("version", o.version)
	}
	if o.folder != "" {
		q.Set("folder", o.folder)
	}
	return q
}

func pagesFiles(e *env, args []string, opts any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var in siteFiles
	raw, err := c.get(e, sitePath(args[0])+"/files", filesQuery(opts.(*filesOptions)), &in)
	if err != nil || e.answer(raw) {
		return err
	}
	if len(in.Files) == 0 {
		e.say("No files there.")
		return nil
	}
	t := &table{head: []string{"SIZE", "FILE"}}
	for _, f := range in.Files {
		t.add(size(f.Size), f.Path)
	}
	e.table(t)
	return nil
}

// download gets one file, and checks that it is the published one.
func (c *client) download(ctx context.Context, f *siteFile, w io.Writer) error {
	h := sha256.New()
	to := io.MultiWriter(w, h)
	if f.URL == "" {
		if _, err := to.Write(f.Data); err != nil {
			return err
		}
	} else {
		if err := secureURL(f.URL); err != nil {
			return fmt.Errorf("%s: its address %w", f.Path, err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
		if err != nil {
			return redact(err)
		}
		resp, err := (&http.Client{CheckRedirect: stay}).Do(req) // without the login: the address is signed
		if err != nil {
			return redact(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("%s could not be downloaded: status %d", f.Path, resp.StatusCode)
		}
		if _, err := io.Copy(to, resp.Body); err != nil {
			return redact(err)
		}
	}
	if hex.EncodeToString(h.Sum(nil)) != f.Hash {
		return fmt.Errorf("%s did not arrive whole. Try again", f.Path)
	}
	return nil
}

func pagesCat(e *env, args []string, opts any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var in siteFiles
	if _, err := c.call(e, http.MethodPost, sitePath(args[0])+"/downloads", map[string]any{"version": opts.(*filesOptions).version, "paths": args[1:]}, &in); err != nil {
		return err
	}
	if len(in.Files) != 1 {
		return errors.New("unexpected answer from the app: not one file")
	}
	f := &in.Files[0]
	if !e.term {
		return c.download(e, f, e.out)
	}
	if f.Size > 10<<20 {
		return fmt.Errorf("%s is %s. Save it to a file: ef pages cat %s %s > %s", f.Path, size(f.Size), args[0], f.Path, filepath.Base(f.Path))
	}
	var b bytes.Buffer
	if err := c.download(e, f, &b); err != nil {
		return err
	}
	if !utf8.Valid(b.Bytes()) || bytes.ContainsAny(b.Bytes(), "\x00\x1b") {
		return fmt.Errorf("%s is not text. Save it to a file: ef pages cat %s %s > %s", f.Path, args[0], f.Path, filepath.Base(f.Path))
	}
	_, err = e.out.Write(b.Bytes())
	return err
}

func pagesDownload(e *env, args []string, opts any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var in siteFiles
	if _, err := c.get(e, sitePath(args[0])+"/files", filesQuery(opts.(*filesOptions)), &in); err != nil {
		return err
	}
	dir := in.Site
	if len(args) > 1 {
		dir = args[1]
	}
	if !filepath.IsLocal(in.Site) {
		return errors.New("unexpected answer from the app: the site's name")
	}
	if old, err := os.ReadDir(dir); err == nil && len(old) > 0 {
		return fmt.Errorf("%s is not empty. Name a new folder: ef pages download %s <folder>", dir, args[0])
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var total int64
	for _, f := range in.Files {
		if !filepath.IsLocal(filepath.FromSlash(f.Path)) {
			return fmt.Errorf("the site has a file that cannot be saved on this computer: %s", f.Path)
		}
		total += f.Size
	}
	if !e.json {
		e.say("Saving %d %s (%s) to %s", len(in.Files), plural(len(in.Files), "file", "files"), size(total), dir)
	}
	var files, bytes atomic.Int64
	defer e.live.wait(func() string {
		return fmt.Sprintf("Saving %s of %s files, %s of %s", number(files.Load()), number(int64(len(in.Files))), size(min(bytes.Load(), total)), size(total))
	}, true)()
	for i := 0; i < len(in.Files); i += 200 {
		var paths []string
		for _, f := range in.Files[i:min(i+200, len(in.Files))] {
			paths = append(paths, f.Path)
		}
		var got siteFiles
		if _, err := c.call(e, http.MethodPost, sitePath(args[0])+"/downloads", map[string]any{"version": in.Version, "paths": paths}, &got); err != nil {
			return err
		}
		if err := c.saveAll(e, dir, paths, got.Files, &files, &bytes); err != nil {
			return err
		}
	}
	if e.json {
		e.answer(fmt.Appendf(nil, `{"site":%q,"version":%q,"folder":%q,"files":%d,"bytes":%d}`, in.Site, in.Version, dir, len(in.Files), total))
		return nil
	}
	e.print("%s", dir)
	return nil
}

// counter counts the bytes that go through it.
type counter struct{ n *atomic.Int64 }

func (c counter) Write(p []byte) (int, error) { c.n.Add(int64(len(p))); return len(p), nil }

// saveAll downloads some files into dir, several at a time; the first error counts.
func (c *client) saveAll(ctx context.Context, dir string, asked []string, files []siteFile, done, got *atomic.Int64) error {
	if len(files) != len(asked) {
		return errors.New("unexpected answer from the app: not the files that were asked for")
	}
	for i := range files {
		if files[i].Path != asked[i] {
			return fmt.Errorf("unexpected answer from the app: a file called %q", files[i].Path)
		}
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	jobs := make(chan *siteFile)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for f := range jobs {
				if ctx.Err() == nil {
					if err := c.save(ctx, filepath.Join(dir, filepath.FromSlash(f.Path)), f, got); err != nil {
						cancel(err)
					}
					done.Add(1)
				}
			}
		})
	}
	for i := range files {
		jobs <- &files[i]
	}
	close(jobs)
	wg.Wait()
	return context.Cause(ctx)
}

func (c *client) save(ctx context.Context, to string, f *siteFile, got *atomic.Int64) error {
	if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(to, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if err := errors.Join(c.download(ctx, f, io.MultiWriter(out, counter{got})), out.Close()); err != nil {
		_ = os.Remove(to)
		return err
	}
	return nil
}
