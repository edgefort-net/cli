package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

// colorful tells whether colors belong in the output: only on a terminal, and not when the person said no.
func colorful(f *os.File) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" || runtime.GOOS == "windows" && os.Getenv("WT_SESSION") == "" {
		return false
	}
	return terminal(f)
}

func terminal(f *os.File) bool {
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

// table lines up its columns; the last one may be as long as it is.
type table struct {
	head []string
	rows [][]string
}

func (t *table) add(cells ...string) { t.rows = append(t.rows, cells) }

// stateColor is the color of a word that says how something is.
var stateColor = map[string]string{"live": "32", "up": "32", "down": "31", "taken down": "31", "held": "33", "hold": "33", "paused": "33", "setup": "33",
	"waiting": "33", "maintenance": "36", "open": "31"}

func (t *table) write(w io.Writer, color bool) {
	all := t.rows
	if t.head != nil {
		all = append([][]string{t.head}, all...)
	}
	var width []int
	for _, r := range all {
		for i, c := range r {
			c = clean(c)
			if strings.Contains(c, "\n") { // a row stays one line
				c = strings.Join(strings.Fields(c), " ")
			}
			r[i] = c
			if i == len(width) {
				width = append(width, 0)
			}
			width[i] = max(width[i], utf8.RuneCountInString(c))
		}
	}
	for n, r := range all {
		var b strings.Builder
		for i, c := range r {
			shown := c
			if color && n == 0 && t.head != nil {
				shown = "\x1b[2m" + c + "\x1b[0m"
			} else if k := stateColor[c]; color && k != "" {
				shown = "\x1b[" + k + "m" + c + "\x1b[0m"
			}
			b.WriteString(shown)
			if i < len(r)-1 {
				b.WriteString(strings.Repeat(" ", width[i]-utf8.RuneCountInString(c)+2))
			}
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
}

func (e *env) table(t *table) { t.write(e.out, e.color) }

// answer prints what the app answered as JSON, laid out for reading; it tells whether that is what was asked for.
func (e *env) answer(raw []byte) bool {
	if !e.json {
		return false
	}
	var b bytes.Buffer
	if json.Indent(&b, bytes.TrimSpace(raw), "", "  ") != nil {
		b.Reset()
		b.Write(raw)
	}
	fmt.Fprintln(e.out, b.String())
	return true
}

// at is a time on this computer's clock.
func at(t *time.Time) string {
	if t == nil {
		return "-"
	}
	return t.Local().Format("2006-01-02 15:04")
}

// lasted is how long something took, in its two largest units.
func lasted(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %ds", int(d.Minutes()), int(d.Seconds())%60)
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	}
	return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
}

// every writes seconds as --every takes them.
func every(sec int) string {
	for _, u := range units {
		if sec >= u.sec && sec%u.sec == 0 {
			return fmt.Sprintf("%d%s", sec/u.sec, u.name)
		}
	}
	return fmt.Sprintf("%ds", sec)
}

var units = []struct {
	name string
	sec  int
}{{"d", 86400}, {"h", 3600}, {"m", 60}, {"s", 1}}

// seconds reads a time such as 5m, 1h or 7d.
func seconds(s string) (int, error) {
	for _, u := range units {
		var n int
		if num, ok := strings.CutSuffix(s, u.name); ok {
			if _, err := fmt.Sscanf(num, "%d", &n); err == nil && fmt.Sprint(n) == num && n > 0 && n <= 100*86400 {
				return n * u.sec, nil
			}
		}
	}
	return 0, usagef("%q is not a time; write it as 5m, 1h or 7d", s)
}

func number(n int64) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func or(s, empty string) string {
	if s == "" {
		return empty
	}
	return s
}

// clean keeps what the app sends from steering the terminal: names and causes may come from a checked site.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' || r >= 0x7f && r < 0xa0 || r >= 0x200b && r <= 0x200f || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return -1
		}
		return r
	}, s)
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

func size(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(b)/(1<<10))
	}
	return fmt.Sprintf("%d bytes", b)
}
