package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// typed runs a command line with a person at the terminal, who types in.
func typed(t *testing.T, in string, args ...string) (int, string, string) {
	t.Helper()
	var out, err bytes.Buffer
	code := (&env{Context: t.Context(), out: &out, err: &err, in: strings.NewReader(in), asks: true}).main(args)
	return code, out.String(), err.String()
}

// TestQuestions: nothing is lost before the name is typed, and a script has to say --yes.
func TestQuestions(t *testing.T) {
	a := signedIn(t)
	done := map[string]any{"message": "It is done."}
	a.answers["DELETE /api/v1/pages/sites/shop"] = done
	a.answers["POST /api/v1/team/leave"] = done
	a.answers["DELETE /api/v1/pages/sites/shop/domains/a.example"] = done
	for _, x := range []struct {
		person bool
		in     string
		args   string
		code   int
		done   bool
		says   string
	}{
		{true, "shop\n", "pages delete shop", 0, true, "Type shop to go on: "},
		{true, " Shop \r\n", "pages delete shop", 0, true, "It is done."},
		{true, "shp\n", "pages delete shop", 1, false, "that is not the name, so nothing was changed"},
		{true, "\n", "pages delete shop", 1, false, "nothing was changed"},
		{true, "", "pages delete shop", 1, false, "nothing was changed"},
		{true, "y\n", "pages delete shop", 1, false, "nothing was changed"},
		{false, "shop\n", "pages delete shop", 1, false, "add --yes"},
		{false, "", "pages delete shop --yes", 0, true, "It is done."},
		{false, "", "pages delete --yes shop", 0, true, "It is done."},
		{false, "", "pages remove shop --yes", 0, true, "It is done."},
		{true, "", "pages delete shop --yes=false", 1, false, "nothing was changed"},
		{true, "y\n", "pages domain remove shop a.example", 0, true, "a.example stops showing shop. Remove it? [y/N] "},
		{true, "YES\n", "team leave", 0, true, "Leave? [y/N] "},
		{true, "n\n", "team leave", 1, false, "nothing was changed"},
		{true, "\n", "team leave", 1, false, "nothing was changed"},
		{false, "y\n", "team leave", 1, false, "add --yes"},
	} {
		a.asked = nil
		run := ef
		if x.person {
			run = typed
		}
		code, _, says := run(t, x.in, strings.Fields(x.args)...)
		if gone := slices.ContainsFunc(a.asked, func(s string) bool { return strings.HasPrefix(s, "DELETE ") || strings.HasPrefix(s, "POST ") }); code != x.code || gone != x.done || !strings.Contains(says, x.says) {
			t.Errorf("ef %s, typed %q: %d, asked %v\n%s", x.args, x.in, code, a.asked, says)
		}
	}
}

// TestEveryLossAsks: a command that deletes, or takes something from someone, asks first.
func TestEveryLossAsks(t *testing.T) {
	quiet := map[string]bool{ // they can be taken back, or ask on their own
		"pages password": true, "logout": true, "uninstall": true, "team invite revoke": true, "ai route clear-shares": true,
	}
	for _, g := range groups() {
		for _, c := range g.Commands {
			name := c.Name
			last := name[strings.LastIndexByte(name, ' ')+1:]
			if !slices.Contains([]string{"delete", "remove", "revoke", "erase", "leave", "owner", "stop-old"}, last) || quiet[name] {
				continue
			}
			if !strings.Contains(c.Help, "--yes") {
				t.Errorf("ef %s does not ask first", name)
			}
		}
	}
}

// TestRequests: the words of a line become the request, with only what the person named.
func TestRequests(t *testing.T) {
	a := signedIn(t)
	done := map[string]any{"message": "It is done."}
	for _, k := range []string{"POST /api/v1/pages/sites/shop/password", "POST /api/v1/pages/sites/shop/name", "PATCH /api/v1/monitors/Shop", "PATCH /api/v1/ai/keys/Website",
		"POST /api/v1/pages/sites/shop/domains", "POST /api/v1/team/invites", "POST /api/v1/ai/cap"} {
		a.answers[k] = done
	}
	a.answers["GET /api/v1/monitors/Shop"] = map[string]any{"id": "m1", "name": "Shop", "kind": "http", "settings": map[string]any{"kind": "http"}}
	for _, x := range []struct {
		in, asked string
		args      []string
	}{
		{"open sesame\n", `{"password":"open sesame"}`, []string{"pages", "password", "shop"}},
		{"", `{"name":"store"}`, []string{"pages", "rename", "https://shop/", "store"}},
		{"", `PATCH /api/v1/monitors/Shop {"every_seconds":60}`, []string{"monitor", "edit", "Shop", "--every", "1m"}},
		{"", `{"channels":["a","b"]}`, []string{"monitor", "edit", "Shop", "--alert", "a", "--alert=b"}},
	} {
		a.asked = nil
		code, _, says := ef(t, x.in, x.args...)
		if code != 0 || !strings.Contains(strings.Join(a.asked, "\n"), x.asked) {
			t.Errorf("ef %s: %d, asked %v\n%s", strings.Join(x.args, " "), code, a.asked, says)
		}
		if strings.Contains(says, "sesame") {
			t.Errorf("the password shows: %s", says)
		}
	}
	for _, x := range []string{"pages password shop", "ai provider add openai Main"} { // an empty pipe is no secret
		a.asked = nil
		if code, _, says := ef(t, "", strings.Fields(x)...); code != 2 || len(a.asked) != 0 {
			t.Errorf("ef %s with nothing in the pipe: %d, asked %v\n%s", x, code, a.asked, says)
		}
	}
	for _, x := range []string{"monitor edit Shop --timeout soon", "monitor add https://a.example --redirects many", "pages ends shop someday", "pages password shop --password x"} {
		a.asked = nil
		if code, _, says := ef(t, "", strings.Fields(x)...); code != 2 || len(a.asked) != 0 {
			t.Errorf("ef %s should be a wrong usage: %d, asked %v\n%s", x, code, a.asked, says)
		}
	}
}

// TestOnce: a change whose answer is lost is not sent a second time, since it may have been done.
func TestOnce(t *testing.T) {
	a := signedIn(t)
	n := 0
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n++
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer s.Close()
	t.Setenv("EDGEFORT_API", s.URL)
	file, _ := loginFile("")
	if err := (&login{App: s.URL, Access: a.access, Refresh: a.refresh, Expires: time.Now().Add(time.Hour), file: file}).save(); err != nil {
		t.Fatal(err)
	}
	for _, x := range []string{"pages delete shop --yes", "team invite anna@example.com", "monitor delete Shop --yes"} {
		n = 0
		if code, _, says := ef(t, "", strings.Fields(x)...); code != 1 || n > 1 {
			t.Errorf("ef %s: %d, sent %d times\n%s", x, code, n, says)
		}
	}
}
