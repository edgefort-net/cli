package main

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Mail: a person's own mailbox, and the mailboxes and domains of the organization.

const boxHelp = `  --box ADDRESS     which of your mailboxes, when you have more than one`

const listHelp = `
Options:
  --before ID       the older ones: the id stands under the list
` + boxHelp

const writeHelp = `  --text TEXT       what it says; without it, ef takes it from a pipe or asks for it
  --file PATH...    attach a file; give it again for more
  --cc ADDRESS...   a copy to; give it again for more
  --bcc ADDRESS...  a hidden copy to
  --draft           do not send it: save it in Drafts
` + boxHelp

var mailCommands = []command{
	{Name: "mail list", Args: "[inbox | sent | drafts | archive | spam | trash]", Short: "list a folder of your mailbox, the newest first", Max: 1, Flags: optionsOf(listHelp), Help: listHelp,
		Run: read(func(args []string, o *options) (string, url.Values) {
			folder := "inbox"
			if len(args) > 0 {
				folder = args[0]
			}
			return myBox(o) + "/folders/" + url.PathEscape(folder), url.Values{"before": {o.get("before")}}
		}, mailList)},
	{Name: "mail search", Args: "<text>", Short: "look for a text in every folder", Min: 1, Max: 1, Flags: optionsOf("\nOptions:\n" + boxHelp), Help: "\nOptions:\n" + boxHelp,
		Run: read(func(args []string, o *options) (string, url.Values) {
			return myBox(o) + "/folders/search", url.Values{"q": {args[0]}}
		}, mailList)},
	{Name: "mail read", Args: "<mail>", Short: "show a conversation, and mark it read", Min: 1, Max: 1, Flags: optionsOf("\nOptions:\n" + boxHelp), Help: "\nOptions:\n" + boxHelp, Run: read(mailPath, mailRead)},
	{Name: "mail save", Args: "<mail> [folder]", Short: "save the files of a conversation", Min: 1, Max: 2, Flags: optionsOf(saveHelp), Help: saveHelp, Run: mailSave},
	writer("mail send", "<to> [to...]", "write an email", `
Options:
  --subject TEXT    the subject
`+writeHelp+`

Examples:
  ef mail send anna@example.com --subject "Invoice" --text "Here it is." --file invoice.pdf
  ./report.sh | ef mail send team@example.com --subject "Nightly report"`, func(args []string, in map[string]any) { in["to"] = args }),
	writer("mail reply", "<mail>", "answer the newest message of a conversation", `
Options:
  --all             answer everybody, not only the sender
`+writeHelp, func(args []string, in map[string]any) { in["reply"] = args[0] }),
	writer("mail forward", "<mail> <to> [to...]", "forward the newest message of a conversation, with its files", `
Options:
`+writeHelp, func(args []string, in map[string]any) { in["forward"], in["to"] = args[0], args[1:] }),
	writer("mail draft edit", "<mail>", "change a draft; what you leave out stays", `
Options:
  --to ADDRESS...   who gets it
  --subject TEXT    the subject
  --send            send it too
`+writeHelp, func(args []string, in map[string]any) { in["draft"] = args[0] }),
	writer("mail draft send", "<mail>", "send a draft as it is", "\nOptions:\n"+boxHelp, func(args []string, in map[string]any) { in["draft"] = args[0] }),
	mailAct("mail draft delete", "<mail> [mail...]", "throw drafts away", "discard", "Throw this draft away?"),
	mailAct("mail move", "<inbox | archive | trash | spam> <mail> [mail...]", "move conversations", "", ""),
	mailAct("mail mark", "<read | unread | star | unstar> <mail> [mail...]", "mark conversations", "", ""),
	mailAct("mail restore", "<mail> [mail...]", "take conversations out of Trash or Spam", "restore", ""),
	mailAct("mail erase", "<mail> [mail...]", "delete conversations in Trash or Spam for good", "erase", "This cannot be undone. Delete for good?"),
	{Name: "mail settings", Short: "show or change your own name and signature", Flags: optionsOf(settingsHelp), Help: settingsHelp, Run: mailSettings},

	{Name: "mail box list", Short: "list the organization's mailboxes", Run: read(from("/api/v1/mail/mailboxes"), boxList)},
	change{Path: "/api/v1/mail/mailboxes", Send: "name reader"}.command("mail box add", "<address>", "add a mailbox", `
Options:
  --name NAME       the name beside the address
  --reader MEMBER   who reads it: a member, or the email address of someone outside, who gets an invite;
                    you when left out`),
	change{Method: "PATCH", Path: boxAt, Send: "name reader", Fill: something}.command("mail box edit", "<box>", "change a mailbox's name or reader", `
Options:
  --name NAME       the name beside the address
  --reader MEMBER   who reads it from now on: a member, or an email address outside`),
	change{Path: boxAt + "/invite"}.command("mail box invite", "<box>", "send the reader outside the organization the invite again", ""),
	change{Path: boxAt + "/keep"}.command("mail box keep", "<box>", "choose a mailbox to stay open when the plan has room for fewer", ""),
	change{Method: "DELETE", Path: boxAt, Loses: "This deletes the mailbox {box} with every message in it. Nothing brings it back."}.command("mail box delete", "<box>", "delete a mailbox and its mail for good", ""),
	change{Path: boxAt + "/aliases"}.command("mail alias add", "<box> <address>", "give a mailbox another address", ""),
	change{Method: "DELETE", Path: boxAt + "/aliases/{alias}", Asks: "Mail to {alias} does not arrive any more. Remove it?"}.command("mail alias remove", "<box> <alias>", "take an address off a mailbox", ""),

	{Name: "mail domain list", Short: "list the domains with mail", Run: read(from("/api/v1/mail/domains"), mailDomains)},
	{Name: "mail domain show", Args: "<mail-domain>", Short: "look up a domain's DNS records, and show what is missing", Min: 1, Max: 1, Run: read(from("/api/v1/mail/domains/{}"), mailDomainShow)},
	change{Path: "/api/v1/mail/domains", Show: answerOf(func(e *env, in *mailDomain) error { return mailDomainShow(e, in, nil) })}.command("mail domain add", "<domain>", "add a domain for mail, and show the DNS records it needs", ""),
	change{Path: mailDomainAt + "/setup"}.command("mail domain setup", "<mail-domain>", "add the DNS records by itself, for a domain whose DNS is with Edgefort", ""),
	change{Path: mailDomainAt + "/keep"}.command("mail domain keep", "<mail-domain>", "choose a domain to keep sending when the plan has room for fewer", ""),
	change{Path: mailDomainAt + "/catchall", Send: "<box>=mailbox:limit"}.command("mail domain catchall", "<mail-domain> <box>", "send mail to addresses nobody has to one mailbox; none refuses it", ""),
	change{Method: "DELETE", Path: mailDomainAt, Loses: "This deletes the mail domain {mail-domain}."}.command("mail domain delete", "<mail-domain>", "delete a domain that has no mailbox any more", ""),
}

const (
	boxAt        = "/api/v1/mail/mailboxes/{box}"
	mailDomainAt = "/api/v1/mail/domains/{mail-domain}"
)

// myBox is the address of the person's own mailbox; "-" is their only one.
func myBox(o *options) string { return "/api/v1/mail/box/" + url.PathEscape(or(o.get("box"), "-")) }

func mailPath(args []string, o *options) (string, url.Values) {
	return myBox(o) + "/threads/" + url.PathEscape(args[0]), nil
}

type mailRows struct {
	Mailbox, Folder, Next string
	Mail                  []struct {
		ID, Who, Subject, Snippet, Spam string
		Date                            *time.Time
		Messages, Files                 int
		Unread, Starred                 bool
	}
}

func mailList(e *env, in *mailRows, _ []string) error {
	if len(in.Mail) == 0 {
		e.say("Nothing here, in %s.", in.Mailbox)
		return nil
	}
	t := &table{head: []string{"MAIL", "WHEN", "", "WHO", "SUBJECT"}}
	for _, m := range in.Mail {
		mark := ""
		if m.Unread {
			mark = "new"
		}
		if m.Starred {
			mark = strings.TrimSpace(mark + " *")
		}
		subject := or(m.Subject, "(no subject)")
		if m.Messages > 1 {
			subject += fmt.Sprintf(" (%d)", m.Messages)
		}
		if m.Files > 0 {
			subject += fmt.Sprintf(" [%d %s]", m.Files, plural(m.Files, "file", "files"))
		}
		t.add(m.ID, at(m.Date), mark, clip(m.Who, 32), clip(subject, 80))
	}
	e.table(t)
	if in.Next != "" {
		e.say("\nOlder: ef mail list %s --before %s", in.Folder, in.Next)
	}
	return nil
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

type mailThread struct {
	ID, Subject, Mailbox string
	Messages             []struct {
		ID, Folder, From, To, Cc, Subject, Text, Warning string
		Date                                             *time.Time
		Cut                                              bool
		Files                                            []struct {
			N       int
			Name    string
			Size    int64
			Blocked bool
		}
	}
}

func mailRead(e *env, in *mailThread, args []string) error {
	for i, m := range in.Messages {
		if i > 0 {
			e.print("\n%s\n", strings.Repeat("-", 60))
		}
		t := &table{}
		t.add("From", m.From)
		t.add("To", m.To)
		if m.Cc != "" {
			t.add("Cc", m.Cc)
		}
		t.add("Date", at(m.Date))
		t.add("Subject", or(m.Subject, "(no subject)"))
		for _, f := range m.Files {
			note := ""
			if f.Blocked {
				note = ", blocked: it can harm your computer"
			}
			t.add("File", fmt.Sprintf("%s (%s%s)", f.Name, size(f.Size), note))
		}
		if m.Warning != "" {
			t.add("Warning", m.Warning)
		}
		e.table(t)
		e.print("\n%s", strings.TrimSpace(m.Text))
		if m.Cut {
			e.say("\nThe message goes on; \"ef mail save %s --raw\" saves the whole of it.", args[0])
		}
	}
	return nil
}

const saveHelp = `
Without a folder, the files go into the folder you are in. A file that is there already is not replaced.

Options:
  --raw             save the messages themselves, as .eml files
` + boxHelp

func mailSave(e *env, args []string, opts any) error {
	o := opts.(*options)
	c, err := e.client()
	if err != nil {
		return err
	}
	p, _ := mailPath(args, o)
	var in mailThread
	if _, err := c.get(e, p, nil, &in); err != nil {
		return err
	}
	dir := "."
	if len(args) > 1 {
		dir = args[1]
	}
	saved := []string{}
	for _, m := range in.Messages {
		at := p + "/" + url.PathEscape(m.ID) + "/files/"
		var from []string
		if o.has("raw") {
			from = []string{at + "raw"}
		} else {
			for _, f := range m.Files {
				if f.Blocked {
					e.say("%s is left out: it can harm your computer.", f.Name)
					continue
				}
				from = append(from, at+strconv.Itoa(f.N))
			}
		}
		for _, x := range from {
			to, err := c.saveTo(e, dir, x, "")
			if err != nil {
				return err
			}
			saved = append(saved, to)
		}
	}
	return e.saved(saved)
}

func (e *env) saved(files []string) error {
	if len(files) == 0 {
		e.say("There is no file to save.")
	}
	for _, f := range files {
		e.print("%s", f)
	}
	return nil
}

// writer is a command that sends an email, or saves it as a draft.
func writer(name, args, short, help string, fill func([]string, map[string]any)) command {
	c := command{Name: name, Args: args, Short: short, Help: help, Min: strings.Count(args, "<"), Flags: optionsOf(help)}
	c.Max = c.Min
	if strings.Contains(args, "...") {
		c.Max = -1
	}
	c.Run = func(e *env, args []string, opts any) error {
		o := opts.(*options)
		c, err := e.client()
		if err != nil {
			return err
		}
		in := map[string]any{"once": rand.Text()}
		fill(args, in)
		for _, k := range []string{"to", "cc", "bcc"} {
			if o.has(k) {
				in[k] = o.given[k]
			}
		}
		if o.has("subject") {
			in["subject"] = o.get("subject")
		}
		if o.has("all") {
			in["all"] = true
		}
		// a draft keeps its text unless there is a new one
		if in["draft"] == nil || o.has("text") {
			if in["text"], err = e.text(o, "text"); err != nil {
				return err
			}
		}
		if o.has("file") {
			if in["files"], err = c.upload(e, e, myBox(o)+"/uploads", o.given["file"]); err != nil {
				return err
			}
		}
		how := "/send"
		if o.has("draft") || name == "mail draft edit" && !o.has("send") {
			how = "/draft"
		}
		var out struct{ Message string }
		raw, err := c.call(e, http.MethodPost, myBox(o)+how, in, &out) // "once" keeps a second try from sending it twice
		if err != nil || e.answer(raw) {
			return err
		}
		e.say("%s", or(out.Message, "Sent."))
		return nil
	}
	return c
}

// mailAct is a command that does the same to a few conversations; without an action it is the first word.
func mailAct(name, words, short, action, asks string) command {
	help := "\nOptions:\n" + boxHelp
	if asks != "" {
		help += yesHelp
	}
	choices := strings.Split(strings.Trim(strings.SplitN(words, ">", 2)[0], "<"), " | ")
	return command{Name: name, Args: words, Short: short, Help: help, Min: strings.Count(words, "<"), Max: -1, Flags: optionsOf(help), Run: func(e *env, args []string, opts any) error {
		o, do := opts.(*options), action
		if do == "" {
			if do, args = args[0], args[1:]; !slices.Contains(choices, do) {
				return usagef("write %s before the conversations, not %q", strings.Join(choices, ", "), do)
			}
		}
		if asks != "" && !o.has("yes") {
			if err := e.sure(change{Asks: asks}, "", strings.NewReplacer()); err != nil {
				return err
			}
		}
		c, err := e.client()
		if err != nil {
			return err
		}
		var out struct{ Message string }
		raw, err := c.call(e, http.MethodPost, myBox(o)+"/act", map[string]any{"action": do, "threads": args}, &out, true)
		if err != nil || e.answer(raw) {
			return err
		}
		e.say("%s", or(out.Message, "Done."))
		return nil
	}}
}

const settingsHelp = `
Options:
  --name NAME       the name people see beside your address
  --signature TEXT  what stands under your emails; an empty one takes it away
` + boxHelp

func mailSettings(e *env, _ []string, opts any) error {
	o := opts.(*options)
	c, err := e.client()
	if err != nil {
		return err
	}
	in := map[string]any{}
	for _, k := range []string{"name", "signature"} {
		if o.has(k) {
			in[k] = o.get(k)
		}
	}
	var out struct {
		Message, Address, Name, Signature string
		Unread, Drafts                    int
		Cannot                            string `json:"cannot_send"`
		Sent                              int    `json:"sent_today"`
		Limit                             int    `json:"daily_limit"`
	}
	if len(in) > 0 {
		raw, err := c.call(e, http.MethodPatch, myBox(o), in, &out)
		if err != nil || e.answer(raw) {
			return err
		}
		e.say("%s", or(out.Message, "Saved."))
		return nil
	}
	raw, err := c.get(e, myBox(o), nil, &out)
	if err != nil || e.answer(raw) {
		return err
	}
	t := &table{}
	t.add("Mailbox", out.Address)
	t.add("Name", or(out.Name, "-"))
	t.add("Unread", number(int64(out.Unread)))
	t.add("Drafts", number(int64(out.Drafts)))
	t.add("Sent today", number(int64(out.Sent))+" of "+number(int64(out.Limit))+" of the organization's")
	if out.Cannot != "" {
		t.add("Sending", out.Cannot)
	}
	e.table(t)
	if out.Signature != "" {
		e.print("\nSignature\n%s", out.Signature)
	}
	return nil
}

type mailboxes struct {
	Mailboxes []struct {
		ID, Address, Name, Reader, State, Used, Quota string
		Aliases                                       []string
		Yours                                         bool
	}
}

func boxList(e *env, in *mailboxes, _ []string) error {
	if len(in.Mailboxes) == 0 {
		e.say("No mailbox yet. Add one: ef mail box add ADDRESS")
		return nil
	}
	t := &table{head: []string{"ADDRESS", "NAME", "READER", "STATE", "USED", "ALIASES"}}
	for _, b := range in.Mailboxes {
		who := b.Reader
		if b.Yours {
			who += " (you)"
		}
		t.add(b.Address, or(b.Name, "-"), who, b.State, b.Used+" of "+b.Quota, or(strings.Join(b.Aliases, ", "), "-"))
	}
	e.table(t)
	return nil
}

type mailDomainRow struct {
	Domain, State, Text string
	Mailboxes           int
	CatchAll            string `json:"catch_all"`
}

func mailDomains(e *env, in *struct{ Domains []mailDomainRow }, _ []string) error {
	if len(in.Domains) == 0 {
		e.say("No domain has mail yet. Add one: ef mail domain add DOMAIN")
		return nil
	}
	t := &table{head: []string{"DOMAIN", "STATE", "MAILBOXES", "CATCH-ALL", ""}}
	for _, d := range in.Domains {
		t.add(d.Domain, d.State, strconv.Itoa(d.Mailboxes), or(d.CatchAll, "-"), d.Text)
	}
	e.table(t)
	return nil
}

type mailDomain struct {
	Domain   mailDomainRow
	CanSetUp bool `json:"can_set_up"`
	Records  []struct {
		Type, Name, Value, Problem, Why string
		Priority                        int
		Required, OK                    bool
		Found                           []string
	}
}

func mailDomainShow(e *env, in *mailDomain, _ []string) error {
	e.print("%s: %s", in.Domain.Domain, in.Domain.Text)
	missing := false
	for _, r := range in.Records {
		state := "there"
		if !r.OK {
			state, missing = "missing", true
			if len(r.Found) > 0 {
				state = "different"
			}
			if !r.Required {
				state += ", recommended"
			}
		}
		value := r.Value
		if r.Priority > 0 {
			value = strconv.Itoa(r.Priority) + " " + value
		}
		e.print("\n%s  %s  (%s)\n  %s", r.Type, r.Name, state, value)
		if !r.OK {
			for _, f := range r.Found {
				e.print("  now: %s", f)
			}
			if t := or(r.Problem, r.Why); t != "" {
				e.print("  %s", t)
			}
		}
	}
	if missing && in.CanSetUp {
		e.say("\nEdgefort can add them: ef mail domain setup %s", in.Domain.Domain)
	}
	return nil
}
