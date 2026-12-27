package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// change is a command that asks the app to do one thing. The words of its line go into the address or the request, so
// a new command is a few lines here, and its help, its options and the Tab key come with it.
type change struct {
	Method string                                                                      // POST when left out
	Path   string                                                                      // "/api/v1/pages/sites/{site}/domains": {site} is the argument of that name
	Send   string                                                                      // what else goes into the request: "expires", "to=mailbox", "every=every_seconds:time" (sendOption)
	Loses  string                                                                      // what is gone for good; the person types the name of Named, or gives --yes
	Named  string                                                                      // the argument whose name is typed; the first one when left out
	Asks   string                                                                      // a question to answer with yes; "{site}" is the argument of that name
	Again  bool                                                                        // a second try after a lost answer does no harm
	Fails  bool                                                                        // a warning in the answer ends the command with exit code 1
	Fill   func(args []string, o *options, in map[string]any) error                    // more of the request, from the line alone
	With   func(e *env, c *client, args []string, o *options, in map[string]any) error // the same with questions, once signed in
	Show   func(e *env, raw []byte) error                                              // what the answer brings besides its message
}

const yesHelp = `
  --yes         do not ask; for scripts`

func (h change) command(name, args, short, help string) command {
	if h.Loses+h.Asks != "" {
		if strings.Contains(help, "Options:") {
			help += yesHelp
		} else {
			help += "\nOptions:" + yesHelp
		}
	}
	c := command{Name: name, Args: args, Short: short, Help: help}
	c.Min = strings.Count(args, "<")
	c.Max = c.Min + strings.Count(args, "[")
	if strings.Contains(args, "...") {
		c.Max = -1
	}
	if optionLine.MatchString(help) {
		c.Flags = optionsOf(help)
	}
	names := argNames(args)
	c.Run = func(e *env, args []string, opts any) error {
		o, _ := opts.(*options)
		return h.run(e, names, args, o)
	}
	return c
}

func argNames(s string) []string {
	var out []string
	for _, m := range argName.FindAllStringSubmatch(s, -1) {
		out = append(out, strings.TrimSuffix(m[1], "..."))
	}
	return out
}

func (h change) run(e *env, names, args []string, o *options) error {
	in, fill := map[string]any{}, []string{}
	path := h.Path
	send := map[string]sendOption{}
	for _, s := range strings.Fields(h.Send) {
		x := readSend(s)
		send[x.option] = x
	}
	for i, n := range names {
		if i >= len(args) || i > 0 && n == names[i-1] { // "[provider...]" went with the one before
			break
		}
		fill = append(fill, "{"+n+"}", strings.Join(args[i:i+1], ""))
		if strings.Contains(path, "{"+n+"}") {
			path = strings.ReplaceAll(path, "{"+n+"}", url.PathEscape(bare(n, args[i])))
			continue
		}
		x, ok := send["<"+n+">"]
		switch {
		case !ok && (h.With != nil || h.Fill != nil): // they take care of it
		case !ok:
			in[n] = args[i]
		case x.kind == "list":
			in[x.field] = args[i:]
		default:
			if err := x.put(in, args[i:i+1]); err != nil {
				return err
			}
		}
	}
	if o != nil {
		for name, vals := range o.given {
			if x, ok := send[name]; ok {
				if err := x.put(in, vals); err != nil {
					return err
				}
			}
		}
	}
	if h.Fill != nil {
		if err := h.Fill(args, o, in); err != nil {
			return err
		}
	}
	c, err := e.client()
	if err != nil {
		return err
	}
	if h.With != nil {
		if err := h.With(e, c, args, o, in); err != nil {
			return err
		}
	}
	if h.Loses+h.Asks != "" && !o.has("yes") {
		name := ""
		if len(args) > 0 {
			name = args[max(0, slices.Index(names, h.Named))]
		}
		if err := e.sure(h, name, strings.NewReplacer(fill...)); err != nil {
			return err
		}
	}
	var out struct {
		Message string
		Warning bool
		Tried   *struct{ OK bool }
	}
	method := or(h.Method, http.MethodPost)
	raw, err := c.call(e, method, path, in, &out, !h.Again && method != http.MethodPatch)
	if err != nil {
		return err
	}
	if !e.answer(raw) {
		if out.Message != "" || h.Show == nil {
			e.say("%s", or(out.Message, "Done."))
		}
		if h.Show != nil {
			if err := h.Show(e, raw); err != nil {
				return err
			}
		}
	}
	if h.Fails && (out.Warning || out.Tried != nil && !out.Tried.OK) {
		return errSaid
	}
	return nil
}

// errSaid ends a command with exit code 1 when what went wrong is on the screen already.
var errSaid = errors.New("")

// bare takes the address of a site or a website for its name.
func bare(arg, v string) string {
	if arg == "site" || arg == "website" {
		if _, rest, ok := strings.Cut(v, "://"); ok {
			v = rest
		}
		v, _, _ = strings.Cut(v, "/")
	}
	return v
}

// sendOption is an option and the field of the request it fills in: "cert-days=cert_days:number". The kinds: text, time
// (5m), number, list, yes, limit (where "none" is no limit).
type sendOption struct{ option, field, kind string }

func readSend(s string) sendOption {
	s, kind, _ := strings.Cut(s, ":")
	option, field, ok := strings.Cut(s, "=")
	if !ok {
		field = strings.Trim(option, "<>")
	}
	return sendOption{option, field, kind}
}

func (x sendOption) put(in map[string]any, vals []string) error {
	v := vals[len(vals)-1]
	switch x.kind {
	case "yes":
		in[x.field] = v != "false"
	case "list":
		out := []string{}
		for _, v := range vals {
			if v != "" && v != "none" {
				out = append(out, v)
			}
		}
		in[x.field] = out
	case "time":
		n, err := seconds(v)
		if err != nil {
			return err
		}
		in[x.field] = n
	case "number":
		n, err := strconv.Atoi(v)
		if err != nil {
			return usagef("--%s is a number, not %q", x.option, v)
		}
		in[x.field] = n
	case "limit":
		if v == "none" {
			v = ""
		}
		in[x.field] = v
	default:
		in[x.field] = v
	}
	return nil
}

// options are what a command's help lists under "--", so that no option exists without its line there. "--name NAME" takes
// a value, "--all" does not, and "--file PATH..." can stand more than once.
type options struct {
	given map[string][]string
	sw    map[string]bool // those without a value
}

func (o *options) has(name string) bool {
	if o == nil {
		return false
	}
	v, ok := o.given[name]
	return ok && !(o.sw[name] && v[0] == "false")
}

// any tells whether one of these options is given.
func (o *options) any(names ...string) bool { return slices.ContainsFunc(names, o.has) }

func (o *options) get(name string) string {
	if !o.has(name) {
		return ""
	}
	v := o.given[name]
	return v[len(v)-1]
}

type optionValue struct {
	o    *options
	name string
	many bool
}

func (v optionValue) String() string { return "" }

func (v optionValue) IsBoolFlag() bool { return v.o != nil && v.o.sw[v.name] }

func (v optionValue) Set(s string) error {
	if v.many {
		v.o.given[v.name] = append(v.o.given[v.name], s)
		return nil
	}
	if v.o.sw[v.name] && s != "true" && s != "false" {
		return errors.New("write true or false")
	}
	v.o.given[v.name] = []string{s}
	return nil
}

func optionsOf(help string) func(*flag.FlagSet) any {
	return func(fl *flag.FlagSet) any {
		o := &options{map[string][]string{}, map[string]bool{}}
		for _, m := range optionLine.FindAllStringSubmatch(help, -1) {
			if name := m[1][2:]; fl.Lookup(name) == nil {
				o.sw[name] = m[2] == ""
				fl.Var(optionValue{o, name, strings.HasSuffix(m[2], "...")}, name, "")
			}
		}
		return o
	}
}

// ---- questions ----

// sure asks before something that cannot be taken back.
func (e *env) sure(h change, name string, fill *strings.Replacer) error {
	if !e.asks {
		return errors.New("this asks before it goes on, and there is nobody to ask here: nothing was changed. In a script, add --yes")
	}
	if h.Loses == "" {
		got, err := e.question(fill.Replace(h.Asks) + " [y/N] ")
		if err != nil {
			return err
		}
		if got = strings.ToLower(got); got != "y" && got != "yes" {
			return errors.New("nothing was changed")
		}
		return nil
	}
	e.say("%s", fill.Replace(h.Loses))
	got, err := e.question("Type " + clean(name) + " to go on: ")
	if err != nil {
		return err
	}
	if !strings.EqualFold(got, strings.TrimSpace(name)) {
		return errors.New("that is not the name, so nothing was changed")
	}
	return nil
}

// question gives one line the person types.
func (e *env) question(text string) (string, error) {
	fmt.Fprint(e.err, clean(text))
	type line struct {
		text string
		err  error
	}
	got := make(chan line, 1)
	go func() {
		s, err := readLine(e.in)
		got <- line{s, err}
	}()
	select {
	case <-e.Done():
		e.say("")
		return "", e.Err()
	case l := <-got:
		if l.err != nil && !errors.Is(l.err, io.EOF) {
			return "", l.err
		}
		return strings.TrimSpace(l.text), nil
	}
}

// secret gives a password or a key: typed without showing, or from the pipe. It never stands in the command, where the
// shell would keep it.
func (e *env) secret(text string) (string, error) {
	if e.asks {
		hide := showTyping(false)
		defer func() {
			if hide {
				showTyping(true)
				e.say("")
			}
		}()
	} else {
		text = ""
	}
	s, err := e.question(text)
	if err == nil && s == "" {
		err = usagef("it is empty; type it, or send it through a pipe")
	}
	return s, err
}

// text is a longer text: an option, a pipe, or lines typed until Ctrl-D.
func (e *env) text(o *options, name string) (string, error) {
	if o.has(name) {
		return o.get(name), nil
	}
	if e.asks {
		e.say("Write the text. End it with Ctrl-D on a line of its own.")
	}
	type all struct {
		b   []byte
		err error
	}
	got := make(chan all, 1)
	go func() {
		b, err := io.ReadAll(io.LimitReader(e.in, 1<<20))
		got <- all{b, err}
	}()
	select {
	case <-e.Done():
		return "", e.Err()
	case x := <-got:
		s := strings.TrimRight(strings.ReplaceAll(string(x.b), "\r\n", "\n"), "\n ")
		if x.err == nil && strings.TrimSpace(s) == "" {
			return "", usagef("there is no text; give it with --%s, through a pipe, or type it", name)
		}
		return s, x.err
	}
}

// ---- files ----

const attachMax = 4 << 20

// attached reads the files a message to support carries in the request itself.
func attached(paths []string) ([]map[string]string, error) {
	var out []map[string]string
	total := 0
	for _, p := range paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		if total += len(b); total > attachMax {
			return nil, fmt.Errorf("the files are larger than %s in total; send fewer or smaller ones", size(attachMax))
		}
		out = append(out, map[string]string{"name": filepath.Base(p), "data": base64.StdEncoding.EncodeToString(b)})
	}
	return out, nil
}

// upload puts the files of an email where the app says and gives their ids.
func (c *client) upload(ctx context.Context, e *env, path string, files []string) ([]string, error) {
	var ids []string
	d := &deployer{client: c, env: e, files: &http.Client{CheckRedirect: stay}}
	for _, p := range files {
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if !st.Mode().IsRegular() {
			return nil, fmt.Errorf("%s is not a file", p)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		typ := mime.TypeByExtension(filepath.Ext(p))
		var up struct {
			ID, URL string
			Headers map[string]string
		}
		if _, err := c.call(ctx, http.MethodPost, path, map[string]any{"name": filepath.Base(p), "type": or(typ, "application/octet-stream"), "size": len(b),
			"sha256": fmt.Sprintf("%x", sha256.Sum256(b))}, &up); err != nil {
			return nil, err
		}
		f := file{Path: filepath.Base(p), Size: int64(len(b)), open: func() (io.ReadCloser, error) { return os.Open(p) }}
		done := c.live.during("Sending " + filepath.Base(p))
		err = d.upload(ctx, &f, up.URL, up.Headers)
		done()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		ids = append(ids, up.ID)
	}
	return ids, nil
}

// fileAnswer is a file the app hands out: its bytes, or where a big one is.
type fileAnswer struct {
	Name, URL string
	Data      []byte
}

var badName = regexp.MustCompile(`[\x00-\x1f\x7f/\\:*?"<>|]+`)

// saveTo writes a file from the app into a folder, never over one that is there.
func (c *client) saveTo(ctx context.Context, dir, path, called string) (string, error) {
	var f fileAnswer
	if _, err := c.get(ctx, path, nil, &f); err != nil {
		return "", err
	}
	name := or(strings.TrimLeft(badName.ReplaceAllString(clean(or(called, f.Name)), "_"), "."), "file")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ext := filepath.Ext(name)
	to, out := "", (*os.File)(nil)
	for i := 1; out == nil; i++ {
		to = filepath.Join(dir, name)
		if i > 1 {
			to = filepath.Join(dir, fmt.Sprintf("%s-%d%s", strings.TrimSuffix(name, ext), i, ext))
		}
		var err error
		if out, err = os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644); err != nil && (!errors.Is(err, os.ErrExist) || i > 999) {
			return "", err
		}
	}
	err := c.write(ctx, out, f)
	if err = errors.Join(err, out.Close()); err != nil {
		_ = os.Remove(to)
		return "", err
	}
	return to, nil
}

func (c *client) write(ctx context.Context, w io.Writer, f fileAnswer) error {
	if f.URL == "" {
		_, err := w.Write(f.Data)
		return err
	}
	if err := secureURL(f.URL); err != nil {
		return fmt.Errorf("the download address %w", err)
	}
	defer c.live.during("Downloading")()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.URL, nil)
	if err != nil {
		return redact(err)
	}
	resp, err := (&http.Client{Timeout: time.Hour, CheckRedirect: stay}).Do(req)
	if err != nil {
		return redact(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the download answered %d", resp.StatusCode)
	}
	_, err = io.Copy(w, resp.Body)
	return err
}

// ---- lists ----

// read is a command that shows something: it asks, and hands the answer to show unless it is wanted as JSON.
func read[T any](path func(args []string, o *options) (string, url.Values), show func(e *env, in *T, args []string) error) func(*env, []string, any) error {
	return func(e *env, args []string, opts any) error {
		o, _ := opts.(*options)
		c, err := e.client()
		if err != nil {
			return err
		}
		p, q := path(args, o)
		in := new(T)
		raw, err := c.get(e, p, q, in)
		if err != nil || e.answer(raw) {
			return err
		}
		return show(e, in, args)
	}
}

// from is the address a list is read from; "{}" is the first argument.
func from(path string) func([]string, *options) (string, url.Values) {
	return func(args []string, _ *options) (string, url.Values) {
		if len(args) == 0 {
			return path, nil
		}
		return strings.Replace(path, "{}", url.PathEscape(args[0]), 1), nil
	}
}

// answerOf decodes what a change brought back.
func answerOf[T any](show func(e *env, in *T) error) func(*env, []byte) error {
	return func(e *env, raw []byte) error {
		in := new(T)
		if err := json.Unmarshal(raw, in); err != nil {
			return err
		}
		return show(e, in)
	}
}
