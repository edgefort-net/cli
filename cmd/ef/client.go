package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// client talks to the Edgefort app: in the name of who ran "ef login", or with a site's deploy token.
type client struct {
	app    string
	token  string
	login  *login // nil with a deploy token
	http   *http.Client
	err    io.Writer
	live   *live
	warned bool
}

// stay follows no redirect: a token goes only where it was meant to.
func stay(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func appHTTP() *http.Client { return &http.Client{Timeout: 5 * time.Minute, CheckRedirect: stay} }

// appAddress is the Edgefort app to talk to.
func appAddress() (string, error) {
	app := strings.TrimSuffix(os.Getenv("EDGEFORT_API"), "/")
	if app == "" {
		return defaultApp, nil
	}
	if err := secureURL(app); err != nil {
		return "", usagef("EDGEFORT_API %s", err)
	}
	return app, nil
}

// client is the app as the person of this profile.
func (e *env) client() (*client, error) {
	l, err := readLogin(e.profile)
	if err != nil {
		return nil, err
	}
	if l == nil {
		return nil, fmt.Errorf("you are not signed in%s. Run: %s", inProfile(e.profile), loginCommand(e.profile))
	}
	if app, err := appAddress(); err != nil {
		return nil, err
	} else if os.Getenv("EDGEFORT_API") != "" && app != l.App {
		return nil, fmt.Errorf("this login is for %s, but EDGEFORT_API is %s", l.App, app)
	}
	return &client{app: l.App, token: l.Access, login: l, http: appHTTP(), err: e.err, live: e.live}, nil
}

// get reads from the app; the raw answer is for --json.
func (c *client) get(ctx context.Context, p string, q url.Values, out any) ([]byte, error) {
	if len(q) > 0 {
		p += "?" + q.Encode()
	}
	return c.call(ctx, http.MethodGet, p, nil, out)
}

// call sends one request and decodes the JSON answer. It tries again when the app is busy, except for a request that
// would do its work twice (once).
func (c *client) call(ctx context.Context, method, p string, in, out any, once ...bool) ([]byte, error) {
	defer c.live.wait(func() string { return "Asking Edgefort" }, false)()
	var body []byte
	if in != nil {
		body, _ = json.Marshal(in)
	}
	if c.login != nil && time.Until(c.login.Expires) < time.Minute {
		if err := c.refresh(ctx); err != nil {
			return nil, err
		}
	}
	tries, renewed := 4, false
	if len(once) > 0 && once[0] {
		tries = 1
	}
	if method != http.MethodGet && c.login != nil {
		_ = os.RemoveAll(cacheDir(c.login)) // names may change
	}
	var last error
	var after time.Duration
	for try := 0; try < tries; try++ {
		if try > 0 {
			pause := time.Duration(1<<try)*time.Second + time.Duration(rand.Int64N(int64(time.Second)))
			if err := wait(ctx, max(pause, after)); err != nil {
				return nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, method, c.app+p, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+c.token)
		req.Header.Set("User-Agent", userAgent())
		req.Header.Set("Accept", "application/json")
		if in != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, err := c.http.Do(req)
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
		if exp := resp.Header.Get("Edgefort-Token-Expires"); exp != "" && !c.warned {
			c.warned = true
			fmt.Fprintf(c.err, "ef: warning: this deploy token expires on %s; create a new one on the site's page\n", clean(exp[:min(10, len(exp))]))
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			if c.login == nil || renewed {
				return nil, apiErr(resp.StatusCode, raw)
			}
			// the token may have been renewed by another ef in the meantime, or ended early
			renewed = true
			if err := c.refresh(ctx); err != nil {
				return nil, err
			}
			try = -1
			continue
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			last = apiErr(resp.StatusCode, raw)
			after = 0
			if s, err := strconv.Atoi(resp.Header.Get("Retry-After")); err == nil && s > 0 {
				after = time.Duration(min(s, 60)) * time.Second
			}
			continue
		case http.StatusOK:
		default:
			return nil, apiErr(resp.StatusCode, raw)
		}
		if out != nil {
			if err := json.Unmarshal(raw, out); err != nil {
				return nil, fmt.Errorf("unexpected answer from %s: %w", c.app, err)
			}
		}
		return raw, nil
	}
	return nil, last
}

func userAgent() string {
	return "edgefort-cli/" + version + " (" + runtime.GOOS + "/" + runtime.GOARCH + ")"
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

func wait(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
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
