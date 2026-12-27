package main

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Adding and changing monitors, and what belongs to them: alert channels, status pages, maintenance and incidents.

const monitorHelp = `
Options:
  --name NAME            what it is called; the checked host when left out
  --every TIME           how often: 1m, 5m, 1h; for a heartbeat how often the job runs, up to 7d
  --alert CHANNEL...     who hears about it: everyone (email to every member), an alert channel, or none;
                         give it again for more; everyone when left out
  --timeout TIME         how long an answer may take, such as 10s
  --cert-days N          a warning this many days before the certificate ends; 0 for none
  --domain-days N        the same for the domain's registration

For a website or an API
  --method METHOD        the request's method; GET when left out
  --status CODES         the accepted status codes, such as 200-299 or 200,301
  --contains TEXT        a text the page must have
  --without TEXT         a text the page must not have
  --json-path PATH       a value the JSON answer must have, such as status.ok
  --json-value VALUE     what that value must be
  --redirects N          how many redirects to follow; 0 for none
  --final-url URL        where the redirects must end
  --header LINE...       a header, as "Name: value"; "Name: -" asks for the value
  --login USER           a user name for basic authentication; ef asks for the password
  --body TEXT            what the request sends
  --body-type json|form|xml|text   the type of the body
  --invert               up when the check fails, down when it succeeds
  --no-cache             ask for a fresh page at every check
  --insecure             accept a certificate that is wrong

For the other kinds
  --allow-temporary      redirect: 302 and 307 are fine too
  --skip-www             redirect: do not check the address with or without www
  --record TYPE          dns: A, AAAA, CNAME, MX, NS or TXT; A when left out
  --expect VALUE         dns: the value the record must have
  --grace TIME           heartbeat: how late the job may be; 5m when left out`

const monitorSend = "name every=every_seconds:time alert=channels:list timeout=timeout_seconds:time cert-days=cert_days:number domain-days=domain_days:number method status " +
	"json-path=json_path json-value=json_value redirects=max_redirects:number final-url=final_url body body-type=body_type invert:yes no-cache=cache_bust:yes insecure:yes " +
	"allow-temporary=allow_temporary:yes skip-www=skip_www:yes record expect grace=grace_seconds:time try:yes"

// onlyFor are the options that belong to some kinds.
var onlyFor = map[string][]string{
	"http":      {"method", "status", "contains", "without", "json-path", "json-value", "final-url", "header", "login", "body", "body-type", "invert", "no-cache", "insecure"},
	"redirect":  {"allow-temporary", "skip-www"},
	"dns":       {"record", "expect"},
	"heartbeat": {"grace"},
}

var monitorMore = []command{
	change{Path: "/api/v1/monitors", Send: monitorSend, Fill: monitorNew, With: monitorSecrets, Fails: true, Show: monitorAdded}.command("monitor add", "<what to check>", "add a monitor", `
Kinds:
  --kind http        a website or an API (when left out)
  --kind redirect    that every form of a site's address leads to the main one
  --kind tcp         a port, as host:port
  --kind dns         a DNS record of a host
  --kind heartbeat   a scheduled job, by its name: the job calls an address when it is done
`+monitorHelp+`

  --try                  check it once now and add nothing; the exit code is 1 when it fails

Examples:
  ef monitor add https://example.com
  ef monitor add https://example.com/health --every 1m --contains ok --alert "#ops"
  ef monitor add db.example.com:5432 --kind tcp
  ef monitor add "Nightly backup" --kind heartbeat --every 1d --grace 1h`),
	change{Method: "PATCH", Path: "/api/v1/monitors/{monitor}", Send: monitorSend, Fill: something, With: monitorEdit, Fails: true, Show: monitorAdded}.command("monitor edit", "<monitor>", "change a monitor's settings", `
What you leave out stays as it is. "ef monitor show NAME --settings" shows the settings. A switch goes off
with =false, such as --insecure=false; a text goes away with an empty one, such as --contains "".
`+monitorHelp+`

  --address WHAT         what to check instead: an address, host:port, or a host
  --try                  check once with these settings and save nothing; the exit code is 1 when it fails`),
	change{Path: "/api/v1/monitors/{monitor}/check", Fails: true, Again: true}.command("monitor check", "<monitor>", "check now instead of waiting for the next time", `
The exit code is 1 when the check fails.`),
	change{Path: "/api/v1/monitors/{monitor}/keep"}.command("monitor keep", "<monitor>", "choose a monitor to stay checked when the plan has room for fewer", ""),
	change{Method: "DELETE", Path: "/api/v1/monitors/{monitor}", Loses: "This deletes the monitor {monitor} with its history and incidents. Nothing brings it back."}.
		command("monitor delete", "<monitor>", "delete a monitor for good", ""),

	{Name: "monitor incident show", Args: "<incident>", Short: "show one incident and its updates", Min: 1, Max: 1, Run: read(from("/api/v1/incidents/{}"), incidentShow)},
	change{Path: "/api/v1/incidents/{incident}/updates", Send: "status text", With: incidentUpdate}.command("monitor incident update", "<incident>", "post an update on an incident, for your status pages", `
Options:
  --status investigating|identified|monitoring|resolved   where you are with it; investigating when left out
  --text TEXT   what visitors read; without it, ef takes it from a pipe or asks for it`),

	{Name: "monitor channel list", Short: "list where alerts can go", Run: read(from("/api/v1/monitor/channels"), channelList)},
	change{Path: "/api/v1/monitor/channels", Send: "member=members:list chat user=user_key quiet:yes", Fill: channelNew, With: channelSecrets}.command("monitor channel add", "<kind> <name>", "add an alert channel", `
The kinds are email, slack, discord, teams, googlechat, webhook, telegram and pushover.

ef asks for the address, token or key the kind needs, so that they do not stay in your shell's history. In a
script, send them through a pipe, one on a line.

Options:
  --member MEMBER...   email: who gets it; give it again for more
  --signed             webhook: sign the calls; ef asks for the signing secret too
  --chat ID            telegram: the chat's number, or @channelname
  --user KEY           pushover: your user key
  --quiet              pushover: the notification makes no sound

Examples:
  ef monitor channel add slack "#ops"
  ef monitor channel add email "On call" --member anna@example.com`),
	change{Path: "/api/v1/monitor/channels/{channel}/test"}.command("monitor channel test", "<channel>", "send a test alert", ""),
	change{Method: "DELETE", Path: "/api/v1/monitor/channels/{channel}", Asks: "Monitors stop alerting {channel}. Delete it?"}.command("monitor channel delete", "<channel>", "delete an alert channel", ""),

	{Name: "monitor status list", Short: "list your status pages", Run: read(from("/api/v1/monitor/status-pages"), statusList)},
	{Name: "monitor status create", Args: "<title>", Short: "make a status page", Min: 1, Max: 1, Run: statusCreate, Flags: optionsOf(statusHelp), Help: statusHelp},
	change{Method: "PATCH", Path: "/api/v1/monitor/status-pages/{status-page}", Send: "title name intro monitor=monitors:list", Show: statusShow}.command("monitor status edit", "<status-page>", "change a status page", `
What you leave out stays as it is.

Options:
  --title TITLE         what stands on it
  --name NAME           the first part of its address
  --intro TEXT          a text under the title
  --monitor MONITOR...  the monitors it shows, in this order, in place of those there now`),
	change{Path: "/api/v1/monitor/status-pages/{status-page}/keep"}.command("monitor status keep", "<status-page>", "choose a status page to stay live when the plan has room for fewer", ""),
	change{Method: "DELETE", Path: "/api/v1/monitor/status-pages/{status-page}", Loses: "This deletes the status page {status-page}; its address stops working."}.
		command("monitor status delete", "<status-page>", "delete a status page for good", ""),

	{Name: "monitor maintenance list", Short: "list planned maintenance", Run: read(from("/api/v1/monitor/maintenance"), windowList)},
	change{Path: "/api/v1/monitor/maintenance", Send: "monitor=monitors:list zone at", Fill: windowNew}.command("monitor maintenance add", "<name>", "plan maintenance: no alerts, and status pages say so", `
Once:
  --from WHEN           when it begins: "2027-01-31 22:00", or from now, such as 2h
  --to WHEN             when it ends

Every week:
  --every DAYS          the days, such as sun or mon,thu
  --at TIME             when it begins, such as 02:00
  --for TIME            how long it lasts, such as 30m or 2h

Options:
  --monitor MONITOR...  only these monitors; every monitor when left out
  --zone ZONE           the time zone, such as Europe/Paris; this computer's when left out

Example:
  ef monitor maintenance add "Backups" --every sun --at 02:00 --for 1h --monitor "My shop"`),
	change{Method: "DELETE", Path: "/api/v1/monitor/maintenance/{window}", Asks: "Delete the maintenance {window}?"}.command("monitor maintenance delete", "<window>", "delete planned maintenance", ""),
}

const statusHelp = `
Options:
  --name NAME           the first part of its address, made from the title when left out; on the Free plan
                        it is a random one
  --intro TEXT          a text under the title
  --monitor MONITOR...  a monitor it shows; give it again for more; every monitor when left out

Example:
  ef monitor status create "My shop status" --monitor "My shop" --monitor "Checkout"`

// target puts what a monitor checks into the fields of its kind.
func target(in map[string]any, kind, what string) error {
	switch kind {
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
		if in["name"] == nil {
			in["name"] = what
		}
	default:
		return usagef("--kind is http, redirect, tcp, dns or heartbeat, not %q", kind)
	}
	return nil
}

// monitorOptions checks the options against the kind.
func monitorOptions(kind string, o *options, in map[string]any) error {
	for k, names := range onlyFor {
		for _, n := range names {
			if _, given := o.given[n]; given && k != kind {
				return usagef("--%s is for --kind %s", n, k)
			}
		}
	}
	if o.get("contains") != "" && o.get("without") != "" {
		return usagef("a monitor looks for one text: use --contains or --without")
	}
	for _, n := range []string{"contains", "without"} {
		if o.has(n) && in["keyword"] != o.get("contains") {
			in["keyword"], in["keyword_absent"] = o.get(n), n == "without" && o.get(n) != ""
		}
	}
	return nil
}

// monitorSecrets fills in the options with a question behind them.
func monitorSecrets(e *env, _ *client, _ []string, o *options, in map[string]any) error {
	if o.has("header") {
		var lines []string
		for _, l := range o.given["header"] {
			name, v, ok := strings.Cut(l, ":")
			if !ok && l != "" {
				return usagef(`write a header as "Name: value", or "Name: -" to type the value`)
			}
			if strings.TrimSpace(v) == "-" {
				s, err := e.secret(name + ": ")
				if err != nil {
					return err
				}
				l = name + ": " + s
			}
			lines = append(lines, l)
		}
		in["headers"] = lines
	}
	if o.has("login") {
		p, err := e.secret("Password of " + o.get("login") + ": ")
		if err != nil {
			return err
		}
		in["auth_user"], in["auth_pass"] = o.get("login"), p
	}
	return nil
}

func monitorNew(args []string, o *options, in map[string]any) error {
	kind := or(o.get("kind"), "http")
	in["kind"] = kind
	if err := target(in, kind, args[0]); err != nil {
		return err
	}
	return monitorOptions(kind, o, in)
}

func monitorEdit(e *env, c *client, args []string, o *options, in map[string]any) error {
	var m monitor
	if _, err := c.get(e, monitorPath(args[0]), nil, &m); err != nil {
		return err
	}
	if o.has("address") {
		if err := target(in, m.Kind, o.get("address")); err != nil {
			return err
		}
	}
	if err := monitorOptions(m.Kind, o, in); err != nil {
		return err
	}
	return monitorSecrets(e, c, args, o, in)
}

var monitorAdded = answerOf(func(e *env, in *struct {
	monitor
	Ping   string   `json:"ping_url"`
	Edited *monitor `json:"monitor"`
	Tried  *struct {
		OK          bool
		Ms, Code    int
		Error, City string
	}
}) error {
	switch x := in.Tried; {
	case x == nil:
	case x.OK:
		e.print("It works: answered in %s ms, from %s. Nothing is saved.", number(int64(x.Ms)), x.City)
		return nil
	default:
		e.print("It fails, from %s: %s. Nothing is saved.", x.City, strings.TrimSuffix(or(x.Error, "status "+strconv.Itoa(x.Code)), "."))
		return errSaid
	}
	if in.Edited != nil {
		return nil
	}
	e.say("Added %s, every %s.", in.Name, every(in.Every))
	if in.Ping != "" {
		e.say("It counts from the first ping. The job calls this address when it is done; keep it private:")
		e.print("%s", in.Ping)
		return nil
	}
	e.say("The first check runs within a minute.")
	e.print("%s", in.Page)
	return nil
})

// ---- incidents ----

type incidentFull struct {
	incident
	Locations string
	Updates   []struct {
		At               *time.Time
		Status, Text, By string
	}
}

func incidentShow(e *env, in *incidentFull, _ []string) error {
	t := &table{}
	t.add("Monitor", in.Monitor)
	t.add("Began", at(in.Started))
	if in.Ended != nil && in.Started != nil {
		t.add("Ended", at(in.Ended)+", after "+lasted(in.Ended.Sub(*in.Started)))
	} else {
		t.add("Ended", "still open")
	}
	t.add("Why", in.Cause)
	if in.Locations != "" {
		t.add("Seen from", in.Locations)
	}
	t.add("Open", in.Page)
	e.table(t)
	for _, u := range in.Updates {
		e.print("\n%s, %s, by %s\n%s", at(u.At), u.Status, u.By, u.Text)
	}
	return nil
}

func incidentUpdate(e *env, _ *client, _ []string, o *options, in map[string]any) error {
	in["status"] = or(o.get("status"), "investigating")
	text, err := e.text(o, "text")
	in["text"] = text
	return err
}

// ---- alert channels ----

type channels struct {
	Channels []struct {
		ID, Name, Kind, To string
		Held               bool
		Sent               *time.Time `json:"last_sent"`
		Error              string     `json:"last_error"`
	}
}

func channelList(e *env, in *channels, _ []string) error {
	t := &table{head: []string{"NAME", "KIND", "TO", "LAST ALERT", ""}}
	for _, c := range in.Channels {
		note := c.Error
		if r := []rune(note); len(r) > 100 { // it can end in the page the address answered with
			note = string(r[:100]) + "..."
		}
		if c.Held {
			note = "held: the plan has room for fewer"
		}
		t.add(c.Name, c.Kind, c.To, at(c.Sent), note)
	}
	e.table(t)
	return nil
}

// channelAsks are the questions for each kind of channel: the field and what it is called.
var channelAsks = map[string][2]string{"email": {}, "telegram": {"token", "The bot's token from @BotFather"}, "pushover": {"token", "The token of your Pushover application"},
	"slack": hookAsk, "discord": hookAsk, "teams": hookAsk, "googlechat": hookAsk, "webhook": hookAsk}

var hookAsk = [2]string{"url", "The webhook's address"}

func channelNew(args []string, o *options, in map[string]any) error {
	in["kind"], in["name"] = args[0], args[1]
	_, ok := channelAsks[args[0]]
	switch {
	case !ok:
		return usagef("there is no kind of channel %q; see ef monitor channel add --help", args[0])
	case args[0] == "email" && !o.has("member"):
		return usagef("say who gets the email, with --member; everyone gets one already without a channel")
	case args[0] == "telegram" && !o.has("chat"):
		return usagef("say which chat, with --chat")
	case args[0] == "pushover" && !o.has("user"):
		return usagef("say whose Pushover it is, with --user and your user key")
	}
	return nil
}

func channelSecrets(e *env, _ *client, args []string, o *options, in map[string]any) error {
	asks := [][2]string{channelAsks[args[0]]}
	if o.has("signed") {
		asks = append(asks, [2]string{"secret", "The signing secret"})
	}
	for _, x := range asks {
		if x[0] == "" {
			continue
		}
		v, err := e.secret(x[1] + ": ")
		if err != nil {
			return err
		}
		in[x[0]] = v
	}
	return nil
}

// ---- status pages ----

type statusPage struct {
	ID, Title, URL, Name, Intro, State, Page string
	Monitors                                 []string
}

func statusList(e *env, in *struct {
	Pages []statusPage `json:"status_pages"`
}, _ []string) error {
	if len(in.Pages) == 0 {
		e.say("No status page yet. Make the first one: ef monitor status create TITLE --monitor NAME")
		return nil
	}
	t := &table{head: []string{"TITLE", "STATE", "ADDRESS", "MONITORS"}}
	for _, p := range in.Pages {
		t.add(p.Title, p.State, p.URL, or(strings.Join(p.Monitors, ", "), "-"))
	}
	e.table(t)
	return nil
}

var statusShow = answerOf(func(e *env, in *struct {
	Page statusPage `json:"status_page"`
}) error {
	e.print("%s", in.Page.URL)
	return nil
})

// statusCreate makes the page, then puts the monitors on it, as the web page does in two steps.
func statusCreate(e *env, args []string, opts any) error {
	o := opts.(*options)
	c, err := e.client()
	if err != nil {
		return err
	}
	var made struct {
		Message string
		Page    statusPage `json:"status_page"`
	}
	raw, err := c.call(e, http.MethodPost, "/api/v1/monitor/status-pages", map[string]any{"title": args[0], "name": or(o.get("name"), slug(args[0]))}, &made, true)
	if err != nil {
		return err
	}
	in := map[string]any{}
	if o.has("intro") {
		in["intro"] = o.get("intro")
	}
	if o.has("monitor") {
		in["monitors"] = o.given["monitor"]
	}
	if len(in) > 0 {
		if raw, err = c.call(e, http.MethodPatch, "/api/v1/monitor/status-pages/"+url.PathEscape(made.Page.ID), in, &made); err != nil {
			e.say("The page is made, at %s", made.Page.URL)
			return err
		}
	}
	if e.answer(raw) {
		return nil
	}
	e.say("The status page is live. It shows %s.", or(strings.Join(made.Page.Monitors, ", "), "no monitor yet"))
	e.print("%s", made.Page.URL)
	return nil
}

var notInName = regexp.MustCompile(`[^a-z0-9]+`)

// slug makes the first part of an address from a title.
func slug(s string) string {
	s = strings.Trim(notInName.ReplaceAllString(strings.ToLower(s), "-"), "-")
	return strings.Trim(s[:min(40, len(s))], "-")
}

// ---- maintenance ----

type windows struct {
	Maintenance []struct {
		ID, Name, When, State string
		Next                  *time.Time
		Monitors              []string
	}
}

func windowList(e *env, in *windows, _ []string) error {
	if len(in.Maintenance) == 0 {
		e.say("No maintenance is planned. See ef monitor maintenance add --help")
		return nil
	}
	t := &table{head: []string{"NAME", "STATE", "WHEN", "NEXT", "MONITORS"}}
	for _, w := range in.Maintenance {
		t.add(w.Name, w.State, w.When, at(w.Next), or(strings.Join(w.Monitors, ", "), "all"))
	}
	e.table(t)
	return nil
}

var weekdays = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

func windowNew(args []string, o *options, in map[string]any) error {
	in["name"] = args[0]
	zone := or(o.get("zone"), localZone())
	once, weekly := o.any("from", "to"), o.any("every", "at", "for")
	switch {
	case once == weekly:
		return usagef("say when: --from and --to for once, or --every, --at and --for for every week")
	case weekly:
		if zone == "" {
			return usagef("say the time zone, such as --zone Europe/Paris")
		}
		var days []string
		for _, d := range strings.Split(strings.ToLower(o.get("every")), ",") {
			d = strings.TrimSpace(d)
			i := -1
			if len(d) >= 3 {
				i = slices.Index(weekdays, d[:3])
			}
			if i < 0 {
				return usagef("--every takes days, such as sun or mon,thu, not %q", d)
			}
			days = append(days, strconv.Itoa(i))
		}
		long, err := seconds(o.get("for"))
		if err != nil {
			return usagef("say how long it lasts, such as --for 30m")
		}
		in["weekly"], in["days"], in["minutes"] = true, days, long/60
	default:
		start, err := moment(o.get("from"))
		if err != nil {
			return err
		}
		end, err := moment(o.get("to"))
		if err != nil {
			return err
		}
		loc := time.UTC
		if o.has("zone") { // the times are that zone's
			if loc, err = time.LoadLocation(zone); err != nil {
				return usagef("there is no time zone %q", zone)
			}
			again := func(t time.Time, s string) time.Time {
				if _, err := seconds(s); err == nil {
					return t
				}
				return time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), 0, 0, loc)
			}
			start, end = again(start, o.get("from")), again(end, o.get("to"))
		} else if l, err := time.LoadLocation(zone); err == nil {
			loc = l
		}
		in["start"], in["end"] = start.In(loc).Format(formTime), end.In(loc).Format(formTime)
		zone = loc.String()
	}
	in["zone"] = zone
	return nil
}

// localZone is the name of this computer's time zone; empty when it cannot be known.
func localZone() string {
	if z := os.Getenv("TZ"); z != "" {
		return strings.TrimPrefix(z, ":")
	}
	if to, err := os.Readlink("/etc/localtime"); err == nil {
		if _, z, ok := strings.Cut(to, "zoneinfo/"); ok {
			return z
		}
	}
	if b, err := os.ReadFile("/etc/timezone"); err == nil {
		return strings.TrimSpace(string(b))
	}
	return ""
}
