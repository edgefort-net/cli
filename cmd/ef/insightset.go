package main

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// The websites of Analytics, and the keys, providers and routing of the AI Gateway.

var analyticsMore = []command{
	change{Path: "/api/v1/analytics/websites", Show: websiteShow}.command("analytics add", "<domain>", "count the visitors of a website of your own, and print its script", `
A site on Edgefort Pages is counted by itself.`),
	{Name: "analytics show", Args: "<website>", Short: "show a website's script and whether visits arrive", Min: 1, Max: 1,
		Run: read(func(args []string, _ *options) (string, url.Values) {
			return "/api/v1/analytics/websites/" + url.PathEscape(bare("website", args[0])), nil
		}, func(e *env, in *websiteAnswer, _ []string) error { return e.website(in) })},
	change{Path: "/api/v1/analytics/websites/{website}/domain", Show: websiteShow}.command("analytics domain", "<website> <domain>", "change the domain a website is counted on", ""),
	change{Path: "/api/v1/analytics/websites/{website}/keep"}.command("analytics keep", "<website>", "choose a website to stay counted when the plan has room for fewer", ""),
	change{Method: "DELETE", Path: "/api/v1/analytics/websites/{website}", Loses: "This deletes {website} from Analytics with everything counted so far. Nothing brings it back."}.
		command("analytics delete", "<website>", "delete a website and its figures for good", ""),
}

type websiteAnswer struct {
	Website struct{ Domain, State, Script, Page string }
}

func (e *env) website(in *websiteAnswer) error {
	w := in.Website
	switch w.State {
	case "waiting":
		e.say("No visit from %s yet. Put this in the <head> of every page:", w.Domain)
	case "held":
		e.say("%s is held: the plan has room for fewer websites.", w.Domain)
	default:
		e.say("%s is counted, with this in the <head> of its pages:", w.Domain)
	}
	e.print("%s", w.Script)
	return nil
}

var websiteShow = answerOf(func(e *env, in *websiteAnswer) error { return e.website(in) })

const providerHelp = `  --model MODEL          the model it answers with
  --embed-model MODEL    the model for embeddings
  --url URL              compatible: the address of its API, ending in /v1
  --price-in AMOUNT      what a million input tokens cost, for the figures
  --price-out AMOUNT     what a million output tokens cost
  --currency USD|EUR     the currency of the prices
  --auto                 use it in auto routing; --auto=false leaves it out
  --role-arn ARN         bedrock: the role in your AWS account; see ef ai bedrock-role
  --region REGION        bedrock: the AWS region`

const providerSend = "name model embed-model=embed_model url=base_url price-in=price_in:limit price-out=price_out:limit currency auto:yes role-arn=role_arn region"

const limitHelp = `  --daily N              requests a day, or none
  --minute N             requests a minute, or none
  --spend USD            dollars a month, or none
  --expires DAY          the last day it works, such as 2027-01-31, or none`

var aiMore = []command{
	{Name: "ai logs", Args: "[text]", Short: "list the latest requests, or those with a text in them", Max: 1, Flags: optionsOf(logHelp), Help: logHelp,
		Run: read(func(args []string, o *options) (string, url.Values) {
			q := url.Values{"before": {o.get("before")}, "f": {map[string]string{"failed": "error", "fallback": "fallback"}[o.get("only")]}}
			if len(args) > 0 {
				q.Set("q", args[0])
			}
			return "/api/v1/ai/logs", q
		}, aiLogs)},

	{Name: "ai key list", Short: "list the API keys", Run: read(from("/api/v1/ai/keys"), keyList)},
	change{Path: "/api/v1/ai/keys", Send: "daily:limit minute:limit spend:limit expires:limit provider=providers:list", Show: keyShow, Fill: func(args []string, _ *options, in map[string]any) error {
		in["name"] = args[0]
		return nil
	}}.command("ai key create", "<name>", "make an API key", `
Options:
`+limitHelp+`
  --provider PROVIDER...  only these providers; give it again for more; all when left out`),
	change{Method: "PATCH", Path: "/api/v1/ai/keys/{key}", Send: "name daily:limit minute:limit spend:limit expires:limit", Fill: something}.command("ai key edit", "<key>", "change a key's name and limits", `
What you leave out stays as it is.

Options:
  --name NAME            what it is called
`+limitHelp),
	change{Path: "/api/v1/ai/keys/{key}/rotate", Show: keyShow, Send: "old", Fill: func(_ []string, o *options, in map[string]any) error {
		in["old"] = or(o.get("old"), "24h")
		return nil
	}}.command("ai key rotate", "<key>", "give a key a new secret", `
Options:
  --old now|1h|24h|7d    how long the old secret still works; 24h when left out`),
	change{Path: "/api/v1/ai/keys/{key}/stop-old", Asks: "The old secret of {key} stops working now. Go on?"}.command("ai key stop-old", "<key>", "stop the old secret of a rotated key now", ""),
	change{Method: "DELETE", Path: "/api/v1/ai/keys/{key}", Loses: "Whatever uses the key {key} stops working. Nothing brings the key back."}.command("ai key revoke", "<key>", "stop a key for good", ""),

	{Name: "ai provider list", Short: "list the AI providers, and their place in auto routing", Run: read(from("/api/v1/ai/providers"), providerList)},
	change{Path: "/api/v1/ai/providers", Send: providerSend, Fill: providerNew, With: providerSecret}.command("ai provider add", "<type> <name>", "add an AI provider", `
The types are anthropic, openai, gemini, compatible (any API that speaks OpenAI's language), bedrock and demo.

ef asks for the provider's API key. In a script, send it through a pipe.

Options:
`+providerHelp),
	change{Method: "PATCH", Path: "/api/v1/ai/providers/{provider}", Send: providerSend, Fill: something, With: providerSecret}.command("ai provider edit", "<provider>", "change an AI provider", `
What you leave out stays as it is.

Options:
  --name NAME            what it is called
  --new-key              give it another API key; ef asks for it
`+providerHelp),
	change{Path: "/api/v1/ai/providers/{provider}/test", Fails: true, Again: true}.command("ai provider test", "<provider>", "send it a short request to see that it works", ""),
	change{Method: "DELETE", Path: "/api/v1/ai/providers/{provider}", Loses: "This deletes the AI provider {provider} and its API key, and takes it out of auto routing."}.
		command("ai provider delete", "<provider>", "delete an AI provider", ""),

	change{Path: "/api/v1/ai/route", Send: "<provider>=order:list", Again: true}.command("ai route set", "<provider> [provider...]", "choose who answers in auto routing, first to last", `
A provider you leave out is no longer in auto routing.`),
	change{Path: "/api/v1/ai/route/share", Send: "<percent>=share", Again: true}.command("ai route share", "<provider> <percent>", "send a part of the requests to a provider first", ""),
	change{Path: "/api/v1/ai/route/clear-shares", Again: true}.command("ai route clear-shares", "", "go back to the order alone", ""),
	change{Path: "/api/v1/ai/route/refusals", Again: true, Fill: func(args []string, _ *options, in map[string]any) error {
		if args[0] != "next" && args[0] != "stop" {
			return usagef("write next or stop")
		}
		in["next"] = args[0] == "next"
		return nil
	}}.command("ai route refusals", "<next | stop>", "try the next provider when a model refuses to answer, or stop there", ""),

	change{Path: "/api/v1/ai/cap", Send: "<amount>=cap:limit", Again: true}.command("ai cap", "<amount>", "stop the gateway at an amount of dollars a month; none for no cap", ""),
	change{Path: "/api/v1/ai/currency", Again: true, Fill: func(args []string, _ *options, in map[string]any) error {
		in["view"] = strings.TrimSuffix(strings.ToUpper(args[0]), "PRICED")
		return nil
	}}.command("ai currency", "<USD | EUR | priced>", "show the figures in one currency, or as each provider is priced", ""),
	{Name: "ai bedrock-role", Short: "print the CloudFormation template of the role Amazon Bedrock needs", Run: read(from("/api/v1/ai/bedrock-role"), func(e *env, in *struct{ Template string }, _ []string) error {
		e.print("%s", strings.TrimRight(in.Template, "\n"))
		return nil
	})},
}

// something makes sure an edit changes something.
func something(_ []string, o *options, _ map[string]any) error {
	if len(o.given) == 0 {
		return usagef("say what to change; --help lists the options")
	}
	return nil
}

func providerNew(args []string, o *options, in map[string]any) error {
	in["type"], in["name"] = args[0], args[1]
	if _, ok := o.given["auto"]; !ok {
		in["auto"] = true
	}
	if args[0] == "bedrock" && !o.has("role-arn") {
		return usagef("bedrock works through a role in your AWS account: make it with \"ef ai bedrock-role\", then give --role-arn and --region")
	}
	return nil
}

func providerSecret(e *env, _ *client, _ []string, o *options, in map[string]any) error {
	ask := "New API key: "
	if t, isNew := in["type"]; isNew {
		if t == "bedrock" || t == "demo" {
			return nil
		}
		ask = "API key: "
	} else if !o.has("new-key") {
		return nil
	}
	key, err := e.secret(ask)
	in["secret"] = key
	return err
}

type aiKeys struct {
	Base string `json:"base_url"`
	Keys []struct {
		ID, Name, Key, State, By string
		Created, Used, Expires   *time.Time
		Daily                    int      `json:"daily_limit"`
		Minute                   int      `json:"minute_limit"`
		Spend                    float64  `json:"monthly_spend_limit_usd"`
		Today                    int      `json:"requests_today"`
		Spent                    string   `json:"spent_this_month"`
		Providers                []string `json:"providers"`
	}
}

func keyList(e *env, in *aiKeys, _ []string) error {
	if len(in.Keys) == 0 {
		e.say("No API key yet. Make one: ef ai key create NAME")
		return nil
	}
	t := &table{head: []string{"NAME", "KEY", "STATE", "TODAY", "THIS MONTH", "LAST USED", "LIMITS"}}
	for _, k := range in.Keys {
		var lim []string
		if k.Daily > 0 {
			lim = append(lim, number(int64(k.Daily))+" a day")
		}
		if k.Minute > 0 {
			lim = append(lim, number(int64(k.Minute))+" a minute")
		}
		if k.Spend > 0 {
			lim = append(lim, fmt.Sprintf("$%.2f a month", k.Spend))
		}
		if k.Expires != nil {
			lim = append(lim, "until "+at(k.Expires))
		}
		if n := len(k.Providers); n > 0 {
			lim = append(lim, fmt.Sprintf("%d %s", n, plural(n, "provider", "providers")))
		}
		t.add(k.Name, k.Key, k.State, number(int64(k.Today)), or(k.Spent, "-"), at(k.Used), or(strings.Join(lim, ", "), "none"))
	}
	e.table(t)
	e.print("\nThe gateway's address: %s", in.Base)
	return nil
}

var keyShow = answerOf(func(e *env, in *struct {
	Key, Note string
	Base      string `json:"base_url"`
}) error {
	if in.Note != "" {
		e.say("%s", in.Note)
	}
	e.say("The gateway's address is %s\nKeep the key now. Edgefort does not show it again:", in.Base)
	e.print("%s", in.Key)
	return nil
})

type aiProviders struct {
	Next      bool `json:"next_on_refusal"`
	Providers []struct {
		ID, Name, Type, Model, State, Problem string
		Place, Share                          int
	}
}

func providerList(e *env, in *aiProviders, _ []string) error {
	if len(in.Providers) == 0 {
		e.say("No AI provider yet. Add one: ef ai provider add openai NAME --model MODEL")
		return nil
	}
	t := &table{head: []string{"NAME", "TYPE", "MODEL", "STATE", "AUTO ROUTING"}}
	for _, p := range in.Providers {
		place := "-"
		if p.Place > 0 {
			place = fmt.Sprintf("%d.", p.Place)
		}
		if p.Share > 0 {
			place += fmt.Sprintf(" with %d%%", p.Share)
		}
		t.add(p.Name, p.Type, p.Model, p.State, place)
	}
	e.table(t)
	for _, p := range in.Providers {
		if p.Problem != "" {
			e.say("\n%s: %s", p.Name, p.Problem)
		}
	}
	if in.Next {
		e.print("\nWhen a model refuses to answer, the next provider is tried.")
	}
	return nil
}

const logHelp = `
Options:
  --only failed|fallback   only what failed, or what a fallback provider answered
  --before ID              the older ones: the id stands under the list`

type aiRequests struct {
	Next     string
	Days     int `json:"kept_days"`
	Requests []struct {
		At                         *time.Time
		Key, Model, Outcome, Error string
		By                         string `json:"answered_by"`
		In                         int64  `json:"input_tokens"`
		Out                        int64  `json:"output_tokens"`
		Cost                       string
		Ms                         int64
		Endpoint                   string
	}
}

func aiLogs(e *env, in *aiRequests, _ []string) error {
	if len(in.Requests) == 0 {
		e.say("No request to show. Requests are kept for %d %s.", in.Days, plural(in.Days, "day", "days"))
	}
	t := &table{head: []string{"WHEN", "KEY", "MODEL", "ANSWERED BY", "TOKENS", "COST", "TIME", "OUTCOME"}}
	for _, r := range in.Requests {
		out := r.Outcome
		if r.Error != "" {
			out += ": " + r.Error
		}
		t.add(at(r.At), r.Key, r.Model, or(r.By, "-"), number(r.In)+" + "+number(r.Out), or(r.Cost, "-"), number(r.Ms)+" ms", out)
	}
	if len(t.rows) > 0 {
		e.table(t)
	}
	if in.Next != "" {
		e.say("\nOlder: --before %s", in.Next)
	}
	return nil
}
