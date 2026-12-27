package main

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The organization: its people, the assistant and exports; and the messages with support.

var teamCommands = []command{
	{Name: "team list", Short: "list the members and the invites", Run: read(from("/api/v1/team"), teamList)},
	change{Path: "/api/v1/team/invites", Send: "<email>", Fill: func(_ []string, o *options, in map[string]any) error {
		in["role"] = map[bool]string{true: "admin", false: "member"}[o.has("admin")]
		return nil
	}}.command("team invite", "<email>", "invite someone to the organization", `
Options:
  --admin       as an admin, who may change settings and members too`),
	change{Path: "/api/v1/team/invites/{invite}/resend"}.command("team invite resend", "<invite>", "send an invite again", ""),
	change{Method: "DELETE", Path: "/api/v1/team/invites/{invite}"}.command("team invite revoke", "<invite>", "take an invite back", ""),
	change{Path: memberAt + "/role", Fill: func(args []string, _ *options, in map[string]any) error {
		if in["role"] = args[1]; args[1] != "admin" && args[1] != "member" {
			return usagef("a role is admin or member")
		}
		return nil
	}}.command("team role", "<member> <admin | member>", "make a member an admin, or an admin a member", ""),
	change{Method: "DELETE", Path: memberAt, Asks: "{member} loses access to the organization. Remove this member?"}.command("team remove", "<member>", "remove a member", ""),
	change{Path: memberAt + "/owner", Loses: "{member} becomes the owner of the organization, and you become an admin. Only the new owner can give it back."}.
		command("team owner", "<member>", "hand the organization over to an admin or a member", ""),
	change{Path: "/api/v1/team/leave", Asks: "You lose access to this organization, and ef is signed out of it. Leave?"}.command("team leave", "", "leave the organization", ""),
	change{Path: "/api/v1/organization/name"}.command("team rename", "<name>", "rename the organization", ""),
	{Name: "team assistant", Short: "show or change the AI assistant", Flags: optionsOf(assistantHelp), Help: assistantHelp, Run: teamAssistant},
	change{Path: "/api/v1/organization/exports"}.command("team export start", "", "collect everything of the organization for a download", ""),
	{Name: "team export download", Args: "[folder]", Short: "save the export, or tell how far it is", Max: 1, Run: exportSave},
}

const memberAt = "/api/v1/team/members/{member}"

type team struct {
	Organization string
	Limit        int
	Members      []struct {
		ID, Name, Email, Role string
		Joined                *time.Time
		You                   bool
		Waits                 bool `json:"waits_for_seat"`
	}
	Invites []struct {
		Email, Role, By string
		Sent, Expires   *time.Time
	}
}

func teamList(e *env, in *team, _ []string) error {
	t := &table{head: []string{"NAME", "EMAIL", "ROLE", "SINCE", ""}}
	for _, m := range in.Members {
		note := ""
		if m.You {
			note = "you"
		}
		if m.Waits {
			note = "waits for a bigger plan"
		}
		t.add(m.Name, m.Email, m.Role, at(m.Joined), note)
	}
	e.table(t)
	if len(in.Invites) > 0 {
		e.print("\nInvited")
		i := &table{head: []string{"EMAIL", "ROLE", "SENT", "UNTIL", "BY"}}
		for _, x := range in.Invites {
			i.add(x.Email, x.Role, at(x.Sent), at(x.Expires), x.By)
		}
		e.table(i)
	}
	return nil
}

const assistantHelp = `
Options:
  --on                  switch it on; --on=false switches it off
  --source edgefort|gateway   whose model answers: Edgefort's, or your own AI providers
  --model MODEL         with your own providers, the model; an empty one goes by auto routing
  --module ai|pages|analytics|monitor|mail...   where it helps; give it again for more`

type organization struct {
	Name, Plan, Role string
	Assistant        struct {
		On                     bool
		Source, Model, Problem string
		Modules                []string
	}
	Export *struct {
		ID, State string
		Until     *time.Time
		Files     []struct {
			N    int
			Name string
			Size int64
		}
	}
}

func teamAssistant(e *env, _ []string, opts any) error {
	o := opts.(*options)
	c, err := e.client()
	if err != nil {
		return err
	}
	if len(o.given) > 0 {
		in := map[string]any{}
		for _, s := range strings.Fields("on:yes source model module=modules:list") {
			if x := readSend(s); o.given[x.option] != nil {
				if err := x.put(in, o.given[x.option]); err != nil {
					return err
				}
			}
		}
		var out struct{ Message string }
		raw, err := c.call(e, http.MethodPatch, "/api/v1/organization/assistant", in, &out)
		if err != nil || e.answer(raw) {
			return err
		}
		e.say("%s", or(out.Message, "Saved."))
		return nil
	}
	var in organization
	raw, err := c.get(e, "/api/v1/organization", nil, &in)
	if err != nil || e.answer(raw) {
		return err
	}
	a := in.Assistant
	if !a.On {
		e.print("The AI assistant is off.")
		return nil
	}
	t := &table{}
	t.add("Assistant", "on")
	t.add("Source", a.Source)
	if a.Model != "" {
		t.add("Model", a.Model)
	}
	t.add("Helps in", strings.Join(a.Modules, ", "))
	if a.Problem != "" {
		t.add("Now", a.Problem)
	}
	e.table(t)
	return nil
}

func exportSave(e *env, args []string, _ any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	var in organization
	raw, err := c.get(e, "/api/v1/organization", nil, &in)
	if err != nil {
		return err
	}
	x := in.Export
	switch {
	case x == nil:
		e.say("There is no export. Start one: ef team export start")
		return errSaid
	case x.State != "ready":
		if !e.answer(raw) {
			e.say("The export is %s. Edgefort sends you an email when it is ready.", x.State)
		}
		return errSaid
	}
	dir := "."
	if len(args) > 0 {
		dir = args[0]
	}
	var saved []string
	for _, f := range x.Files {
		to, err := c.saveTo(e, dir, "/api/v1/organization/exports/"+url.PathEscape(x.ID)+"/"+strconv.Itoa(f.N), f.Name)
		if err != nil {
			return err
		}
		saved = append(saved, to)
	}
	return e.saved(saved)
}

// ---- support ----

const messageHelp = `  --text TEXT       what you write; without it, ef takes it from a pipe or asks for it
  --file PATH...    attach a file, such as a screenshot; give it again for more`

var messageCommands = []command{
	{Name: "message list", Short: "list your conversations with support", Run: read(from("/api/v1/messages"), messageList)},
	{Name: "message show", Args: "<message>", Short: "show a conversation", Min: 1, Max: 1, Run: read(from("/api/v1/messages/{}"), messageShow)},
	change{Path: "/api/v1/messages", Send: "topic <subject>", With: messageText}.command("message send", "<subject>", "write to Edgefort support", `
Options:
  --topic TOPIC     what it is about: General, Billing, "AI Gateway", Monitor or Account
`+messageHelp),
	change{Path: "/api/v1/messages/{message}", With: messageText}.command("message reply", "<message>", "answer in a conversation", `
Options:
`+messageHelp),
	{Name: "message save", Args: "<message> [folder]", Short: "save the files of a conversation", Min: 1, Max: 2, Run: messageSave},
}

func messageText(e *env, _ *client, _ []string, o *options, in map[string]any) error {
	files, err := attached(o.given["file"])
	if err != nil {
		return err
	}
	if len(files) > 0 {
		in["files"] = files
	}
	in["text"], err = e.text(o, "text")
	return err
}

type thread struct {
	ID, Subject, Topic, State string
	Last                      *time.Time
	Messages                  int
	New                       bool `json:"new_answer"`
}

func messageList(e *env, in *struct{ Messages []thread }, _ []string) error {
	if len(in.Messages) == 0 {
		e.say("No messages yet. Write to support: ef message send SUBJECT")
		return nil
	}
	t := &table{head: []string{"MESSAGE", "LAST", "STATE", "SUBJECT"}}
	for _, m := range in.Messages {
		state := m.State
		if m.New {
			state = "new answer"
		}
		t.add(m.ID, at(m.Last), state, m.Subject)
	}
	e.table(t)
	return nil
}

type messages struct {
	Message  thread
	Messages []struct {
		ID, From, Text string
		At             *time.Time
		Files          []struct {
			Name string
			Size int64
		}
	}
}

func messageShow(e *env, in *messages, _ []string) error {
	e.print("%s (%s)", in.Message.Subject, in.Message.State)
	for _, m := range in.Messages {
		e.print("\n%s, %s\n%s", m.From, at(m.At), strings.TrimSpace(m.Text))
		for _, f := range m.Files {
			e.print("File: %s (%s)", f.Name, size(f.Size))
		}
	}
	return nil
}

func messageSave(e *env, args []string, _ any) error {
	c, err := e.client()
	if err != nil {
		return err
	}
	p := "/api/v1/messages/" + url.PathEscape(args[0])
	var in messages
	if _, err := c.get(e, p, nil, &in); err != nil {
		return err
	}
	dir := "."
	if len(args) > 1 {
		dir = args[1]
	}
	var saved []string
	for _, m := range in.Messages {
		for _, f := range m.Files {
			to, err := c.saveTo(e, dir, p+"/"+url.PathEscape(m.ID)+"/files/"+url.PathEscape(f.Name), f.Name)
			if err != nil {
				return err
			}
			saved = append(saved, to)
		}
	}
	return e.saved(saved)
}
