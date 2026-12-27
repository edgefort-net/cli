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

// command is one thing ef can do. Its name may have two words: "pages list".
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
}

func (e *env) say(format string, a ...any) { fmt.Fprintln(e.err, clean(fmt.Sprintf(format, a...))) }

func (e *env) print(format string, a ...any) { fmt.Fprintln(e.out, clean(fmt.Sprintf(format, a...))) }

// errUsage is a mistake in how the command was written: exit code 2.
type errUsage string

func (e errUsage) Error() string { return string(e) }

func usagef(format string, a ...any) error { return errUsage(fmt.Sprintf(format, a...)) }

type group struct {
	Title    string
	Commands []command
}

// groups are the commands as the help lists them. It is a function, as the help is one of them.
func groups() []group {
	return []group{
		{"Your account", accountCommands},
		{"Pages", pagesCommands},
		{"Monitor", monitorCommands},
		{"Analytics", analyticsCommands},
		{"AI Gateway", aiCommands},
	}
}

func usage() string {
	var b strings.Builder
	b.WriteString("ef: work with Edgefort from a terminal.\n\nUsage: ef <command> [options]\n")
	width := 0
	for _, g := range groups() {
		for _, c := range g.Commands {
			width = max(width, len(c.Name+" "+c.Args))
		}
	}
	for _, g := range groups() {
		fmt.Fprintf(&b, "\n%s\n", g.Title)
		for _, c := range g.Commands {
			fmt.Fprintf(&b, "  %-*s  %s\n", width, strings.TrimSpace(c.Name+" "+c.Args), c.Short)
		}
	}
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

// find looks up a command by the first one or two words.
func find(args []string) (command, []string, bool) {
	for n := min(2, len(args)); n > 0; n-- {
		name := strings.Join(args[:n], " ")
		for _, g := range groups() {
			if i := slices.IndexFunc(g.Commands, func(c command) bool { return c.Name == name }); i >= 0 {
				return g.Commands[i], args[n:], true
			}
		}
	}
	return command{}, nil, false
}

func main() {
	if bi, ok := debug.ReadBuildInfo(); ok && version == "dev" && strings.HasPrefix(bi.Main.Version, "v") {
		version = strings.TrimPrefix(bi.Main.Version, "v") // go install ...@vX.Y.Z
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	e := &env{Context: ctx, out: os.Stdout, err: os.Stderr, in: os.Stdin, color: colorful(os.Stdout), term: terminal(os.Stdout), live: newLive(os.Stderr)}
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

// some answers a first word that is only the start of commands ("ef pages") or none at all.
func (e *env) some(args []string) int {
	for _, g := range groups() {
		if !slices.ContainsFunc(g.Commands, func(c command) bool { return strings.HasPrefix(c.Name, args[0]+" ") }) {
			continue
		}
		if len(args) > 1 && args[1] != "--help" && args[1] != "-h" && args[1] != "help" {
			e.say("ef: there is no command \"%s %s\"\n", args[0], args[1])
		}
		t := table{}
		for _, c := range g.Commands {
			t.add("ef "+strings.TrimSpace(c.Name+" "+c.Args), c.Short)
		}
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
