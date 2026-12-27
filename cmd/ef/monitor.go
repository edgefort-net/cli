package main

import (
	"flag"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

var monitorCommands = append([]command{
	{Name: "monitor list", Short: "list your monitors and what is up or down", Run: monitorList},
	{Name: "monitor show", Args: "<monitor>", Short: "show a monitor's checks and incidents", Min: 1, Max: 1, Run: monitorShow,
		Flags: optionsOf(showHelp), Help: showHelp},
	{Name: "monitor pause", Args: "<monitor>", Short: "stop its checks and alerts for now", Min: 1, Max: 1, Run: monitorSwitch("pause")},
	{Name: "monitor resume", Args: "<monitor>", Short: "start its checks again", Min: 1, Max: 1, Run: monitorSwitch("resume")},
	{Name: "monitor incidents", Args: "[monitor]", Short: "list incidents, the newest first", Max: 1, Run: monitorIncidents,
		Flags: func(fl *flag.FlagSet) any { return fl.Int("limit", 20, "") },
		Help: `
Options:
  --limit N   how many, 1 to 100; 20 when left out`},
}, monitorMore...)

const showHelp = `
Options:
  --hours N    how far to look back, 1 to 720; 24 when left out
  --settings   show its settings too`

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
		Settings      map[string]any
		Ping          string     `json:"ping_url"`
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
	o := opts.(*options)
	raw, err := c.get(e, monitorPath(args[0]), url.Values{"hours": {or(o.get("hours"), "24")}}, &m)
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
	t.add("Alerts", or(settingText(m.Settings["channels"]), "nobody"))
	t.add("Open", m.Page)
	e.table(t)
	if o.has("settings") {
		e.print("")
		e.settings(m.Settings, m.Ping)
	}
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
		t.head = []string{"BEGAN", "LASTED", "MONITOR", "INCIDENT", "WHY"}
	}
	for _, x := range in {
		long := "open"
		if x.Ended != nil && x.Started != nil {
			long = lasted(x.Ended.Sub(*x.Started))
		}
		if named {
			t.add(at(x.Started), long, x.Monitor, x.ID, x.Cause)
		} else {
			t.add(at(x.Started), long, x.Cause)
		}
	}
	e.table(t)
}

// settings are listed by the options that change them.
func (e *env) settings(in map[string]any, ping string) {
	names := map[string]string{"header_names": "header", "auth_user": "login", "url": "address", "host": "address"}
	for _, x := range strings.Fields(monitorSend) {
		o := readSend(x)
		names[o.field] = o.option
	}
	t := &table{}
	for _, k := range slices.Sorted(maps.Keys(in)) {
		name, v := or(names[k], strings.ReplaceAll(k, "_", "-")), settingText(in[k])
		switch {
		case k == "port" || k == "keyword_absent":
			continue
		case k == "host" && in["port"] != nil:
			v = net.JoinHostPort(v, settingText(in["port"]))
		case k == "keyword" && in["keyword_absent"] == true:
			name = "without"
		case k == "keyword":
			name = "contains"
		case strings.HasSuffix(k, "_seconds"):
			n, _ := in[k].(float64)
			v = every(int(n))
		}
		t.add("--"+name, or(v, "-"))
	}
	if ping != "" {
		t.add("Ping address", ping)
	}
	e.table(t)
}

func settingText(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case bool:
		return map[bool]string{true: "on", false: "off"}[v]
	case []any:
		var out []string
		for _, x := range v {
			out = append(out, settingText(x))
		}
		return strings.Join(out, ", ")
	}
	return fmt.Sprint(v)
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
