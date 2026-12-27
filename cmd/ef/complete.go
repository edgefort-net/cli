package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Tab completion. "ef completion zsh" prints a small script for the shell; at every Tab it runs "ef __complete" with
// the words of the line, each behind a "=" so that none is empty or looks like an option. The answer is one choice a
// line, "value<tab>what it is", or what the shell completes by itself (":files", ":dirs"), or a word to the person
// (":say<tab>text"). So the scripts know no command, and an update of ef needs nothing new in the shell.

var completionCommand = command{Name: "completion", Args: "<bash | fish | powershell | zsh>", Short: "print what makes the Tab key complete ef in a shell", Min: 1, Max: 1,
	Run: completionRun,
	Help: `
The installer has done this already for zsh, bash and fish: open a new terminal and press Tab after ef.

By hand, in the shell's profile:
  zsh         source <(ef completion zsh)        in ~/.zshrc, as the last line
  bash        eval "$(ef completion bash)"       in ~/.bashrc, on a Mac in ~/.bash_profile
  fish        ef completion fish | source        in ~/.config/fish/config.fish
  powershell  ef completion powershell | Out-String | Invoke-Expression    in the file $PROFILE names`}

type choice struct{ Value, About string }

const (
	askFiles = ":files"
	askDirs  = ":dirs"
	say      = ":say"
)

var (
	optionLine = regexp.MustCompile(`(?m)^  (--[a-z-]+)(?: ([^ ]+))? {2,}(.+)$`)
	argName    = regexp.MustCompile(`[<\[]([^>\]]+)[>\]]`)
)

// completeRun answers one Tab.
func (e *env) completeRun(words []string) int {
	for i, w := range words {
		words[i] = strings.TrimPrefix(w, "=")
	}
	if len(words) == 0 {
		words = []string{""}
	}
	for _, c := range e.complete(words[:len(words)-1], words[len(words)-1]) {
		fmt.Fprintf(e.out, "%s\t%s\n", oneLine(c.Value), oneLine(c.About))
	}
	return 0
}

func oneLine(s string) string { return clean(strings.Join(strings.Fields(s), " ")) }

// complete lists what can stand in place of the word cur after the words before it.
func (e *env) complete(before []string, cur string) []choice {
	helping := len(before) > 0 && before[0] == "help"
	if helping {
		before = before[1:]
	}
	c, rest, ok := find(before)
	if !ok || c.Name == "help" {
		return commandChoices(before, helping)
	}
	if helping {
		return commandChoices(before, helping)
	}
	fl, opts := e.flags(c)
	o, _ := opts.(*options)
	var args []string
	waiting := "" // the option whose value comes now
	for i := 0; i < len(rest); i++ {
		w := rest[i]
		if w == "--" {
			args, waiting = append(args, rest[i+1:]...), ""
			break
		}
		name, _, whole := strings.Cut(strings.TrimLeft(w, "-"), "=")
		f := fl.Lookup(name)
		switch {
		case !strings.HasPrefix(w, "-") || w == "-":
			args = append(args, w)
		case whole || f == nil || boolean(f):
		case i == len(rest)-1:
			waiting = name
		default:
			i++
			_ = f.Value.Set(rest[i])
		}
	}
	if waiting != "" {
		return e.optionValues(c, waiting, args, o)
	}
	var out []choice
	if !strings.HasPrefix(cur, "-") {
		if len(rest) == 0 { // "account rename" beside "account", "team invite resend" beside "team invite"
			out = commandChoices(before, false)
		}
		if names := argNames(c.Args); len(names) > 0 && len(args) != c.Max {
			if got := e.argValues(names[min(len(args), len(names)-1)], args, o); got != nil {
				return append(out, got...)
			}
		}
		if len(args) < c.Min {
			return out // something of the person's own, such as an address to check
		}
	}
	for _, m := range optionLine.FindAllStringSubmatch(c.Help+usage(), -1) {
		given := slices.ContainsFunc(rest, func(w string) bool { return w == m[1] || strings.HasPrefix(w, m[1]+"=") })
		if m[1] == "--kind" {
			m[3] = "what kind of check"
		}
		if (!given || m[1] == "--remove" || strings.HasSuffix(m[2], "...")) && !slices.ContainsFunc(out, func(c choice) bool { return c.Value == m[1] }) {
			out = append(out, choice{m[1], about(m[3])})
		}
	}
	return out
}

// about is the first part of an explanation: the list is no place for all of it.
func about(s string) string {
	s, _, _ = strings.Cut(s, "; ")
	s, _, _ = strings.Cut(s, ". ")
	return s
}

func boolean(f *flag.Flag) bool {
	b, ok := f.Value.(interface{ IsBoolFlag() bool })
	return ok && b.IsBoolFlag()
}

// commandChoices are the words that can come next: the first ones, or those after "pages" or "pages domain".
func commandChoices(before []string, helping bool) []choice {
	var out []choice
	inside := map[string]bool{} // words that are no command themselves: they say which commands they hold
	head := strings.Join(append(slices.Clone(before), ""), " ")
	for _, g := range groups() {
		for _, c := range g.Commands {
			left, ok := strings.CutPrefix(c.Name, head)
			if !ok {
				continue
			}
			word, more, deeper := strings.Cut(left, " ")
			more, _, _ = strings.Cut(more, " ")
			i := slices.IndexFunc(out, func(c choice) bool { return c.Value == word })
			switch {
			case !deeper:
				out = append(out, choice{word, c.Short})
			case i < 0 && len(before) == 0:
				out = append(out, choice{word, or(g.About, more)})
			case i < 0:
				inside[word] = true
				out = append(out, choice{word, more})
			case inside[word]:
				out[i].About += ", " + more
			}
		}
	}
	if len(before) == 0 && !helping {
		out = append(out, choice{"help", "show every command, or one command's options"})
	}
	return out
}

// kinds are the things of the organization the Tab key can name: where the app lists them, the field that names one, and
// those that say more about it.
var kinds = map[string]struct {
	what, path, list, name string
	about                  []string
}{
	"site":        {"sites", "/api/v1/pages/sites", "sites", "name", []string{"url"}},
	"monitor":     {"monitors", "/api/v1/monitors", "monitors", "name", []string{"state", "target"}},
	"website":     {"websites", "/api/v1/analytics/sites", "sites", "name", []string{"url"}},
	"channel":     {"channels", "/api/v1/monitor/channels", "channels", "name", []string{"kind", "to"}},
	"status-page": {"status pages", "/api/v1/monitor/status-pages", "status_pages", "title", []string{"url"}},
	"window":      {"maintenance windows", "/api/v1/monitor/maintenance", "maintenance", "name", []string{"when"}},
	"incident":    {"incidents", "/api/v1/incidents", "incidents", "id", []string{"monitor", "cause"}},
	"key":         {"API keys", "/api/v1/ai/keys", "keys", "name", []string{"state", "key"}},
	"provider":    {"providers", "/api/v1/ai/providers", "providers", "name", []string{"type", "model"}},
	"mail-domain": {"mail domains", "/api/v1/mail/domains", "domains", "domain", []string{"text"}},
	"box":         {"mailboxes", "/api/v1/mail/mailboxes", "mailboxes", "address", []string{"name", "reader"}},
	"member":      {"members", "/api/v1/team", "members", "email", []string{"name", "role"}},
	"invite":      {"invites", "/api/v1/team", "invites", "email", []string{"role"}},
	"message":     {"messages", "/api/v1/messages", "messages", "id", []string{"subject", "state"}},
	"domain":      {"domains", "/api/v1/pages/sites/{}", "domains", "domain", []string{"text"}},
	"token":       {"deploy tokens", "/api/v1/pages/sites/{}/tokens", "tokens", "name", []string{"by"}},
}

// wordsOf are the choices for arguments whose choices would make the line too long.
var wordsOf = map[string]string{
	"kind": "email | slack | discord | teams | googlechat | webhook | telegram | pushover",
	"type": "anthropic | openai | gemini | compatible | bedrock | demo",
}

// argValues are the choices for an argument by the name it has in the help; nil: there is nothing to say.
func (e *env) argValues(name string, args []string, o *options) []choice {
	switch name {
	case "version":
		return e.versions(args)
	case "folder":
		return []choice{{askDirs, ""}}
	case "folder | file.zip | file", "path":
		return []choice{{askFiles, ""}}
	case "page":
		var out []choice
		for _, p := range openPages {
			out = append(out, choice{p.name, p.about})
		}
		return out
	case "mail":
		return e.mails(o)
	case "alias":
		return e.aliases(args)
	}
	if words := strings.Split(or(wordsOf[name], name), " | "); len(words) > 1 {
		var out []choice
		for _, w := range words {
			out = append(out, choice{w, ""})
		}
		return out
	}
	k, ok := kinds[name]
	if !ok {
		return nil
	}
	keep := k.what
	if strings.Contains(k.path, "{}") {
		if len(args) == 0 {
			return nil
		}
		keep, k.path = "", strings.Replace(k.path, "{}", url.PathEscape(bare("site", args[0])), 1)
	}
	var in map[string]any
	if out := e.ask(keep, k.path, &in); out != nil {
		return out
	}
	rows, _ := in[k.list].([]any)
	out := []choice{}
	for _, r := range rows {
		row, _ := r.(map[string]any)
		value, _ := row[k.name].(string)
		var about []string
		for _, f := range k.about {
			if s, _ := row[f].(string); s != "" {
				about = append(about, s)
			}
		}
		text := strings.TrimPrefix(strings.Join(about, ", "), "https://")
		if text == value {
			text = ""
		}
		if value != "" && !slices.Contains(args, value) {
			out = append(out, choice{value, text})
		}
	}
	if len(out) == 0 && len(rows) == 0 {
		return []choice{{say, "There are no " + k.what + " yet."}}
	}
	return out
}

func (e *env) optionValues(c command, option string, args []string, o *options) []choice {
	if option == "profile" {
		var out []choice
		if p, err := loginFile(""); err == nil {
			files, _ := filepath.Glob(filepath.Join(filepath.Dir(p), "*.json"))
			for _, f := range files {
				out = append(out, choice{strings.TrimSuffix(filepath.Base(f), ".json"), ""})
			}
		}
		return out
	}
	var out []choice
	for _, m := range optionLine.FindAllStringSubmatch(c.Help, -1) {
		if m[1] != "--"+option || m[2] == "" {
			continue
		}
		value := strings.TrimSuffix(m[2], "...")
		switch {
		case option == "version":
			return e.versions(args)
		case option == "record":
			return []choice{{"A", ""}, {"AAAA", ""}, {"CNAME", ""}, {"MX", ""}, {"NS", ""}, {"TXT", ""}}
		case option == "box" || option == "site":
			return e.argValues(option, nil, nil)
		case strings.Contains(value, "|"):
			return e.argValues(strings.ReplaceAll(value, "|", " | "), nil, nil)
		case value == strings.ToLower(value): // "--kind http": the value itself
			out = append(out, choice{value, about(m[3])})
		default:
			return e.argValues(strings.ToLower(value), nil, nil)
		}
	}
	return out
}

// mails are the conversations of the inbox, by what stands in them: nobody knows their ids.
func (e *env) mails(o *options) []choice {
	var in mailRows
	if out := e.ask("", myBox(o)+"/folders/inbox", &in); out != nil {
		return out
	}
	out := []choice{}
	for _, m := range in.Mail {
		out = append(out, choice{m.ID, m.Who + ": " + m.Subject})
	}
	if len(out) == 0 {
		return []choice{{say, "The inbox is empty. \"ef mail list\" shows the ids of the other folders."}}
	}
	return out
}

func (e *env) aliases(args []string) []choice {
	var in mailboxes
	if len(args) == 0 {
		return nil
	}
	if out := e.ask("mailboxes", "/api/v1/mail/mailboxes", &in); out != nil {
		return out
	}
	out := []choice{}
	for _, b := range in.Mailboxes {
		if strings.EqualFold(b.Address, args[0]) {
			for _, a := range b.Aliases {
				out = append(out, choice{a, ""})
			}
		}
	}
	return out
}

func (e *env) versions(args []string) []choice {
	if len(args) == 0 {
		return nil
	}
	var in struct {
		Versions []struct {
			ID, By  string
			Live    bool
			Created *time.Time
			Files   int
		}
	}
	if out := e.ask("", sitePath(args[0]), &in); out != nil {
		return out
	}
	var out []choice
	for _, v := range in.Versions {
		text := fmt.Sprintf("%s, %d %s", at(v.Created), v.Files, plural(v.Files, "file", "files"))
		if v.Live {
			text += ", live"
		}
		out = append(out, choice{v.ID, text})
	}
	return out
}

const (
	askFor  = 8 * time.Second // nobody waits longer for a Tab
	keepFor = time.Minute
)

// ask gets an answer of the app, or the one of a moment ago when it has a name to keep it by. What it returns is for
// the person instead of the choices.
func (e *env) ask(keep, p string, out any) []choice {
	c, err := e.client()
	if err != nil {
		return []choice{{say, "Sign in to choose from your own: " + loginCommand(e.profile)}}
	}
	file := ""
	if keep != "" {
		file = filepath.Join(cacheDir(c.login), strings.TrimSuffix(filepath.Base(c.login.file), ".json")+"-"+keep+".json")
		if st, err := os.Stat(file); err == nil && time.Since(st.ModTime()) < keepFor {
			if raw, err := os.ReadFile(file); err == nil && json.Unmarshal(raw, out) == nil {
				return nil
			}
		}
	}
	ctx, stop := context.WithTimeout(e, askFor)
	defer stop()
	raw, err := c.call(ctx, "GET", p, nil, out, true)
	if errors.Is(err, context.DeadlineExceeded) {
		return []choice{{say, "Edgefort did not answer in time. Press Tab again."}}
	}
	if err != nil {
		return []choice{{say, err.Error()}}
	}
	if file != "" && os.MkdirAll(filepath.Dir(file), 0o700) == nil {
		_ = os.WriteFile(file, raw, 0o600)
	}
	return nil
}

// cacheDir holds the names the Tab key asked for; what changes something in Edgefort deletes it.
func cacheDir(l *login) string { return filepath.Join(filepath.Dir(filepath.Dir(l.file)), "cache") }

func completionRun(e *env, args []string, _ any) error {
	exe, err := self()
	if err != nil {
		return err
	}
	var script, quoted string
	switch args[0] {
	case "zsh":
		script, quoted = zshScript, "'"+strings.ReplaceAll(exe, "'", `'\''`)+"'"
	case "bash":
		script, quoted = bashScript, "'"+strings.ReplaceAll(exe, "'", `'\''`)+"'"
	case "fish":
		script, quoted = fishScript, "'"+strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(exe)+"'"
	case "powershell":
		script, quoted = powershellScript, "'"+strings.ReplaceAll(exe, "'", "''")+"'"
	default:
		return usagef("ef completes in bash, fish, powershell and zsh, not in %q", args[0])
	}
	fmt.Fprint(e.out, strings.ReplaceAll(strings.TrimPrefix(script, "\n"), "@EF@", quoted))
	return nil
}

const zshScript = `
` + installMark + `: what the Tab key shows. Written by "ef completion zsh".
_ef() {
  local -a choices
  local line value about files
  (( CURRENT > 3 )) && [[ $PREFIX != -* ]] && zle -R 'Asking Edgefort...'
  for line in "${(@f)$(@EF@ __complete "${(@)${(@Q)words[2,CURRENT-1]}/#/=}" "=${(Q)PREFIX}" 2>/dev/null)}"; do
    value=${line%%$'\t'*} about=${line#*$'\t'}
    case $value in
      '') ;;
      :files) files=1 ;;
      :dirs) files=2 ;;
      :say) _message -r "$about" ;;
      *) choices+=("${value//:/\\:}${about:+:$about}") ;;
    esac
  done
  if [[ $files = 1 ]]; then _files; return; fi
  if [[ $files = 2 ]]; then _files -/; return; fi
  (( $#choices )) && _describe -V 'ef' choices
}
if (( ! $+functions[compdef] )); then autoload -Uz compinit && compinit -i; fi
compdef _ef ef
`

const bashScript = `
` + installMark + `: what the Tab key shows. Written by "ef completion bash".
_ef() {
  local cur=${COMP_WORDS[COMP_CWORD]} line value i n=0 wide=0 files= IFS=$' \t\n'
  local -a before values about
  cur=${cur//\\/}
  for ((i = 1; i < COMP_CWORD; i++)); do before+=("=${COMP_WORDS[i]//\\/}"); done
  COMPREPLY=()
  while IFS= read -r line; do
    value=${line%%$'\t'*}
    case $value in
      '' | :say) continue ;;
      :files) files=-f; continue ;;
      :dirs) files=-d; continue ;;
    esac
    [[ $value == "$cur"* ]] || continue
    values[n]=$value about[n]=${line#*$'\t'}
    ((${#value} > wide)) && wide=${#value}
    n=$((n + 1))
  done < <(@EF@ __complete "${before[@]}" "=$cur" 2>/dev/null)
  if [ -n "$files" ]; then
    type compopt >/dev/null 2>&1 && compopt -o filenames
    while IFS= read -r line; do COMPREPLY+=("$line"); done < <(compgen $files -- "$cur")
    return
  fi
  for ((i = 0; i < n; i++)); do
    # a list on the screen has room for what each is; what goes into the line is the value alone
    if ((n > 1)) && [[ ${COMP_TYPE:-0} == 9 || ${COMP_TYPE:-0} == 63 || ${COMP_TYPE:-0} == 33 || ${COMP_TYPE:-0} == 64 ]] && [ -n "${about[i]}" ]; then
      printf -v line '%-*s  (%s)' "$wide" "${values[i]}" "${about[i]}"
      COMPREPLY+=("${line:0:${COLUMNS:-80}-2}")
    else
      printf -v line %q "${values[i]}"
      COMPREPLY+=("$line")
    fi
  done
}
complete -o nosort -F _ef ef 2>/dev/null || complete -F _ef ef
`

const fishScript = `
` + installMark + `: what the Tab key shows. Written by "ef completion fish".
function __ef_complete
    set -l words (commandline -opc)
    set -l cur (commandline -ct | string collect --allow-empty)
    set -l before
    for w in $words[2..-1]
        set -a before "=$w"
    end
    for line in (@EF@ __complete $before "=$cur" 2>/dev/null)
        switch $line
            case ':files*'
                __fish_complete_path "$cur"
            case ':dirs*'
                __fish_complete_directories "$cur" ''
            case ':say*'
            case '*'
                echo $line
        end
    end
end
complete -c ef -e
complete -c ef -k -f -a '(__ef_complete)'
`

const powershellScript = `
` + installMark + `: what the Tab key shows. Written by "ef completion powershell".
Register-ArgumentCompleter -Native -CommandName ef -ScriptBlock {
  param($cur, $line, $at)
  $words = @()
  foreach ($w in @($line.CommandElements | Select-Object -Skip 1)) {
    if ($w.Extent.EndOffset -lt $at) { $words += '=' + $(if ($w.Value -is [string]) { $w.Value } else { $w.Extent.Text }) }
  }
  $start = $cur.Trim("'", '"')
  $words += "=$start"
  foreach ($row in @(& @EF@ __complete $words 2>$null)) {
    $value, $about = $row -split [char]9, 2
    if ($value.StartsWith(':') -or -not $value.StartsWith($start, [StringComparison]::OrdinalIgnoreCase)) { continue }
    $text = if ($value -match '^[\w.:/-]+$') { $value } else { "'" + $value.Replace("'", "''") + "'" }
    [Management.Automation.CompletionResult]::new($text, $value, 'ParameterValue', $(if ($about) { $about } else { $value }))
  }
}
`
