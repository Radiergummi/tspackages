package web

import (
	"net/http"
	"slices"
	"strings"

	"github.com/radiergummi/tspackages/internal/identity"
)

type accessData struct {
	ReadAll, WriteAll bool         // a "*" entry
	Ecosystems        []accessList // mounted ecosystems the caller has an entry for
	Other             []string     // entries of no mounted ecosystem, as granted
}

// accessList is the caller's patterns for one ecosystem.
type accessList struct {
	Title       string
	Read, Write []string
}

// access shows who the caller is and what their rules grant.
func (w *Web) access(rw http.ResponseWriter, r *http.Request, c identity.Caller) {
	var d accessData
	sections := w.mounted()
	lists := make([]accessList, len(sections))
	for i, s := range sections {
		lists[i].Title = s.Title
	}
	// add files one rule entry: "*", "<ecosystem>:<pattern>" or neither.
	add := func(entry string, all *bool, into func(*accessList) *[]string) {
		if entry == "*" {
			*all = true
			return
		}
		eco, pattern, _ := strings.Cut(entry, ":")
		i := slices.IndexFunc(sections, func(s Section) bool { return s.Ecosystem == eco })
		if i < 0 || pattern == "" {
			if !slices.Contains(d.Other, entry) {
				d.Other = append(d.Other, entry)
			}
			return
		}
		if list := into(&lists[i]); !slices.Contains(*list, pattern) {
			*list = append(*list, pattern)
		}
	}
	for _, rule := range c.Rules {
		for _, e := range rule.Read {
			add(e, &d.ReadAll, func(l *accessList) *[]string { return &l.Read })
		}
		for _, e := range rule.Write {
			add(e, &d.WriteAll, func(l *accessList) *[]string { return &l.Write })
		}
	}
	for _, l := range lists {
		// A "*" entry covers every narrower one.
		if d.ReadAll {
			l.Read = nil
		}
		if d.WriteAll {
			l.Write = nil
		}
		if len(l.Read)+len(l.Write) > 0 {
			d.Ecosystems = append(d.Ecosystems, l)
		}
	}
	w.render(rw, r, "access.html", page{Title: "Your access", Data: d})
}
