package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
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
		return nil
	}
	fl, _ := e.flags(c)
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
		return e.optionValues(c, waiting, args)
	}
	if !strings.HasPrefix(cur, "-") {
		if names := argName.FindAllStringSubmatch(c.Args, -1); len(args) < len(names) && len(args) != c.Max {
			if out := e.argValues(names[len(args)][1], args); out != nil {
				return out
			}
		}
		if len(args) < c.Min {
			return nil // something of the person's own, such as an address to check
		}
	}
	var out []choice
	for _, m := range optionLine.FindAllStringSubmatch(c.Help+usage(), -1) {
		given := slices.ContainsFunc(rest, func(w string) bool { return w == m[1] || strings.HasPrefix(w, m[1]+"=") })
		if m[1] == "--kind" {
			m[3] = "what kind of check"
		}
		if (!given || m[1] == "--remove") && !slices.ContainsFunc(out, func(c choice) bool { return c.Value == m[1] }) {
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

// commandChoices are the first words, or the second ones after a first ("pages").
func commandChoices(before []string, helping bool) []choice {
	if len(before) > 1 {
		return nil
	}
	var out []choice
	for _, g := range groups() {
		for _, c := range g.Commands {
			first, second, two := strings.Cut(c.Name, " ")
			switch {
			case len(before) == 1 && two && first == before[0]:
				out = append(out, choice{second, c.Short})
			case len(before) == 1:
			case !two:
				out = append(out, choice{first, c.Short})
			case out[len(out)-1].Value == first:
				out[len(out)-1].About += ", " + second
			default:
				out = append(out, choice{first, g.Title + ": " + second})
			}
		}
	}
	if len(before) == 0 && !helping {
		out = append(out, choice{"help", "show every command, or one command's options"})
	}
	return out
}

// argValues are the choices for an argument by the name it has in the help; nil: there is nothing to say.
func (e *env) argValues(name string, args []string) []choice {
	switch name {
	case "site":
		return e.names("sites", "/api/v1/pages/sites")
	case "monitor":
		return e.names("monitors", "/api/v1/monitors")
	case "website":
		return e.names("websites", "/api/v1/analytics/sites")
	case "version":
		return e.versions(args)
	case "folder":
		return []choice{{askDirs, ""}}
	case "folder | file.zip | file":
		return []choice{{askFiles, ""}}
	case "bash | fish | powershell | zsh":
		return []choice{{"bash", ""}, {"fish", ""}, {"powershell", ""}, {"zsh", ""}}
	}
	return nil
}

func (e *env) optionValues(c command, option string, args []string) []choice {
	switch option {
	case "site":
		return e.names("sites", "/api/v1/pages/sites")
	case "version":
		return e.versions(args)
	case "record":
		return []choice{{"A", ""}, {"AAAA", ""}, {"CNAME", ""}, {"MX", ""}, {"NS", ""}, {"TXT", ""}}
	case "profile":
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
		if m[1] == "--"+option && m[2] != "" && m[2] == strings.ToLower(m[2]) { // "--kind http": the value itself
			out = append(out, choice{m[2], about(m[3])})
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

func (e *env) names(what, p string) []choice {
	type row struct {
		Name, URL, State, Target string
	}
	var in struct{ Sites, Monitors []row }
	if out := e.ask(what, p, &in); out != nil {
		return out
	}
	out := []choice{}
	for _, r := range append(in.Sites, in.Monitors...) {
		text := or(strings.TrimPrefix(r.URL, "https://"), r.Target)
		if what == "monitors" {
			text = strings.TrimSuffix(r.State+", "+text, ", ")
		}
		if text == r.Name {
			text = ""
		}
		out = append(out, choice{r.Name, text})
	}
	if len(out) == 0 {
		return []choice{{say, "There are no " + what + " yet."}}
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
