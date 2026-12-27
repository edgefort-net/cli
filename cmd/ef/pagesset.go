package main

import (
	"strings"
	"time"
)

// What a site has besides its files: its name, password, end, domains and deploy tokens.

const siteAt = "/api/v1/pages/sites/{site}"

var pagesSettings = []command{
	change{Path: siteAt + "/name"}.command("pages rename", "<site> <name>", "change the first part of a site's address", `
The old address stops working. Names of your own are part of the Pro and Business plans.`),
	change{Path: siteAt + "/password", Send: "remove:yes", With: sitePassword}.command("pages password", "<site>", "ask visitors for a password, or stop asking", `
ef asks for the password. In a script, send it through a pipe.

Options:
  --remove      let everyone in again`),
	change{Path: siteAt + "/ends", Send: "never=remove:yes", Fill: siteEnds}.command("pages ends", "<site> [when]", "delete a site by itself at a time you choose", `
The time is on this computer's clock: "2027-01-31 18:00", 2027-01-31, or from now: 12h, 7d.

Options:
  --never       keep the site until you delete it`),
	change{Path: siteAt + "/keep"}.command("pages keep", "<site>", "choose a site to stay live when the plan has room for fewer", ""),
	change{Method: "DELETE", Path: siteAt, Loses: "This deletes the site {site} with every version, its domains and its deploy tokens. Nothing brings it back."}.
		command("pages delete", "<site>", "delete a site for good", ""),

	change{Path: siteAt + "/domains", Show: showDomains}.command("pages domain add", "<site> <domain>", "add a domain, and show the DNS records it needs", ""),
	change{Path: siteAt + "/domains/{domain}/check", Fails: true, Again: true, Show: showDomains}.command("pages domain check", "<site> <domain>", "look for the domain's DNS records now", `
The exit code is 1 while the domain is not live, so a script can wait for it.`),
	change{Path: siteAt + "/domains/{domain}/main"}.command("pages domain main", "<site> <domain>", "make a domain the one the others lead to", ""),
	change{Path: siteAt + "/domains/{domain}/keep"}.command("pages domain keep", "<site> <domain>", "choose a domain to stay when the plan has room for fewer", ""),
	change{Method: "DELETE", Path: siteAt + "/domains/{domain}", Asks: "{domain} stops showing {site}. Remove it?"}.command("pages domain remove", "<site> <domain>", "take a domain off a site", ""),

	{Name: "pages token list", Args: "<site>", Short: "list the deploy tokens of a site", Min: 1, Max: 1, Run: read(from("/api/v1/pages/sites/{}/tokens"), tokenList)},
	change{Path: siteAt + "/tokens", Send: "expires", Fill: tokenDays, Show: answerOf(func(e *env, in *struct{ Token string }) error {
		e.say("Keep it now, for example as a secret of your pipeline. Edgefort does not show it again:")
		e.print("%s", in.Token)
		return nil
	})}.command("pages token create", "<site> <name>", "make a deploy token, for a pipeline that publishes the site", `
Options:
  --expires 30|90|365|never   how many days it works; 90 when left out`),
	change{Method: "DELETE", Path: siteAt + "/tokens/{token}", Asks: "Pipelines with the token {token} cannot publish {site} any more. Revoke it?"}.
		command("pages token revoke", "<site> <token>", "stop a deploy token", ""),
}

func sitePassword(e *env, _ *client, _ []string, o *options, in map[string]any) error {
	if o.has("remove") {
		return nil
	}
	p, err := e.secret("Password for visitors: ")
	in["password"] = p
	return err
}

func siteEnds(args []string, o *options, in map[string]any) error {
	if o.has("never") == (len(args) > 1) {
		return usagef("say when the site ends, or --never")
	}
	if len(args) > 1 {
		t, err := moment(args[1])
		if err != nil {
			return err
		}
		in["ends"] = t.UTC().Format(formTime)
	}
	return nil
}

func tokenDays(args []string, o *options, in map[string]any) error {
	in["name"] = args[1]
	if !o.has("expires") {
		in["expires"] = "90"
	}
	return nil
}

const formTime = "2006-01-02T15:04"

// moment reads "2027-01-31 18:00", "2027-01-31" or "7d" (from now), on this computer's clock.
func moment(s string) (time.Time, error) {
	for _, f := range []string{"2006-01-02 15:04", formTime, "2006-01-02"} {
		if t, err := time.ParseInLocation(f, s, time.Local); err == nil {
			return t, nil
		}
	}
	if n, err := seconds(s); err == nil {
		return time.Now().Add(time.Duration(n) * time.Second), nil
	}
	return time.Time{}, usagef(`%q is not a time; write it as "2027-01-31 18:00", 2027-01-31, or from now as 12h or 7d`, s)
}

type siteDomain struct {
	Domain, State, Text, Problem string
	Main                         bool
	Records                      []struct{ Type, Name, Value string }
}

func (e *env) domains(ds []siteDomain) {
	for _, d := range ds {
		main := ""
		if d.Main {
			main = " (main)"
		}
		e.print("\n%s%s: %s", d.Domain, main, strings.TrimSpace(d.Text+" "+d.Problem))
		if len(d.Records) > 0 {
			r := &table{head: []string{"TYPE", "NAME", "VALUE"}}
			for _, x := range d.Records {
				r.add(x.Type, x.Name, x.Value)
			}
			e.table(r)
		}
	}
}

var showDomains = answerOf(func(e *env, in *struct{ Domains []siteDomain }) error {
	e.domains(in.Domains)
	return nil
})

type siteTokens struct {
	Site   string
	Tokens []struct {
		ID, Name, By           string
		Hint                   string `json:"ends_in"`
		Created, Used, Expires *time.Time
	}
}

func tokenList(e *env, in *siteTokens, _ []string) error {
	if len(in.Tokens) == 0 {
		e.say("%s has no deploy token. Make one: ef pages token create %s NAME", in.Site, in.Site)
		return nil
	}
	t := &table{head: []string{"NAME", "ENDS IN", "CREATED", "LAST USED", "EXPIRES", "BY", "ID"}}
	for _, x := range in.Tokens {
		until := "never"
		if x.Expires != nil {
			until = at(x.Expires)
		}
		t.add(x.Name, x.Hint, at(x.Created), at(x.Used), until, x.By, x.ID)
	}
	e.table(t)
	return nil
}
