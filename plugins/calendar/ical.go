package main

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
)

// A small iCalendar (RFC 5545) reader: content lines, parameters and nested
// components. It is lenient the way calendar programs are: a line it cannot
// read is skipped, a missing END is closed at the end of the file, and
// names are matched without regard to case. Recurrence rules are expanded
// by recur.go with github.com/teambition/rrule-go.

// prop is one content line: NAME;PARAM=value:VALUE.
type prop struct {
	Name   string
	Params map[string][]string
	Value  string
}

// param is the first value of a parameter, or "".
func (p prop) param(name string) string {
	if v := p.Params[name]; len(v) > 0 {
		return v[0]
	}
	return ""
}

// component is a BEGIN:X ... END:X block.
type component struct {
	Name     string
	Props    []prop
	Children []*component
}

// first is the first property of that name, if any.
func (c *component) first(name string) (prop, bool) {
	for _, p := range c.Props {
		if p.Name == name {
			return p, true
		}
	}
	return prop{}, false
}

func (c *component) value(name string) string {
	p, _ := c.first(name)
	return p.Value
}

func (c *component) all(name string) []prop {
	var out []prop
	for _, p := range c.Props {
		if p.Name == name {
			out = append(out, p)
		}
	}
	return out
}

const (
	// maxDepth is the deepest nesting read; VCALENDAR > VEVENT > VALARM is 3.
	maxDepth = 8
	// maxLine is the longest unfolded content line kept. Longer lines (an
	// attachment written inline) are dropped.
	maxLine = 256 << 10
	// maxComponents stops a hostile or broken file from growing without
	// end. A calendar with years of history has a few thousand.
	maxComponents = 200000
)

var errNotCalendar = errors.New("this is not a calendar file (it does not start with BEGIN:VCALENDAR)")

// parseICS reads every component of an iCalendar stream. The result is a
// root whose children are the VCALENDAR blocks.
func parseICS(r io.Reader) (*component, error) {
	root := &component{Name: "ROOT"}
	stack := []*component{root}
	count := 0
	seenBegin := false
	err := unfold(r, func(line string) error {
		p, ok := parseLine(line)
		if !ok {
			return nil
		}
		switch p.Name {
		case "BEGIN":
			name := strings.ToUpper(strings.TrimSpace(p.Value))
			if !seenBegin {
				if name != "VCALENDAR" {
					return errNotCalendar
				}
				seenBegin = true
			}
			if len(stack) >= maxDepth {
				return errors.New("the calendar file is nested too deeply")
			}
			count++
			if count > maxComponents {
				return errors.New("the calendar file has too many entries")
			}
			c := &component{Name: name}
			top := stack[len(stack)-1]
			top.Children = append(top.Children, c)
			stack = append(stack, c)
		case "END":
			name := strings.ToUpper(strings.TrimSpace(p.Value))
			// Close up to the matching BEGIN; an END that matches nothing
			// open is ignored.
			for i := len(stack) - 1; i > 0; i-- {
				if stack[i].Name == name {
					stack = stack[:i]
					break
				}
			}
		default:
			if len(stack) > 1 {
				top := stack[len(stack)-1]
				top.Props = append(top.Props, p)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !seenBegin {
		return nil, errNotCalendar
	}
	return root, nil
}

// unfold reads content lines, joining folded ones (a line starting with a
// space or a tab continues the one before, RFC 5545 section 3.1). Both CRLF
// and bare LF ends are accepted, and a byte order mark is skipped.
func unfold(r io.Reader, each func(string) error) error {
	br := bufio.NewReaderSize(r, 64<<10)
	var cur bytes.Buffer
	tooLong := false
	first := true
	flush := func() error {
		if cur.Len() == 0 || tooLong {
			cur.Reset()
			tooLong = false
			return nil
		}
		s := cur.String()
		cur.Reset()
		return each(s)
	}
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			// A very long physical line (an attachment written inline): read
			// past it and drop the content line it belongs to.
			cont := len(line) > 0 && (line[0] == ' ' || line[0] == '\t')
			if !cont {
				if ferr := flush(); ferr != nil {
					return ferr
				}
			}
			tooLong = true
			cur.WriteByte('x') // something to drop at the next flush
			for errors.Is(err, bufio.ErrBufferFull) {
				_, err = br.ReadSlice('\n')
			}
			first = false
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if err != nil {
				return flush()
			}
			continue
		}
		if first {
			line = bytes.TrimPrefix(line, []byte("\xef\xbb\xbf"))
			first = false
		}
		line = bytes.TrimRight(line, "\r\n")
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
			if cur.Len()+len(line) > maxLine {
				tooLong = true
			} else if !tooLong {
				cur.Write(line[1:])
			}
		} else if len(line) > 0 || err == nil {
			if ferr := flush(); ferr != nil {
				return ferr
			}
			cur.Write(line)
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return flush()
			}
			return err
		}
	}
}

// parseLine splits NAME;PARAM=a,"b;c":VALUE. Parameter values may be quoted;
// the value starts at the first colon outside quotes.
func parseLine(line string) (prop, bool) {
	i := strings.IndexAny(line, ";:")
	if i <= 0 {
		return prop{}, false
	}
	p := prop{Name: strings.ToUpper(line[:i])}
	rest := line[i:]
	for len(rest) > 0 && rest[0] == ';' {
		rest = rest[1:]
		eq := strings.IndexAny(rest, "=;:")
		if eq < 0 {
			return prop{}, false
		}
		if rest[eq] != '=' { // a parameter with no value: skip it
			rest = rest[eq:]
			continue
		}
		name := strings.ToUpper(rest[:eq])
		rest = rest[eq+1:]
		var vals []string
		for {
			var v string
			if strings.HasPrefix(rest, `"`) {
				end := strings.IndexByte(rest[1:], '"')
				if end < 0 {
					return prop{}, false
				}
				v = rest[1 : end+1]
				rest = rest[end+2:]
			} else {
				end := strings.IndexAny(rest, ",;:")
				if end < 0 {
					return prop{}, false
				}
				v = rest[:end]
				rest = rest[end:]
			}
			vals = append(vals, v)
			if strings.HasPrefix(rest, ",") {
				rest = rest[1:]
				continue
			}
			break
		}
		if p.Params == nil {
			p.Params = map[string][]string{}
		}
		p.Params[name] = append(p.Params[name], vals...)
	}
	if !strings.HasPrefix(rest, ":") {
		return prop{}, false
	}
	p.Value = rest[1:]
	return p, true
}

// unescapeText undoes TEXT escaping: \n, \N, \, \; and \\.
func unescapeText(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 == len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case 'n', 'N':
			b.WriteByte('\n')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
