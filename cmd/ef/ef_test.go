package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// app is a small Edgefort to talk to: it signs in, and answers what a test gives it.
type app struct {
	*httptest.Server
	mu      sync.Mutex
	access  string // the token that works now
	refresh string
	n       int // how many tokens were given out
	asked   []string
	answers map[string]any // "GET /api/v1/..." -> the answer; a string: an error with status 422
}

func (a *app) tokens(w http.ResponseWriter) {
	a.n++
	a.access, a.refresh = fmt.Sprintf("access-%d", a.n), fmt.Sprintf("refresh-%d", a.n)
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": a.access, "refresh_token": a.refresh, "expires_in": 3600})
}

func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	switch {
	case r.URL.Path == "/oauth/token" && form.Get("grant_type") == "authorization_code":
		if form.Get("code") != "good" || form.Get("client_id") != clientID || len(form.Get("code_verifier")) < 43 {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant","error_description":"This code does not work any more."}`)
			return
		}
		a.tokens(w)
	case r.URL.Path == "/oauth/token":
		if form.Get("refresh_token") != a.refresh {
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":"invalid_grant"}`)
			return
		}
		a.tokens(w)
	case r.URL.Path == "/oauth/revoke":
		a.asked = append(a.asked, "revoke "+form.Get("token"))
	case r.Header.Get("Authorization") != "Bearer "+a.access:
		w.WriteHeader(401)
		fmt.Fprint(w, `{"error":"This login has ended. Run: ef login"}`)
	default:
		a.asked = append(a.asked, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
		out, ok := a.answers[r.Method+" "+r.URL.Path]
		if says, bad := out.(string); bad || !ok {
			w.WriteHeader(422)
			out = map[string]string{"error": or(says, "no answer for "+r.URL.Path)}
		}
		_ = json.NewEncoder(w).Encode(out)
	}
}

// signedIn is an app, and a home folder with a login to it.
func signedIn(t *testing.T) *app {
	t.Helper()
	a := &app{answers: map[string]any{}}
	a.Server = httptest.NewServer(a)
	t.Cleanup(a.Close)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("EDGEFORT_API", a.URL)
	t.Setenv("EDGEFORT_TOKEN", "")
	t.Setenv("EDGEFORT_PROFILE", "")
	t.Setenv("SSH_CONNECTION", "")
	t.Setenv("DISPLAY", ":0")
	a.n, a.access, a.refresh = 1, "access-1", "refresh-1"
	file, _ := loginFile("")
	if err := (&login{App: a.URL, Access: a.access, Refresh: a.refresh, Expires: time.Now().Add(time.Hour), file: file}).save(); err != nil {
		t.Fatal(err)
	}
	return a
}

// ef runs one command line.
func ef(t *testing.T, in string, args ...string) (int, string, string) {
	t.Helper()
	var out, err bytes.Buffer
	code := (&env{Context: t.Context(), out: &out, err: &err, in: strings.NewReader(in)}).main(args)
	return code, out.String(), err.String()
}

func TestUsage(t *testing.T) {
	for _, g := range groups() {
		for _, c := range g.Commands {
			code, out, _ := ef(t, "", append(strings.Fields(c.Name), "--help")...)
			if c.Name != "version" && (code != 0 || !strings.HasPrefix(out, "Usage: ef "+c.Name)) {
				t.Errorf("%s --help: %d %s", c.Name, code, out)
			}
			for _, line := range strings.Split(out, "\n") {
				if len(line) > 110 {
					t.Errorf("%s --help has a long line: %s", c.Name, line)
				}
				if strings.HasPrefix(line, "  --") && !optionLine.MatchString(line) {
					t.Errorf("%s --help has a line that makes no option: %s", c.Name, line)
				}
			}
			if c.Flags == nil {
				continue
			}
			fl := flag.NewFlagSet("", flag.ContinueOnError)
			c.Flags(fl)
			fl.VisitAll(func(f *flag.Flag) {
				if !strings.Contains(c.Help, "--"+f.Name) {
					t.Errorf("%s does not explain --%s", c.Name, f.Name)
				}
			})
		}
	}
	for _, x := range []struct {
		args string
		code int
		says string
	}{
		{"", 2, "Usage: ef <command>"}, {"help", 0, ""}, {"version", 0, ""}, {"nope", 2, `there is no command "nope"`}, {"pages", 0, ""},
		{"pages nope", 2, `there is no command "pages nope"`}, {"pages show", 2, "something is missing: ef pages show <site>"}, {"pages show a b", 2, "one argument too many"},
		{"pages list --nope", 2, "there is no option --nope"}, {"help pages", 0, ""}, {"pages domain", 0, ""}, {"pages domain nope", 2, `there is no command "pages domain nope"`}, {"monitor nope --help", 2, `there is no command "monitor nope"`}, {"deploy", 2, "name what to publish"},
		{"account --profile ../x", 2, "a profile's name"}, {"monitor add x --kind nope", 2, "--kind is"}, {"monitor add db --kind tcp", 2, "host:port"},
		{"monitor add https://a.example --expect 1", 2, "--expect is for --kind dns"}, {"monitor add https://a.example --every soon", 2, "write it as 5m, 1h or 7d"},
		{"monitor add https://a.example --contains a --without b", 2, "one text"},
	} {
		t.Setenv("HOME", t.TempDir())
		if code, _, says := ef(t, "", strings.Fields(x.args)...); code != x.code || !strings.Contains(says, x.says) {
			t.Errorf("ef %s: %d %s", x.args, code, says)
		}
	}
}

func TestParse(t *testing.T) {
	for in, want := range map[string]string{
		"a --site x b": "x false a|b", "--site=x a": "x false a", "a --add": " true a", "a -- --add": " false a|--add", "-- --site x": " false --site|x",
		"--add -- -a": " true -a", "a b --site x --add": "x true a|b",
	} {
		fl := flag.NewFlagSet("", flag.ContinueOnError)
		site, add := fl.String("site", "", ""), fl.Bool("add", false, "")
		rest, err := parse(fl, strings.Fields(in))
		if got := fmt.Sprint(*site, " ", *add, " ", strings.Join(rest, "|")); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
}

func TestSeconds(t *testing.T) {
	for in, want := range map[string]int{"5m": 300, "1h": 3600, "7d": 604800, "90s": 90, "": 0, "5": 0, "m": 0, "-5m": 0, "1.5h": 0, "5 m": 0, "05m": 0, "99999999999d": 0} {
		got, err := seconds(in)
		if got != want || (err == nil) != (want > 0) {
			t.Errorf("%q: %d %v", in, got, err)
		}
		if want > 0 && in != "90s" && every(want) != in {
			t.Errorf("%d is written %s", want, every(want))
		}
	}
}

func TestTable(t *testing.T) {
	var b bytes.Buffer
	tb := &table{head: []string{"NAME", "STATE", "WHY"}}
	tb.add("árvíz", "up", "")
	tb.add("a\x1b[31m\u202eb", "down", "x\r\ty\x07")
	tb.write(&b, false)
	if want := "NAME    STATE  WHY\nárvíz   up\na[31mb  down   xy\n"; b.String() != want {
		t.Errorf("%q", b.String())
	}
	b.Reset()
	tb.write(&b, true)
	if !strings.Contains(b.String(), "\x1b[31mdown\x1b[0m") {
		t.Errorf("%q", b.String())
	}
	if size(1536) != "2 KB" || size(5<<30) != "5.0 GB" || number(1234567) != "1,234,567" || lasted(3*time.Hour+62*time.Second) != "3h 1m" || lasted(50*time.Hour) != "2d 2h" {
		t.Error(size(1536), number(1234567), lasted(3*time.Hour+62*time.Second))
	}
	b.Reset()
	(&table{rows: [][]string{{"hook", "Webhook answered 404\n<!doctype html>\n  <p>no"}}}).write(&b, false)
	if b.String() != "hook  Webhook answered 404 <!doctype html> <p>no\n" {
		t.Errorf("a cell with line breaks: %q", b.String())
	}
}

func TestMayText(t *testing.T) {
	all := map[string]string{"pages": "full", "monitor": "full", "analytics": "full", "ai": "full", "mail": "full", "team": "full"}
	for want, a := range map[string]account{
		"do everything":            {Access: all},
		"do everything but delete": {Access: all, NoDelete: true},
		"do everything in Pages, and read Monitor, and not delete anything": {Access: map[string]string{"pages": "full", "monitor": "read"}, NoDelete: true},
		"read Monitor": {Access: map[string]string{"monitor": "read"}, NoDelete: true},
	} {
		if got := a.may(); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// TestLogin: the browser answers to this computer, and only the right answer counts.
func TestLogin(t *testing.T) {
	a := signedIn(t)
	a.answers["GET /api/v1/account"] = map[string]any{"organization": "Bakery", "email": "anna@x.test", "access": map[string]string{"pages": "write", "monitor": "read", "ai": "read"},
		"access_page": "https://app.example/settings/apps/1"}
	open := openBrowser
	defer func() { openBrowser = open }()
	visit := func(addr string, change map[string]string) (int, string) {
		u, _ := url.Parse(addr)
		q := u.Query()
		if q.Get("client_id") != clientID || q.Get("code_challenge_method") != "S256" || q.Get("state") == "" || !strings.HasPrefix(addr, a.URL+"/oauth/authorize?") {
			t.Errorf("the address: %s", addr)
		}
		back := url.Values{"state": {q.Get("state")}, "iss": {a.URL}, "code": {"good"}}
		for k, v := range change {
			back.Set(k, v)
		}
		res, err := http.Get(q.Get("redirect_uri") + "?" + back.Encode())
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		defer res.Body.Close()
		page, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(page)
	}
	openBrowser = func(addr string) error {
		go func() {
			for _, bad := range []map[string]string{{"state": "other"}, {"iss": "https://evil.example"}, {"state": "other", "error": "access_denied"}} {
				if st, _ := visit(addr, bad); st != 404 {
					t.Errorf("an answer with %v counts: %d", bad, st)
				}
			}
			if st, page := visit(addr, nil); st != 200 || !strings.Contains(page, "ef is connected") {
				t.Errorf("%d %s", st, page)
			}
		}()
		return nil
	}
	code, out, says := ef(t, "", "login")
	if code != 0 || out != "" || !strings.Contains(says, "Signed in to Bakery as anna@x.test. ef may read and change Pages, and read Monitor and AI Gateway.") {
		t.Fatal(code, out, says)
	}
	if !strings.Contains(strings.Join(a.asked, "\n"), "revoke refresh-1") {
		t.Error("the login before stays connected")
	}
	l, err := readLogin("")
	if err != nil || l.Access != "access-2" || strings.Contains(says, l.Access) || strings.Contains(says, l.Refresh) {
		t.Fatal(err, l, says)
	}
	if runtime.GOOS != "windows" {
		if st, _ := os.Stat(l.file); st.Mode().Perm() != 0o600 {
			t.Error("others can read the login:", st.Mode())
		}
	}

	openBrowser = func(addr string) error {
		go visit(addr, map[string]string{"error": "access_denied", "code": ""})
		return nil
	}
	if code, _, says := ef(t, "", "login", "--profile", "two"); code != 1 || !strings.Contains(says, "you said no in the browser") {
		t.Error(code, says)
	}
	if l, _ := readLogin("two"); l != nil {
		t.Error("a login that was refused is kept")
	}

	// a code to paste
	openBrowser = func(string) error { t.Error("a browser opens"); return nil }
	code, _, says = ef(t, " good \nrest", "login", "--no-browser", "--profile", "two")
	if code != 0 || !strings.Contains(says, url.QueryEscape(a.URL+"/oauth/code")) {
		t.Error(code, says)
	}
	if code, _, says := ef(t, "bad\n", "login", "--no-browser", "--profile", "three"); code != 1 || !strings.Contains(says, "This code does not work any more.") {
		t.Error(code, says)
	}
	if code, _, says := ef(t, "\n", "login", "--no-browser", "--profile", "three"); code != 1 || !strings.Contains(says, "no code") {
		t.Error(code, says)
	}

	if code, _, says := ef(t, "", "logout", "--profile", "two"); code != 0 || !strings.Contains(says, "Signed out.") {
		t.Error(code, says)
	}
	if l, _ := readLogin("two"); l != nil {
		t.Error("still signed in")
	}
	if code, _, says := ef(t, "", "logout", "--profile", "two"); code != 0 || !strings.Contains(says, "You are not signed in in the profile two.") {
		t.Error(code, says)
	}
}

// TestRefresh: a token that ended is renewed once, and one that another ef renewed is taken from the file.
func TestRefresh(t *testing.T) {
	a := signedIn(t)
	a.answers["GET /api/v1/pages/sites"] = map[string]any{"sites": []any{}}
	a.access = "gone" // the app ended it early
	if code, _, says := ef(t, "", "pages", "list"); code != 0 || a.n != 2 {
		t.Fatal(code, says, a.n)
	}
	e := &env{Context: t.Context(), err: io.Discard, out: io.Discard}
	one, _ := e.client()
	two, _ := e.client()
	a.access = "gone"
	for _, c := range []*client{one, two} {
		if _, err := c.get(e, "/api/v1/pages/sites", nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if a.n != 3 {
		t.Errorf("two at once renewed it %d times", a.n-2)
	}
	l, _ := readLogin("")
	l.Expires = time.Now().Add(-time.Hour)
	_ = l.save()
	if code, _, says := ef(t, "", "pages", "list"); code != 0 || a.n != 4 {
		t.Error("before it ends:", code, says, a.n)
	}
	a.access, a.refresh = "gone", "gone"
	if code, _, says := ef(t, "", "pages", "list"); code != 1 || says != "ef: your login has ended. Run: ef login\n" {
		t.Error(code, says)
	}
	t.Setenv("EDGEFORT_API", "https://other.example")
	if code, _, says := ef(t, "", "pages", "list"); code != 1 || !strings.Contains(says, "this login is for "+a.URL) {
		t.Error(code, says)
	}
}

// TestDownload: a site is saved whole, only where nothing is yet, and never outside its folder.
func TestDownload(t *testing.T) {
	a := signedIn(t)
	sum := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
	files := []map[string]any{{"path": "index.html", "size": 5, "hash": sum("hello"), "data": []byte("hello")}, {"path": "a/b.txt", "size": 2, "hash": sum("ok"), "data": []byte("ok")}}
	give := func(list, got []map[string]any) {
		a.answers["GET /api/v1/pages/sites/shop/files"] = map[string]any{"site": "shop", "version": "v1", "files": list}
		a.answers["POST /api/v1/pages/sites/shop/downloads"] = map[string]any{"version": "v1", "files": got}
	}
	give(files, files)
	t.Chdir(t.TempDir())
	if code, out, says := ef(t, "", "pages", "download", "https://shop/"); code != 0 || out != "shop\n" {
		t.Fatal(code, says)
	}
	if b, _ := os.ReadFile(filepath.Join("shop", "a", "b.txt")); string(b) != "ok" {
		t.Errorf("%q", b)
	}
	if code, _, says := ef(t, "", "pages", "download", "shop"); code != 1 || !strings.Contains(says, "shop is not empty") {
		t.Error(code, says)
	}
	if code, out, _ := ef(t, "", "pages", "cat", "shop", "index.html"); code != 1 || out != "" {
		t.Error("two files for one:", code, out)
	}
	for name, x := range map[string][2][]map[string]any{
		"outside":     {{{"path": "../evil", "size": 1, "hash": "x"}}, nil},
		"rooted":      {{{"path": "/etc/evil", "size": 1, "hash": "x"}}, nil},
		"another one": {files[:1], {{"path": "../evil", "size": 5, "hash": sum("hello"), "data": []byte("hello")}}},
		"changed":     {files[:1], {{"path": "index.html", "size": 5, "hash": sum("hello"), "data": []byte("hacks")}}},
		"plain http":  {files[:1], {{"path": "index.html", "size": 5, "hash": sum("hello"), "url": "http://files.example/x?sig=1"}}},
	} {
		give(x[0], x[1])
		code, _, says := ef(t, "", "pages", "download", "shop", "new-"+strings.Fields(name)[0])
		if code != 1 || strings.Contains(says, "sig=1") {
			t.Errorf("%s: %d %s", name, code, says)
		}
		if _, err := os.Stat("../evil"); err == nil {
			t.Fatal("a file was saved outside the folder")
		}
	}
}

// TestCommands: what the commands ask for, and how the answers read.
func TestCommands(t *testing.T) {
	a := signedIn(t)
	when := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	a.answers["GET /api/v1/monitors"] = map[string]any{"monitors": []any{map[string]any{"name": "Shop", "kind": "http", "target": "https://a.example", "every_seconds": 300, "state": "down",
		"since": when, "why": "It answered 500."}}}
	a.answers["POST /api/v1/monitors"] = map[string]any{"name": "Nightly", "every_seconds": 86400, "ping_url": "https://app.example/p/x"}
	a.answers["POST /api/v1/monitors/My shop/pause"] = map[string]any{"name": "My shop", "changed": true, "paused": true}
	a.answers["POST /api/v1/pages/sites/shop/rollback"] = map[string]any{"name": "shop", "url": "https://shop.example", "changed": true, "version_before": "v2"}
	a.answers["GET /api/v1/analytics/stats"] = map[string]any{"name": "shop", "days": 7, "visitors": 1234, "views": 5678, "pages": []any{map[string]any{"name": "/", "count": 900}}}
	a.answers["GET /api/v1/pages/sites"] = "Something is wrong."
	for _, x := range []struct {
		args       []string
		code       int
		asked, out string
		says       string
	}{
		{[]string{"monitor", "list"}, 0, "GET /api/v1/monitors", "https://a.example", ""},
		{[]string{"monitor", "list", "--json"}, 0, "GET /api/v1/monitors", `"state": "down"`, ""},
		{[]string{"monitor", "add", "Nightly", "--kind", "heartbeat", "--every", "1d", "--grace=1h"}, 0, `{"every_seconds":86400,"grace_seconds":3600,"kind":"heartbeat","name":"Nightly"}`, "https://app.example/p/x\n", "keep it private"},
		{[]string{"monitor", "add", "https://a.example", "--without", "Error", "--status", "200"}, 0, `{"keyword":"Error","keyword_absent":true,"kind":"http","status":"200","url":"https://a.example"}`, "", ""},
		{[]string{"monitor", "add", "[::1]:25", "--kind", "tcp"}, 0, `"host":"::1","kind":"tcp","port":25`, "", ""},
		{[]string{"monitor", "pause", "My shop"}, 0, "POST /api/v1/monitors/My%20shop/pause", "", "My shop is paused"},
		{[]string{"pages", "rollback", "https://shop/", "v1"}, 0, `POST /api/v1/pages/sites/shop/rollback {"version":"v1"}`, "https://shop.example\n", "To undo it: ef pages rollback shop v2"},
		{[]string{"analytics", "stats", "shop", "--days", "7"}, 0, "days=7", "1,234 visitors, 5,678 page views", ""},
		{[]string{"pages", "list"}, 1, "GET /api/v1/pages/sites", "", "ef: Something is wrong."},
	} {
		a.asked = nil
		code, out, says := ef(t, "", x.args...)
		if code != x.code || !strings.Contains(strings.Join(a.asked, "\n"), x.asked) || !strings.Contains(out, x.out) || !strings.Contains(says, x.says) {
			t.Errorf("ef %s: %d\nasked %v\nout %s\nsays %s", strings.Join(x.args, " "), code, a.asked, out, says)
		}
	}
}

// TestDeployLogin: with a login the site must be named, and the app is asked in its name.
func TestDeployLogin(t *testing.T) {
	a := signedIn(t)
	dir := t.TempDir()
	write(t, filepath.Join(dir, "index.html"), "hi")
	if code, _, says := ef(t, "", "deploy", dir); code != 2 || !strings.Contains(says, "--site NAME") {
		t.Error(code, says)
	}
	id := "01kd2v7m4q8r9s3t5w6x0y1z2a"
	a.answers["GET /api/v1/pages/sites/shop"] = map[string]any{"id": "s1", "name": "shop"}
	a.answers["POST /api/v1/pages/sites/s1/deploys"] = map[string]any{"deploy": id, "send": []string{}, "kept": 3, "bytes": 99}
	a.answers["POST /api/v1/pages/sites/s1/deploys/"+id+"/publish"] = map[string]any{"url": "https://shop.example", "state": "live"}
	code, out, says := ef(t, "", "deploy", dir, "--site", "shop", "--remove", "old.html", "--json")
	var res result
	if err := json.Unmarshal([]byte(out), &res); err != nil || code != 0 || says != "" || res.Files != 3 || res.Bytes != 99 || res.URL != "https://shop.example" {
		t.Error(code, out, says)
	}
	if all := strings.Join(a.asked, "\n"); !strings.Contains(all, `"merge":true,"remove":["old.html"]`) {
		t.Error(all)
	}
}

// TestStop: Ctrl-C ends a wait at once.
func TestStop(t *testing.T) {
	signedIn(t)
	ctx, stop := context.WithCancel(t.Context())
	defer func(open func(string) error) { openBrowser = open }(openBrowser)
	openBrowser = func(string) error { stop(); return nil }
	start := time.Now()
	if code := (&env{Context: ctx, out: io.Discard, err: io.Discard, in: strings.NewReader("")}).main([]string{"login"}); code != 130 || time.Since(start) > 5*time.Second {
		t.Error(code, time.Since(start))
	}
}

// TestLive: the line shows only what takes a while, goes away before other text, and leaves nothing behind.
func TestLive(t *testing.T) {
	var b bytes.Buffer
	l := &live{w: &b}
	l.during("Quick")()
	if b.Len() != 0 {
		t.Errorf("%q", b.String())
	}
	n := 0
	stop := l.wait(func() string { n++; return fmt.Sprintf("Sending %d", n) }, true)
	l.wait(func() string { return "Asking" }, false)() // what is known already says more
	time.Sleep(showAfter + 250*time.Millisecond)
	fmt.Fprintln(l, "a line")
	stop()
	stop()
	got := b.String()
	if !strings.Contains(got, " Sending 1\x1b[K") || strings.Contains(got, "Asking") || !strings.Contains(got, "\r\x1b[Ka line\n") || len(l.texts) != 0 {
		t.Errorf("%q", got)
	}
	time.Sleep(150 * time.Millisecond)
	if b.String() != got {
		t.Error("it goes on after its end")
	}
	var none *live
	none.during("x")()
}

// TestUninstall: everything the installer and the logins left goes, and nothing else.
func TestUninstall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links and profiles are for the others")
	}
	a := signedIn(t)
	home, _ := filepath.EvalSymlinks(os.Getenv("HOME"))
	t.Setenv("ZDOTDIR", "")
	bin, local := filepath.Join(home, ".edgefort", "bin"), filepath.Join(home, ".local", "bin")
	exe := filepath.Join(bin, "ef")
	write(t, exe, "program")
	write(t, filepath.Join(local, "other"), "x")
	write(t, filepath.Join(home, "tools", "ef"), "another program")
	t.Setenv("PATH", local+string(os.PathListSeparator)+filepath.Join(home, "tools"))
	for from, to := range map[string]string{filepath.Join(bin, "edgefort"): "ef", filepath.Join(local, "ef"): exe} {
		if err := os.Symlink(to, from); err != nil {
			t.Fatal(err)
		}
	}
	line := "export PATH=\"" + bin + ":$PATH\" " + installMark + "\n"
	write(t, filepath.Join(home, "dotfiles", "zshrc"), "alias a=b\n\n"+line+"# ef, the command line for Edgefort is good\nlast")
	if err := os.Symlink(filepath.Join(home, "dotfiles", "zshrc"), filepath.Join(home, ".zshrc")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(home, ".bashrc"), "export X=1\n\n[ ! -f \"c\" ] || . \"c\" "+installMark+"\n")
	write(t, filepath.Join(home, ".edgefort", "completion.bash"), installMark+": what the Tab key shows.")
	write(t, filepath.Join(home, ".edgefort", "cache", "default-sites.json"), "{}")
	write(t, filepath.Join(home, ".config", "fish", "completions", "ef.fish"), installMark+": what the Tab key shows.")
	write(t, filepath.Join(home, ".config", "fish", "conf.d", "edgefort.fish"), "\nfish_add_path \"x\" "+installMark+"\n")
	defer func(f func() (string, error)) { self = f }(self)
	self = func() (string, error) { return filepath.Join(local, "ef"), nil }

	code, _, says := ef(t, "", "uninstall")
	if code != 0 || says != "ef is removed from this computer. Your sites and monitors stay as they are.\n" {
		t.Fatal(code, says)
	}
	if !strings.Contains(strings.Join(a.asked, "\n"), "revoke refresh-1") {
		t.Error("the login stays connected")
	}
	for _, p := range []string{".edgefort", ".local/bin/ef", ".config/fish/conf.d/edgefort.fish", ".config/fish/completions/ef.fish"} {
		if _, err := os.Lstat(filepath.Join(home, p)); err == nil {
			t.Errorf("%s is still there", p)
		}
	}
	for p, want := range map[string]string{".zshrc": "alias a=b\n# ef, the command line for Edgefort is good\nlast", ".bashrc": "export X=1\n", "tools/ef": "another program", ".local/bin/other": "x"} {
		if got, _ := os.ReadFile(filepath.Join(home, p)); string(got) != want {
			t.Errorf("%s: %q", p, got)
		}
	}
	if st, _ := os.Lstat(filepath.Join(home, ".zshrc")); st.Mode()&os.ModeSymlink == 0 {
		t.Error("the link to the profile became a file")
	}
}

func tab(t *testing.T, words ...string) string {
	t.Helper()
	args := []string{"__complete"}
	for _, w := range words {
		args = append(args, "="+w)
	}
	code, out, says := ef(t, "", args...)
	if code != 0 || says != "" {
		t.Errorf("%q: %d %s", words, code, says)
	}
	var got []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		v, about, _ := strings.Cut(l, "\t")
		if v == say {
			v += about
		}
		got = append(got, v)
	}
	return strings.Join(got, " ")
}

// ownWords are arguments only the person knows.
var ownWords = []string{"options", "what to check", "file", "name", "when", "title", "text", "to", "to...", "address", "email", "subject", "percent", "amount"}

// TestCompleteKnowsAll: Tab reaches every command and every option, and each says what it is.
func TestCompleteKnowsAll(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	e := &env{Context: t.Context(), out: io.Discard, err: io.Discard}
	for _, g := range groups() {
		for _, c := range g.Commands {
			w := strings.Fields(c.Name)
			if !slices.ContainsFunc(e.complete(w[:len(w)-1], ""), func(x choice) bool { return x.Value == w[len(w)-1] && x.About != "" }) {
				t.Errorf("Tab does not show %s", c.Name)
			}
			shown := e.complete(w, "-")
			fl, _ := e.flags(c)
			fl.VisitAll(func(f *flag.Flag) {
				if !slices.ContainsFunc(shown, func(x choice) bool { return x.Value == "--"+f.Name && x.About != "" }) {
					t.Errorf("Tab does not show --%s of %s", f.Name, c.Name)
				}
			})
			if len(shown) != len(slices.CompactFunc(shown, func(a, b choice) bool { return a == b })) {
				t.Errorf("%s: an option twice", c.Name)
			}
			for _, m := range argName.FindAllStringSubmatch(c.Args, -1) {
				if !slices.Contains(ownWords, m[1]) && e.argValues(strings.TrimSuffix(m[1], "..."), []string{"x"}, nil) == nil {
					t.Errorf("%s: nothing for %s", c.Name, m[1])
				}
			}
		}
	}
}

func TestComplete(t *testing.T) {
	a := signedIn(t)
	a.answers["GET /api/v1/pages/sites"] = map[string]any{"sites": []any{map[string]any{"name": "my-shop", "url": "https://my-shop.example"}, map[string]any{"name": "blog"}}}
	a.answers["GET /api/v1/pages/sites/my-shop"] = map[string]any{"versions": []any{map[string]any{"id": "v2", "live": true}, map[string]any{"id": "v1"}}}
	a.answers["GET /api/v1/monitors"] = map[string]any{"monitors": []any{map[string]any{"name": "Nightly\tbackup\n:files", "state": "up"}}}
	a.answers["GET /api/v1/analytics/sites"] = map[string]any{"sites": []any{}}
	for _, c := range []struct{ line, want string }{
		{"pages rollback |", "my-shop blog"},
		{"pages rollback my-shop |", "v2 v1"},
		{"pages files my-shop --version |", "v2 v1"},
		{"pages list |", "--json --profile --help"},
		{"pages nothing |", ""},
		{"nothing |", ""},
		{"deploy |", askFiles},
		{"deploy ./dist --site |", "my-shop blog"},
		{"deploy ./dist --site my-shop --quiet --json |", "--add --remove --profile --help"},
		{"pages download blog |", askDirs},
		{"pages cat blog |", ""},
		{"monitor add |", ""},
		{"monitor add x --kind |", "http redirect tcp dns heartbeat"},
		{"monitor show |", "Nightly backup :files"},
		{"monitor pause -- |", "Nightly backup :files"},
		{"analytics stats |", say + "There are no websites yet."},
		{"account --profile |", "default"},
		{"account --profile other |", "--json --help"},
		{"pages show --profile other |", say + "Sign in to choose from your own: ef login --profile other"},
		{"help pages |", "list show create rollback files cat download rename password ends keep delete domain token"},
		{"help pages show |", ""},
		{"completion |", "bash fish powershell zsh"},
	} {
		words := append(strings.Fields(strings.TrimSuffix(c.line, "|")), "")
		if got := tab(t, words...); got != c.want {
			t.Errorf("%s: %q, not %q", c.line, got, c.want)
		}
	}
	// the names are asked once a minute, and again after a change
	count := func() int { return strings.Count(strings.Join(a.asked, "\n")+"\n", "GET /api/v1/pages/sites\n") }
	n := count()
	if n != 1 {
		t.Errorf("asked %d times", n)
	}
	a.answers["POST /api/v1/pages/sites/my-shop/rollback"] = map[string]any{"name": "my-shop"}
	ef(t, "", "pages", "rollback", "my-shop", "v1")
	tab(t, "pages", "show", "")
	if tab(t, "pages", "show", ""); count() != n+1 {
		t.Errorf("asked %d times after a change", count())
	}
	ef(t, "", "logout")
	if got := tab(t, "pages", "show", ""); !strings.HasPrefix(got, say+"Sign in") {
		t.Errorf("signed out: %q", got)
	}
}

// TestUpdate: a newer version replaces the program and the Tab files; a wrong or broken download changes nothing.
func TestUpdate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the program in this test is a shell script")
	}
	program := "#!/bin/sh\nif [ $1 = completion ]; then echo 'new " + installMark + "'; else echo ef 1.2.10; fi\n"
	name := "edgefort-" + runtime.GOOS + "-" + runtime.GOARCH
	var z bytes.Buffer
	g := gzip.NewWriter(&z)
	fmt.Fprint(g, program)
	g.Close()
	files := map[string]string{"/VERSION": "1.2.10\n", "/SHA256SUMS": fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(program)), name), "/" + name + ".gz": z.String()}
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/VERSION" {
			asked++
		}
		if body, ok := files[r.URL.Path]; ok {
			fmt.Fprint(w, body)
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	defer func(d, v string, f func() (string, error)) { downloads, version, self = d, v, f }(downloads, version, self)
	downloads, version = srv.URL, "1.2.9"
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CI", "")
	exe, link, zsh := filepath.Join(home, "bin", "ef"), filepath.Join(home, "ef"), filepath.Join(home, ".edgefort", "completion.zsh")
	write(t, exe, "old")
	write(t, zsh, installMark+": old")
	if err := os.Symlink(exe, link); err != nil {
		t.Fatal(err)
	}
	self = func() (string, error) { return link, nil }

	// a person at a terminal hears of it, once a day
	hear := func() string {
		var b bytes.Buffer
		l := &live{w: &b}
		if code := (&env{Context: t.Context(), out: io.Discard, err: l, live: l, in: strings.NewReader("")}).main([]string{"version", "--profile", "x"}); code != 0 {
			t.Fatal(code, b.String())
		}
		e := &env{Context: t.Context(), out: io.Discard, err: l, live: l}
		e.lookForNew("account")()
		return b.String()
	}
	if got := hear(); !strings.Contains(got, "ef 1.2.10 is out, you have 1.2.9. Get it with: ef update") {
		t.Errorf("%q", got)
	}
	if got := hear(); got != "" || asked != 1 {
		t.Errorf("again at once: %q, asked %d times", got, asked)
	}

	kept := func(what string) {
		t.Helper()
		if raw, _ := os.ReadFile(exe); string(raw) != "old" {
			t.Errorf("%s: the program changed", what)
		}
		if all, _ := os.ReadDir(filepath.Dir(exe)); len(all) != 1 {
			t.Errorf("%s: something was left behind", what)
		}
	}
	good := files["/SHA256SUMS"]
	files["/SHA256SUMS"] = strings.Repeat("0", 64) + "  " + name + "\n"
	if code, _, says := ef(t, "", "update"); code != 1 || !strings.Contains(says, "does not match its checksum") {
		t.Error(code, says)
	}
	kept("a wrong checksum")
	files["/SHA256SUMS"], files["/VERSION"] = good, "1.3.0"
	if code, _, says := ef(t, "", "update"); code != 1 || !strings.Contains(says, "does not run on this computer") {
		t.Error(code, says)
	}
	kept("another version")
	files["/VERSION"] = "1.2.10"
	if code, _, says := ef(t, "", "update"); code != 0 || says != "ef is updated from 1.2.9 to 1.2.10.\n" {
		t.Error(code, says)
	}
	if raw, _ := os.ReadFile(exe); string(raw) != program {
		t.Error("the program is the old one")
	}
	if raw, _ := os.ReadFile(zsh); !strings.HasPrefix(string(raw), "new ") {
		t.Errorf("the Tab file is the old one: %s", raw)
	}
	if st, _ := os.Lstat(link); st.Mode()&os.ModeSymlink == 0 {
		t.Error("the link became a file")
	}
	version = "1.2.10"
	if code, _, says := ef(t, "", "update"); code != 0 || says != "ef 1.2.10 is the newest version.\n" {
		t.Error(code, says)
	}
	for _, c := range []struct {
		a, b string
		want bool
	}{{"0.10.0", "0.9.9", true}, {"0.4.2", "0.4.2", false}, {"0.4.1", "0.4.2", false}, {"1.0.0", "dev", false}, {"<html>", "0.4.2", false}, {"0.4.3-rc1", "0.4.2", false}} {
		if newer(c.a, c.b) != c.want {
			t.Errorf("newer(%s, %s)", c.a, c.b)
		}
	}
}
