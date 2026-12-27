// Command ef works with Edgefort from a terminal: publish sites, check monitors, see visitors and AI usage
// (docs/ef.md). A person signs in with "ef login"; a pipeline publishes with a deploy token in EDGEFORT_TOKEN.
//
//	ef login
//	ef deploy ./dist --site my-shop
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"runtime/debug"
	"slices"
	"strings"
)

var version = "dev" // set at build time from VERSION or the release tag

const defaultApp = "https://app.edgefort.net"

// command is one thing ef can do. Its name has up to three words: "pages domain add".
type command struct {
	Name, Args, Short string
	Help              string // more lines for its own help: options and examples
	Min, Max          int    // how many arguments it takes; Max -1: any number
	Flags             func(*flag.FlagSet) any
	Run               func(*env, []string, any) error
}

// env is what every command gets: where it writes, and the options they all have.
type env struct {
	context.Context
	out, err io.Writer
	in       io.Reader
	json     bool
	profile  string
	color    bool
	live     *live // what ef is waiting for, on a terminal
	term     bool  // out is a terminal
	asks     bool  // a person is there to answer
}

func (e *env) say(format string, a ...any) { fmt.Fprintln(e.err, clean(fmt.Sprintf(format, a...))) }

func (e *env) print(format string, a ...any) { fmt.Fprintln(e.out, clean(fmt.Sprintf(format, a...))) }

// errUsage is a mistake in how the command was written: exit code 2.
type errUsage string

func (e errUsage) Error() string { return string(e) }

func usagef(format string, a ...any) error { return errUsage(fmt.Sprintf(format, a...)) }

// group is a part of the help. One with a Word is a module: the help shows it in one line, and "ef <word>" the rest.
type group struct {
	Title, Word, About string
	Commands           []command
}

// groups are the commands as the help lists them. It is a function, as the help is one of them.
func groups() []group {
	return []group{
		{"Your account", "", "", accountCommands},
		{"Pages", "pages", "your sites: their versions, files, domains, password and deploy tokens", pagesCommands},
		{"Monitor", "monitor", "monitors, incidents, alert channels, status pages and maintenance", monitorCommands},
		{"Analytics", "analytics", "the visitors of your sites and websites", analyticsCommands},
		{"AI Gateway", "ai", "usage and requests, API keys, providers and auto routing", aiCommands},
		{"Mail", "mail", "your mail, and the organization's mailboxes and domains", mailCommands},
		{"Organization", "team", "members, invites, the AI assistant and data exports", teamCommands},
		{"Support", "message", "your messages with Edgefort support", messageCommands},
	}
}

func usage() string {
	var b strings.Builder
	b.WriteString("ef: work with Edgefort from a terminal.\n\nUsage: ef <command> [options]\n\n")
	t, m := table{}, table{}
	for _, g := range groups() {
		for _, c := range g.Commands {
			if g.Word == "" && !strings.Contains(c.Name, " ") || c.Name == "deploy" {
				t.add("  "+strings.TrimSpace(c.Name+" "+c.Args), c.Short)
			}
		}
		if g.Word != "" {
			m.add("  "+g.Word, g.About)
		}
	}
	t.write(&b, false)
	b.WriteString("\nEach of these has commands of its own; \"ef pages\" lists them\n")
	m.write(&b, false)
	b.WriteString(`
Options for every command
  --json            print the answer as JSON
  --profile NAME    use another login (also EDGEFORT_PROFILE)
  --help            show the command's own options

In a pipeline, set EDGEFORT_TOKEN to a site's deploy token and run "ef deploy"; no login is needed.
`)
	return b.String()
}

func (c command) usage() string {
	out := "Usage: ef " + strings.TrimSpace(c.Name+" "+c.Args) + "\n\n" + strings.ToUpper(c.Short[:1]) + c.Short[1:] + ".\n"
	if c.Help != "" {
		out += "\n" + strings.Trim(c.Help, "\n") + "\n"
	}
	return out
}

// find looks up a command by its first words, up to three.
func find(args []string) (command, []string, bool) {
	for n := min(3, len(args)); n > 0; n-- {
		for _, name := range alike(args[:n]) {
			for _, g := range groups() {
				if i := slices.IndexFunc(g.Commands, func(c command) bool { return c.Name == name }); i >= 0 {
					return g.Commands[i], args[n:], true
				}
			}
		}
	}
	return command{}, nil, false
}

var sameWords = [][]string{{"delete", "remove", "revoke", "rm"}, {"add", "create", "new"}, {"list", "ls"}, {"rename", "name"}}

// alike is the name in these words, and with another word for the same: nobody has to know which of them ef uses.
func alike(words []string) []string {
	out := []string{strings.Join(words, " ")}
	if len(words) < 2 {
		return out
	}
	head, last := strings.Join(words[:len(words)-1], " "), words[len(words)-1]
	for _, same := range sameWords {
		if slices.Contains(same, last) {
			for _, w := range same {
				out = append(out, head+" "+w)
			}
		}
	}
	return out
}

func main() {
	if bi, ok := debug.ReadBuildInfo(); ok && version == "dev" && strings.HasPrefix(bi.Main.Version, "v") {
		version = strings.TrimPrefix(bi.Main.Version, "v") // go install ...@vX.Y.Z
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	e := &env{Context: ctx, out: os.Stdout, err: os.Stderr, in: os.Stdin, color: colorful(os.Stdout), term: terminal(os.Stdout), live: newLive(os.Stderr),
		asks: terminal(os.Stdin) && terminal(os.Stderr)}
	if e.live != nil {
		e.err = e.live
	}
	os.Exit(e.main(os.Args[1:]))
}

// main runs one command line and returns the exit code: 0 done, 1 it failed, 2 the command line is wrong, 130 stopped.
func (e *env) main(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(e.err, usage())
		return 2
	}
	switch args[0] {
	case "__complete":
		e.live, e.err = nil, io.Discard
		return e.completeRun(slices.Clone(args[1:]))
	case "version", "--version", "-v":
		e.print("ef %s", version)
		return 0
	case "help", "--help", "-h":
		if c, _, ok := find(args[1:]); ok {
			fmt.Fprint(e.out, c.usage())
			return 0
		}
		if len(args) > 1 {
			return e.some(args[1:])
		}
		fmt.Fprint(e.out, usage())
		return 0
	}
	c, rest, ok := find(args)
	if !ok {
		return e.some(args)
	}
	fl, opts := e.flags(c)
	args, err := parse(fl, rest)
	switch {
	case errors.Is(err, flag.ErrHelp):
		fmt.Fprint(e.out, c.usage())
		return 0
	case err != nil:
		e.say("ef: %s\n\n%s", strings.Replace(err.Error(), "flag provided but not defined: -", "there is no option --", 1), strings.TrimSpace(c.usage()))
		return 2
	case len(args) < c.Min, c.Max >= 0 && len(args) > c.Max:
		e.say("ef: %s\n\n%s", count(c, len(args)), strings.TrimSpace(c.usage()))
		return 2
	}
	if e.json {
		e.live = nil
	}
	if o, ok := opts.(*deployOptions); !ok || !o.quiet {
		defer e.lookForNew(c.Name)()
	}
	if err := c.Run(e, args, opts); err != nil {
		if errors.Is(e.Err(), context.Canceled) { // Ctrl-C
			e.say("ef: stopped")
			return 130
		}
		if err == errSaid {
			return 1
		}
		e.say("ef: %s", err)
		var wrong errUsage
		if errors.As(err, &wrong) {
			return 2
		}
		return 1
	}
	return 0
}

// flags are the options of a command, with those every command has.
func (e *env) flags(c command) (*flag.FlagSet, any) {
	fl := flag.NewFlagSet(c.Name, flag.ContinueOnError)
	fl.SetOutput(io.Discard)
	fl.BoolVar(&e.json, "json", false, "")
	fl.StringVar(&e.profile, "profile", os.Getenv("EDGEFORT_PROFILE"), "")
	if c.Flags == nil {
		return fl, nil
	}
	return fl, c.Flags(fl)
}

// some answers the first words of commands ("ef pages", "ef pages domain"), and words that are no command at all.
func (e *env) some(args []string) int {
	help := len(args) > 1 && slices.Contains([]string{"--help", "-h", "help"}, args[len(args)-1])
	if help {
		args = args[:len(args)-1]
	}
	for n := min(2, len(args)); n > 0; n-- {
		head := strings.Join(args[:n], " ") + " "
		t := table{}
		for _, g := range groups() {
			for _, c := range g.Commands {
				if strings.HasPrefix(c.Name, head) || n == 1 && g.Word == args[0] {
					t.add("ef "+strings.TrimSpace(c.Name+" "+c.Args), c.Short)
				}
			}
		}
		if len(t.rows) == 0 {
			continue
		}
		if len(args) == n {
			t.write(e.out, false)
			return 0
		}
		e.say("ef: there is no command \"%s\"\n", strings.Join(args[:n+1], " "))
		t.write(e.err, false)
		return 2
	}
	e.say("ef: there is no command %q\n\n%s", args[0], usage())
	return 2
}

func count(c command, n int) string {
	if n < c.Min {
		return "something is missing: ef " + c.Name + " " + c.Args
	}
	return "that is one argument too many; put a name with spaces in it in quotes"
}

// parse reads the options wherever they stand; after "--" everything is an argument.
func parse(fl *flag.FlagSet, args []string) (rest []string, err error) {
	for len(args) > 0 {
		if args[0] == "--" {
			return append(rest, args[1:]...), nil
		}
		if err := fl.Parse(args); err != nil {
			return nil, err
		}
		took := len(args) - fl.NArg()
		if took > 0 && args[took-1] == "--" {
			return append(rest, fl.Args()...), nil
		}
		if args = fl.Args(); len(args) > 0 {
			rest = append(rest, args[0])
			args = args[1:]
		}
	}
	return rest, nil
}
