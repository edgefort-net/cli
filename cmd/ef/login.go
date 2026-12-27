package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"time"
)

var accountCommands = []command{
	{Name: "login", Args: "[options]", Short: "sign in through the browser", Run: loginRun,
		Flags: func(fl *flag.FlagSet) any { return fl.Bool("no-browser", false, "") },
		Help: `
Your browser opens and asks what ef may read or change, module by module. You can change that later, or
disconnect ef, in Edgefort under Settings, Connected apps.

Options:
  --no-browser      print the address instead, and take a code: for a server you reached over SSH
  --profile NAME    keep this login under a name of its own, for a second organization`},
	{Name: "logout", Short: "sign out on this computer, and disconnect it in Edgefort", Run: logoutRun},
	{Name: "account", Short: "show your organization, what ef may do, and what is used of the plan", Run: accountRun},
	change{Path: "/api/v1/profile/name"}.command("account rename", "<name>", "change your own name", ""),
	{Name: "open", Args: "[page]", Short: "open Edgefort in the browser", Max: 1, Run: openRun, Help: openHelp()},
	completionCommand,
	{Name: "update", Short: "get the newest version of ef", Run: updateRun,
		Help: `
Once a day, a command at a terminal also looks for a new version and tells you. It never does in a pipeline;
EDGEFORT_NO_UPDATE_CHECK=1 turns it off everywhere.`},
	{Name: "uninstall", Short: "remove ef from this computer, and disconnect its logins", Run: uninstallRun,
		Help: "Your sites, monitors and everything else in Edgefort stay as they are."},
	{Name: "version", Short: "print the version", Run: func(e *env, _ []string, _ any) error { e.print("ef %s", version); return nil }},
}

const clientID = "ef-cli"

// login is what "ef login" keeps, one file for each profile: ~/.edgefort/logins/<profile>.json.
type login struct {
	App     string    `json:"app"`
	Access  string    `json:"access_token"`
	Expires time.Time `json:"expires"`
	Refresh string    `json:"refresh_token"`
	file    string
}

var profileRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,40}$`)

func inProfile(p string) string {
	if p == "" {
		return ""
	}
	return " in the profile " + p
}

func loginCommand(p string) string {
	if p == "" {
		return "ef login"
	}
	return "ef login --profile " + p
}

func loginFile(profile string) (string, error) {
	if profile == "" {
		profile = "default"
	}
	if !profileRE.MatchString(profile) {
		return "", usagef("a profile's name can have letters, digits, - and _")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".edgefort", "logins", profile+".json"), nil
}

// readLogin is the login of a profile; nil: there is none.
func readLogin(profile string) (*login, error) {
	p, err := loginFile(profile)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	l := &login{file: p}
	if err := json.Unmarshal(raw, l); err != nil || l.App == "" || l.Refresh == "" || secureURL(l.App) != nil {
		return nil, fmt.Errorf("the login in %s cannot be read. Run: %s", p, loginCommand(profile))
	}
	return l, nil
}

// save writes the file whole or not at all, and only its owner can read it.
func (l *login) save() error {
	_ = os.RemoveAll(cacheDir(l)) // the names of another organization, maybe
	dir := filepath.Dir(l.file)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".login-*") // 0600
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	raw, _ := json.MarshalIndent(l, "", "  ")
	_, err = f.Write(append(raw, '\n'))
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), l.file)
}

type tokens struct {
	Access  string `json:"access_token"`
	Expires int    `json:"expires_in"`
	Refresh string `json:"refresh_token"`
	Error   string `json:"error"`
	Desc    string `json:"error_description"`
}

// token asks the app for tokens; a refusal comes back in Error.
func token(ctx context.Context, app string, f url.Values) (*tokens, error) {
	f.Set("client_id", clientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, app+"/oauth/token", strings.NewReader(f.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", userAgent())
	c := appHTTP()
	c.Timeout = 30 * time.Second
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, err
	}
	var t tokens
	if json.Unmarshal(raw, &t) != nil || resp.StatusCode == http.StatusOK && (t.Access == "" || t.Refresh == "") || resp.StatusCode != http.StatusOK && t.Error == "" {
		return nil, fmt.Errorf("%s answered %d to the sign-in", app, resp.StatusCode)
	}
	return &t, nil
}

// refresh gets a new access token. A refresh token counts once, so the file is read again first: another ef may have
// used it already, and then its tokens are the ones to go on with.
func (c *client) refresh(ctx context.Context) error {
	profile := strings.TrimSuffix(filepath.Base(c.login.file), ".json")
	if profile == "default" {
		profile = ""
	}
	l, err := readLogin(profile)
	if err != nil {
		return err
	}
	ended := fmt.Errorf("your login has ended. Run: %s", loginCommand(profile))
	if l == nil {
		return ended
	}
	if l.App != c.app {
		return errors.New("the login changed while ef was running. Run the command again")
	}
	if l.Access == c.token || time.Until(l.Expires) < time.Minute {
		var t *tokens
		// an exchange is not cut in half: the old token is good for two more minutes, and the new one would be lost
		for try := range 3 {
			if t, err = token(context.WithoutCancel(ctx), l.App, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {l.Refresh}}); err == nil && t.Error != "server_error" {
				break
			}
			if err := wait(ctx, time.Duration(1+2*try)*time.Second); err != nil {
				return err
			}
		}
		switch {
		case err != nil:
			return err
		case t.Error == "invalid_grant":
			return ended
		case t.Error != "":
			return fmt.Errorf("your login could not be renewed: %s", or(t.Desc, t.Error))
		}
		l.Access, l.Refresh, l.Expires = t.Access, t.Refresh, time.Now().Add(time.Duration(t.Expires)*time.Second).UTC()
		if err := l.save(); err != nil {
			return fmt.Errorf("the login could not be saved: %w", err)
		}
	}
	c.login, c.token = l, l.Access
	return nil
}

func random() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// deviceName is this computer's name, so that the person knows it again among the connected apps.
func deviceName() string {
	h, _ := os.Hostname()
	h, _, _ = strings.Cut(h, ".")
	return h
}

// noBrowser tells whether a browser would open where nobody sees it, or not at all.
func noBrowser() bool {
	return os.Getenv("SSH_CONNECTION") != "" || runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" && os.Getenv("WSL_DISTRO_NAME") == ""
}

// openBrowser is replaced in the tests.
var openBrowser = func(addr string) error {
	name, args := "xdg-open", []string{addr}
	switch {
	case os.Getenv("BROWSER") != "" && runtime.GOOS != "windows":
		name = os.Getenv("BROWSER")
	case runtime.GOOS == "darwin":
		name = "open"
	case runtime.GOOS == "windows":
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", addr}
	case os.Getenv("WSL_DISTRO_NAME") != "":
		name = "wslview"
	}
	cmd := exec.Command(name, args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

const loginWait = 10 * time.Minute

func loginRun(e *env, _ []string, opts any) error {
	app, err := appAddress()
	if err != nil {
		return err
	}
	file, err := loginFile(e.profile)
	if err != nil {
		return err
	}
	old, _ := readLogin(e.profile)
	ctx, cancel := context.WithTimeout(e, loginWait)
	defer cancel()
	state, verifier := random(), random()
	sum := sha256.Sum256([]byte(verifier))
	ask := url.Values{"response_type": {"code"}, "client_id": {clientID}, "state": {state}, "code_challenge_method": {"S256"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "device": {deviceName()}}
	var t *tokens
	if *opts.(*bool) || noBrowser() {
		t, err = loginByCode(ctx, e, app, ask, verifier)
	} else {
		t, err = loginByBrowser(ctx, e, app, ask, verifier)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return errors.New("no answer came from the browser in 10 minutes. Run ef login again")
	}
	if err != nil {
		return err
	}
	l := &login{App: app, Access: t.Access, Refresh: t.Refresh, Expires: time.Now().Add(time.Duration(t.Expires) * time.Second).UTC(), file: file}
	if err := l.save(); err != nil {
		revoke(e, l)
		return fmt.Errorf("the login could not be saved: %w", err)
	}
	if old != nil {
		revoke(e, old) // the same computer is not listed twice
	}
	c := &client{app: app, token: l.Access, login: l, http: appHTTP(), err: e.err, live: e.live}
	var acc account
	if _, err := c.get(e, "/api/v1/account", nil, &acc); err != nil {
		return fmt.Errorf("you are signed in, but your account could not be read: %w", err)
	}
	e.say("Signed in to %s as %s. ef may %s.", acc.Organization, acc.Email, acc.may())
	e.say("Change that or disconnect it here: %s", acc.AccessPage)
	return nil
}

func exchange(ctx context.Context, app, code, redirect, verifier string) (*tokens, error) {
	t, err := token(ctx, app, url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}})
	if err != nil {
		return nil, err
	}
	if t.Error != "" {
		return nil, errors.New(or(t.Desc, t.Error))
	}
	return t, nil
}

// loginByCode is for a computer without a browser: the page shows a code to paste here.
func loginByCode(ctx context.Context, e *env, app string, ask url.Values, verifier string) (*tokens, error) {
	back := app + "/oauth/code"
	ask.Set("redirect_uri", back)
	e.say("Open this address in a browser, on any computer:\n\n%s\n", app+"/oauth/authorize?"+ask.Encode())
	fmt.Fprint(e.err, "Paste the code you get there: ")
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
	case <-ctx.Done():
		e.say("")
		return nil, ctx.Err()
	case l := <-got:
		code := strings.TrimSpace(l.text)
		if code == "" {
			return nil, errors.New("no code, so you are not signed in")
		}
		return exchange(ctx, app, code, back, verifier)
	}
}

func readLine(r io.Reader) (string, error) {
	var b strings.Builder
	one := make([]byte, 1)
	for b.Len() < 1000 {
		n, err := r.Read(one)
		if n == 1 && one[0] == '\n' {
			break
		}
		b.Write(one[:n])
		if err != nil {
			return b.String(), err
		}
	}
	return b.String(), nil
}

// loginByBrowser waits on this computer for the browser to come back with the answer.
func loginByBrowser(ctx context.Context, e *env, app string, ask url.Values, verifier string) (*tokens, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("%w. Try: ef login --no-browser", err)
	}
	back := fmt.Sprintf("http://%s/callback", ln.Addr())
	ask.Set("redirect_uri", back)
	type answer struct {
		t   *tokens
		err error
	}
	got := make(chan answer, 1)
	var came atomic.Bool
	srv := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/callback" || r.Host != ln.Addr().String() || q.Get("state") != ask.Get("state") || q.Get("iss") != app {
			http.NotFound(w, r) // not the answer to this login
			return
		}
		if came.Swap(true) {
			http.Error(w, "This answer came already.", http.StatusConflict)
			return
		}
		var a answer
		switch {
		case q.Get("error") == "access_denied":
			a.err = errors.New("you said no in the browser, so ef is not connected")
		case q.Get("error") != "":
			a.err = errors.New(or(q.Get("error_description"), q.Get("error")))
		default:
			a.t, a.err = exchange(ctx, app, q.Get("code"), back, verifier)
		}
		h := w.Header()
		h.Set("Content-Type", "text/html; charset=utf-8")
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:")
		h.Set("Cache-Control", "no-store")
		h.Set("Referrer-Policy", "no-referrer")
		title, text := "ef is connected", "You can close this tab and go back to the terminal."
		if a.err != nil {
			title, text = "ef is not connected", a.err.Error()
		}
		fmt.Fprintf(w, donePage, html.EscapeString(title), html.EscapeString(title), html.EscapeString(text))
		got <- a
	})}
	go func() { _ = srv.Serve(ln) }()
	defer func() {
		end, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(end) // the page gets out first
	}()
	addr := app + "/oauth/authorize?" + ask.Encode()
	if err := openBrowser(addr); err != nil {
		e.say("Open this address in your browser on this computer:\n\n%s\n", addr)
	} else {
		e.say("Your browser opens to sign you in. If it does not, open this address:\n\n%s\n", addr)
	}
	defer e.live.during("Waiting for your answer in the browser")()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case a := <-got:
		return a.t, a.err
	}
}

// donePage looks like the sign-in it follows; everything is in it, as nothing answers here a moment later.
const donePage = `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light dark"><title>%s</title>
<link rel="icon" href="data:,"><style>
:root{--bg:#fbfbfc;--tray:#f0f1f4;--panel:#fff;--text:#14171f;--muted:#535a68;--hair:rgba(20,25,40,.09)}
@media (prefers-color-scheme:dark){:root{--bg:#0c0d11;--tray:#15171c;--panel:#1e2027;--text:#eceef2;--muted:#a3a9b5;--hair:rgba(255,255,255,.08)}}
body{margin:0;min-height:100vh;display:grid;place-items:center;background:var(--bg);color:var(--text);font:15px/1.5 "Instrument Sans",system-ui,sans-serif}
main{box-sizing:border-box;width:min(410px,calc(100vw - 32px));padding:30px 28px;background:var(--panel) padding-box;border:5px solid var(--tray);border-radius:21px;box-shadow:inset 0 0 0 1px var(--hair),0 0 0 1px var(--hair),0 18px 44px -18px rgba(20,25,40,.18)}
.brand{display:flex;align-items:center;gap:10px;font-weight:600}svg{width:26px;height:26px;color:#2f6bff}
h1{margin:20px 0 6px;font-size:25px;font-weight:650;letter-spacing:-.03em;line-height:1.15}p{margin:0;color:var(--muted);overflow-wrap:anywhere}
</style></head><body><main><div class="brand"><svg viewBox="0 0 100 100" aria-hidden="true"><path fill="currentColor" fill-rule="evenodd" d="M22 34 L15 34 L6 6 L34 15 L34 22 L66 22 L66 15 L94 6 L85 34 L78 34 L78 66 L85 66 L94 94 L66 85 L66 78 L34 78 L34 85 L6 94 L15 66 L22 66 Z M31 31 L31 69 L69 69 L69 31 Z"/></svg>Edgefort</div><h1>%s</h1><p>%s</p></main></body></html>
`

// revoke disconnects a login in Edgefort; it is only tried.
func revoke(ctx context.Context, l *login) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	f := url.Values{"token": {l.Refresh}, "client_id": {clientID}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.App+"/oauth/revoke", strings.NewReader(f.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("User-Agent", userAgent())
	resp, err := appHTTP().Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %d", l.App, resp.StatusCode)
	}
	return nil
}

func logoutRun(e *env, _ []string, _ any) error {
	l, err := readLogin(e.profile)
	if err == nil && l == nil {
		e.say("You are not signed in%s.", inProfile(e.profile))
		return nil
	}
	if err != nil {
		return err
	}
	gone := revoke(e, l)
	_ = os.RemoveAll(cacheDir(l))
	if err := os.Remove(l.file); err != nil {
		return err
	}
	if gone != nil {
		return fmt.Errorf("signed out on this computer, but Edgefort could not be told (%w). Disconnect ef there under Settings, Connected apps", gone)
	}
	e.say("Signed out.")
	return nil
}

type account struct {
	Name, Email, Role, Organization, Plan string
	Suspended                             bool
	Access                                map[string]string
	NoDelete                              bool   `json:"no_delete"`
	AccessPage                            string `json:"access_page"`
	Usage                                 []struct{ Module, What, Used, Limit string }
}

var modules = []struct{ key, name string }{{"pages", "Pages"}, {"monitor", "Monitor"}, {"analytics", "Analytics"}, {"ai", "AI Gateway"}, {"mail", "Mail"}, {"team", "Organization"}}

func (a *account) may() string {
	var read, write, full []string
	for _, m := range modules {
		switch a.Access[m.key] {
		case "read":
			read = append(read, m.name)
		case "write":
			write = append(write, m.name)
		case "full":
			full = append(full, m.name)
		}
	}
	if len(full) == len(modules) {
		if a.NoDelete {
			return "do everything but delete"
		}
		return "do everything"
	}
	var out []string
	if len(full) > 0 {
		out = append(out, "do everything in "+list(full))
	}
	if len(write) > 0 {
		out = append(out, "read and change "+list(write))
	}
	if len(read) > 0 {
		out = append(out, "read "+list(read))
	}
	if len(out) == 0 {
		return "not do anything yet"
	}
	if a.NoDelete && len(full)+len(write) > 0 {
		out = append(out, "not delete anything")
	}
	return strings.Join(out, ", and ")
}

// openPages are the pages of the app by a short name. Some things are done only there: paying, passkeys, sessions, the
// email address, and deleting the account.
var openPages = []struct{ name, path, about string }{
	{"home", "/", "the overview"}, {"pages", "/pages/", "your sites"}, {"monitor", "/monitor/", "your monitors"}, {"analytics", "/analytics/", "your visitors"},
	{"ai", "/ai/", "the AI Gateway"}, {"mail", "/mail/", "mail"}, {"team", "/team", "the members"}, {"messages", "/messages/", "your messages with support"},
	{"plan", "/plan", "the plan, payment and invoices"}, {"settings", "/settings", "passkeys, sessions, your email address, connected apps, and deleting your account"}}

func openHelp() string {
	var b strings.Builder
	b.WriteString("\nPages:\n")
	for _, p := range openPages {
		fmt.Fprintf(&b, "  %-10s %s\n", p.name, p.about)
	}
	b.WriteString("\nOver SSH, ef prints the address instead.")
	return b.String()
}

func openRun(e *env, args []string, _ any) error {
	app, err := appAddress()
	if err != nil {
		return err
	}
	if l, err := readLogin(e.profile); err == nil && l != nil {
		app = l.App
	}
	name := "home"
	if len(args) > 0 {
		name = args[0]
	}
	for _, p := range openPages {
		if p.name != name {
			continue
		}
		if !noBrowser() && !e.json && openBrowser(app+p.path) == nil {
			e.say("Opening %s", app+p.path)
			return nil
		}
		e.print("%s", app+p.path)
		return nil
	}
	return usagef("there is no page %q; see ef open --help", name)
}

func list(s []string) string {
	if len(s) < 2 {
		return strings.Join(s, "")
	}
	return strings.Join(s[:len(s)-1], ", ") + " and " + s[len(s)-1]
}

func accountRun(e *env, _ []string, _ any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var a account
	raw, err := c.get(e, "/api/v1/account", nil, &a)
	if err != nil || e.answer(raw) {
		return err
	}
	e.print("%s, on the %s plan", a.Organization, a.Plan)
	e.print("Signed in as %s (%s)", a.Email, a.Role)
	if a.Suspended {
		e.print("The organization is suspended: its services are stopped.")
	}
	e.print("ef may %s.\nChange that here: %s\n", a.may(), a.AccessPage)
	t := &table{head: []string{"MODULE", "WHAT", "USED", "LIMIT"}}
	for _, u := range a.Usage {
		name := u.Module
		for _, m := range modules {
			if m.key == u.Module {
				name = m.name
			}
		}
		t.add(name, u.What, or(u.Used, "-"), u.Limit)
	}
	if len(t.rows) > 0 {
		e.table(t)
	}
	return nil
}
