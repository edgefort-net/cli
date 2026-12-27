package main

import (
	"flag"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

var monitorCommands = []command{
	{Name: "monitor list", Short: "list your monitors and what is up or down", Run: monitorList},
	{Name: "monitor show", Args: "<monitor>", Short: "show a monitor's checks and incidents", Min: 1, Max: 1, Run: monitorShow,
		Flags: func(fl *flag.FlagSet) any { return fl.Int("hours", 24, "") },
		Help: `
Options:
  --hours N   how far to look back, 1 to 720; 24 when left out`},
	{Name: "monitor add", Args: "<what to check>", Short: "add a monitor", Min: 1, Max: 1, Run: monitorAdd,
		Flags: func(fl *flag.FlagSet) any {
			o := &monitorOptions{}
			fl.StringVar(&o.kind, "kind", "http", "")
			fl.StringVar(&o.name, "name", "", "")
			fl.StringVar(&o.every, "every", "", "")
			fl.StringVar(&o.grace, "grace", "", "")
			fl.StringVar(&o.method, "method", "", "")
			fl.StringVar(&o.status, "status", "", "")
			fl.StringVar(&o.contains, "contains", "", "")
			fl.StringVar(&o.without, "without", "", "")
			fl.StringVar(&o.record, "record", "", "")
			fl.StringVar(&o.expect, "expect", "", "")
			return o
		},
		Help: `
Alerts go by email to the team; other alert channels are set in Edgefort.

Kinds:
  --kind http        a website or an API (when left out)
  --kind redirect    that every form of a site's address leads to the main one
  --kind tcp         a port, as host:port
  --kind dns         a DNS record of a host
  --kind heartbeat   a scheduled job, by its name: the job calls an address when it is done

Options:
  --name NAME        what it is called; the checked host when left out
  --every TIME       how often: 1m, 5m, 1h; for a heartbeat how often the job runs, up to 7d
  --method METHOD    http: the request's method; GET when left out
  --status CODES     http: the accepted status codes, such as 200-299 or 200,301
  --contains TEXT    http: a text the page must have
  --without TEXT     http: a text the page must not have
  --record TYPE      dns: A, AAAA, CNAME, MX, NS or TXT; A when left out
  --expect VALUE     dns: the value the record must have
  --grace TIME       heartbeat: how late the job may be; 5m when left out

Examples:
  ef monitor add https://example.com
  ef monitor add https://example.com/health --every 1m --contains ok
  ef monitor add db.example.com:5432 --kind tcp
  ef monitor add "Nightly backup" --kind heartbeat --every 1d --grace 1h`},
	{Name: "monitor pause", Args: "<monitor>", Short: "stop its checks and alerts for now", Min: 1, Max: 1, Run: monitorSwitch("pause")},
	{Name: "monitor resume", Args: "<monitor>", Short: "start its checks again", Min: 1, Max: 1, Run: monitorSwitch("resume")},
	{Name: "monitor incidents", Args: "[monitor]", Short: "list incidents, the newest first", Max: 1, Run: monitorIncidents,
		Flags: func(fl *flag.FlagSet) any { return fl.Int("limit", 20, "") },
		Help: `
Options:
  --limit N   how many, 1 to 100; 20 when left out`},
}

type monitorOptions struct {
	kind, name, every, grace, method, status, contains, without, record, expect string
}

type monitor struct {
	ID, Name, Kind, Target, State, Why, Warning, Page string
	Every                                             int `json:"every_seconds"`
	Since                                             *time.Time
}

type incident struct {
	ID, Monitor, Cause, Page string
	Started, Ended           *time.Time
}

func monitorPath(name string) string { return "/api/v1/monitors/" + url.PathEscape(name) }

func monitorList(e *env, _ []string, _ any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var in struct{ Monitors []monitor }
	raw, err := c.get(e, "/api/v1/monitors", nil, &in)
	if err != nil || e.answer(raw) {
		return err
	}
	if len(in.Monitors) == 0 {
		e.say("No monitors yet. Add the first one: ef monitor add https://example.com")
		return nil
	}
	t := &table{head: []string{"NAME", "STATE", "SINCE", "EVERY", "KIND", "CHECKS"}}
	for _, m := range in.Monitors {
		t.add(m.Name, m.State, at(m.Since), every(m.Every), m.Kind, or(m.Target, "-"))
	}
	e.table(t)
	for _, m := range in.Monitors {
		if m.State == "down" || m.Warning != "" {
			e.say("\n%s: %s", m.Name, or(m.Warning, m.Why))
		}
	}
	return nil
}

func monitorShow(e *env, args []string, opts any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var m struct {
		monitor
		Hours, Checks int
		Failed        int        `json:"checks_failed"`
		AvgMs         int        `json:"average_ms"`
		MaxMs         int        `json:"slowest_ms"`
		CertEnds      *time.Time `json:"certificate_ends"`
		DomainEnds    *time.Time `json:"domain_ends"`
		Locations     []struct {
			City       string
			Checks, OK int
			AvgMs      int `json:"average_ms"`
		}
		Incidents []incident
	}
	raw, err := c.get(e, monitorPath(args[0]), url.Values{"hours": {strconv.Itoa(*opts.(*int))}}, &m)
	if err != nil || e.answer(raw) {
		return err
	}
	t := &table{}
	t.add("Monitor", m.Name)
	if m.Target != "" {
		t.add("Checks", m.Target)
	}
	t.add("State", m.State)
	if m.Since != nil {
		t.add("Since", at(m.Since))
	}
	if m.Why != "" {
		t.add("Why", m.Why)
	}
	if m.Warning != "" {
		t.add("Warning", m.Warning)
	}
	t.add("Every", every(m.Every))
	if m.CertEnds != nil {
		t.add("Certificate", "until "+at(m.CertEnds))
	}
	if m.DomainEnds != nil {
		t.add("Domain", "until "+at(m.DomainEnds))
	}
	t.add("Open", m.Page)
	e.table(t)
	e.print("\nThe last %d %s: %s %s, %s failed", m.Hours, plural(m.Hours, "hour", "hours"), number(int64(m.Checks)), plural(m.Checks, "check", "checks"), number(int64(m.Failed)))
	if m.AvgMs > 0 {
		e.print("Response time: %s ms on average, %s ms the slowest", number(int64(m.AvgMs)), number(int64(m.MaxMs)))
	}
	if len(m.Locations) > 0 {
		e.print("")
		l := &table{head: []string{"FROM", "CHECKS", "OK", "AVERAGE"}}
		for _, x := range m.Locations {
			l.add(x.City, number(int64(x.Checks)), number(int64(x.OK)), number(int64(x.AvgMs))+" ms")
		}
		e.table(l)
	}
	if len(m.Incidents) > 0 {
		e.print("")
		e.incidents(m.Incidents, false)
	}
	return nil
}

func (e *env) incidents(in []incident, named bool) {
	t := &table{head: []string{"BEGAN", "LASTED", "WHY"}}
	if named {
		t.head = []string{"BEGAN", "LASTED", "MONITOR", "WHY"}
	}
	for _, x := range in {
		long := "open"
		if x.Ended != nil && x.Started != nil {
			long = lasted(x.Ended.Sub(*x.Started))
		}
		if named {
			t.add(at(x.Started), long, x.Monitor, x.Cause)
		} else {
			t.add(at(x.Started), long, x.Cause)
		}
	}
	e.table(t)
}

func monitorAdd(e *env, args []string, opts any) error {
	o, what := opts.(*monitorOptions), args[0]
	in := map[string]any{"kind": o.kind}
	set := func(name, v string) {
		if v != "" {
			in[name] = v
		}
	}
	set("name", o.name)
	switch o.kind {
	case "http", "redirect":
		in["url"] = what
	case "tcp":
		host, port, err := net.SplitHostPort(what)
		n, bad := strconv.Atoi(port)
		if err != nil || bad != nil {
			return usagef("write the port too, as host:port, for example db.example.com:5432")
		}
		in["host"], in["port"] = host, n
	case "dns":
		in["host"] = what
	case "heartbeat":
		if o.name == "" {
			in["name"] = what
		}
	default:
		return usagef("--kind is http, redirect, tcp, dns or heartbeat, not %q", o.kind)
	}
	only := []struct{ kind, option, value string }{{"http", "method", o.method}, {"http", "status", o.status}, {"http", "contains", o.contains}, {"http", "without", o.without},
		{"dns", "record", o.record}, {"dns", "expect", o.expect}, {"heartbeat", "grace", o.grace}}
	for _, x := range only {
		if x.value != "" && x.kind != o.kind {
			return usagef("--%s is for --kind %s", x.option, x.kind)
		}
	}
	if o.contains != "" && o.without != "" {
		return usagef("a monitor looks for one text: use --contains or --without")
	}
	set("method", o.method)
	set("status", o.status)
	set("keyword", o.contains)
	if o.without != "" {
		in["keyword"], in["keyword_absent"] = o.without, true
	}
	set("record", o.record)
	set("expect", o.expect)
	for _, x := range []struct{ name, value string }{{"every_seconds", o.every}, {"grace_seconds", o.grace}} {
		if x.value != "" {
			n, err := seconds(x.value)
			if err != nil {
				return err
			}
			in[x.name] = n
		}
	}
	c, err := e.client()
	if err != nil {
		return err
	}
	var m struct {
		monitor
		Ping string `json:"ping_url"`
	}
	raw, err := c.call(e, http.MethodPost, "/api/v1/monitors", in, &m, true)
	if err != nil || e.answer(raw) {
		return err
	}
	e.say("Added %s, every %s. Alerts go by email to the team.", m.Name, every(m.Every))
	if m.Ping != "" {
		e.say("It counts from the first ping. The job calls this address when it is done; keep it private:")
		e.print("%s", m.Ping)
		return nil
	}
	e.say("The first check runs within a minute.")
	e.print("%s", m.Page)
	return nil
}

func monitorSwitch(action string) func(*env, []string, any) error {
	return func(e *env, args []string, _ any) error {
		c, err := e.client()
		if err != nil {
			return err
		}
		var m struct {
			Name            string
			Paused, Changed bool
		}
		raw, err := c.call(e, http.MethodPost, monitorPath(args[0])+"/"+action, map[string]any{}, &m)
		if err != nil || e.answer(raw) {
			return err
		}
		switch {
		case !m.Changed && m.Paused:
			e.say("%s is paused already.", m.Name)
		case !m.Changed:
			e.say("%s is not paused.", m.Name)
		case m.Paused:
			e.say("%s is paused: no checks and no alerts until you resume it.", m.Name)
		default:
			e.say("%s is checked again from the next minute.", m.Name)
		}
		return nil
	}
}

func monitorIncidents(e *env, args []string, opts any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	q := url.Values{"limit": {strconv.Itoa(*opts.(*int))}}
	if len(args) > 0 {
		q.Set("monitor", args[0])
	}
	var in struct{ Incidents []incident }
	raw, err := c.get(e, "/api/v1/incidents", q, &in)
	if err != nil || e.answer(raw) {
		return err
	}
	if len(in.Incidents) == 0 {
		e.say("No incidents.")
		return nil
	}
	e.incidents(in.Incidents, true)
	return nil
}
