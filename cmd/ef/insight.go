package main

import (
	"flag"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

var analyticsCommands = append([]command{
	{Name: "analytics list", Short: "list the websites whose visitors are counted", Run: analyticsList},
	{Name: "analytics stats", Args: "<website>", Short: "show a website's visitors, pages and sources", Min: 1, Max: 1, Run: analyticsStats,
		Flags: func(fl *flag.FlagSet) any { return fl.Int("days", 30, "") },
		Help: `
Options:
  --days N   how far to look back, up to what your plan keeps; 30 when left out`},
}, analyticsMore...)

var aiCommands = append([]command{
	{Name: "ai usage", Short: "show the AI Gateway's requests, tokens and cost of the last 30 days", Run: aiUsage},
}, aiMore...)

func analyticsList(e *env, _ []string, _ any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var in struct {
		Sites []struct {
			ID, Name, URL string
			Pages         bool `json:"pages_site"`
			Waiting       bool
		}
	}
	raw, err := c.get(e, "/api/v1/analytics/sites", nil, &in)
	if err != nil || e.answer(raw) {
		return err
	}
	if len(in.Sites) == 0 {
		e.say("No website is counted yet. A Pages site is counted by itself; add another website: ef analytics add example.com")
		return nil
	}
	t := &table{head: []string{"NAME", "KIND", "ADDRESS", ""}}
	for _, s := range in.Sites {
		kind, note := "website", ""
		if s.Pages {
			kind = "Pages site"
		}
		if s.Waiting {
			note = "no visit yet"
		}
		t.add(s.Name, kind, s.URL, note)
	}
	e.table(t)
	return nil
}

type named struct {
	Name  string
	Count int64
}

func analyticsStats(e *env, args []string, opts any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	days := *opts.(*int)
	var s struct {
		Name                                                  string
		Days                                                  int
		Visitors, Views, Events                               int64
		Per                                                   string `json:"visitors_per"`
		Series, Pages, Sources, Campaigns, Countries, Devices []named
		Browsers, Missing                                     []named
		EventNames                                            []named `json:"event_names"`
	}
	raw, err := c.get(e, "/api/v1/analytics/stats", url.Values{"site": {args[0]}, "days": {strconv.Itoa(days)}}, &s)
	if err != nil || e.answer(raw) {
		return err
	}
	e.print("%s, the last %d days", s.Name, s.Days)
	if s.Days < days {
		e.print("(your plan keeps %d days)", s.Days)
	}
	e.print("%s %s, %s page %s, %s %s", number(s.Visitors), plural(int(s.Visitors), "visitor", "visitors"), number(s.Views), plural(int(s.Views), "view", "views"),
		number(s.Events), plural(int(s.Events), "event", "events"))
	if s.Visitors > 0 {
		e.print("")
		e.bars("VISITORS PER "+strings.ToUpper(s.Per), s.Series)
	}
	for _, l := range []struct {
		title string
		rows  []named
	}{{"PAGE", s.Pages}, {"SOURCE", s.Sources}, {"CAMPAIGN", s.Campaigns}, {"COUNTRY", s.Countries}, {"DEVICE", s.Devices}, {"BROWSER", s.Browsers},
		{"EVENT", s.EventNames}, {"MISSING PAGE", s.Missing}} {
		if len(l.rows) == 0 {
			continue
		}
		e.print("")
		t := &table{head: []string{"COUNT", l.title}}
		for i, r := range l.rows {
			if i == 10 {
				break
			}
			t.add(number(r.Count), r.Name)
		}
		e.table(t)
	}
	return nil
}

// bars draws one line for each row, the longest bar for the most.
func (e *env) bars(title string, rows []named) {
	var most int64 = 1
	for _, r := range rows {
		most = max(most, r.Count)
	}
	t := &table{head: []string{title, "", ""}}
	for _, r := range rows {
		n := int(r.Count * 40 / most)
		if r.Count > 0 {
			n = max(n, 1)
		}
		t.add(r.Name, number(r.Count), strings.Repeat("#", n))
	}
	e.table(t)
}

func aiUsage(e *env, _ []string, _ any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var u struct {
		Days, Requests, Failed, Fallback int
		In                               int64   `json:"input_tokens"`
		Out                              int64   `json:"output_tokens"`
		MonthRequests                    int64   `json:"month_requests"`
		MonthCost                        string  `json:"month_cost"`
		Cap                              float64 `json:"monthly_cap_usd"`
		Models                           []struct {
			Provider, Model, Cost string
			Requests              int
			Tokens                int64
		}
	}
	raw, err := c.get(e, "/api/v1/ai/usage", nil, &u)
	if err != nil || e.answer(raw) {
		return err
	}
	e.print("The last %d days: %s %s, %s failed, %s answered by a fallback provider", u.Days, number(int64(u.Requests)), plural(u.Requests, "request", "requests"),
		number(int64(u.Failed)), number(int64(u.Fallback)))
	e.print("Tokens: %s in, %s out", number(u.In), number(u.Out))
	month := fmt.Sprintf("This month: %s counted by the plan, about %s", number(u.MonthRequests), u.MonthCost)
	if u.Cap > 0 {
		month += fmt.Sprintf(" of the $%.2f cap", u.Cap)
	}
	e.print("%s", month)
	if len(u.Models) > 0 {
		e.print("")
		t := &table{head: []string{"PROVIDER", "MODEL", "REQUESTS", "TOKENS", "COST"}}
		for _, m := range u.Models {
			t.add(m.Provider, or(m.Model, "-"), number(int64(m.Requests)), number(m.Tokens), m.Cost)
		}
		e.table(t)
	}
	return nil
}
