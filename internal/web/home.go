package web

import (
	"net/http"

	"github.com/radiergummi/tspackages/internal/identity"
)

// homeEcosystem is one mounted ecosystem on the home page.
type homeEcosystem struct {
	Name   string // as in URLs: "composer"
	Client string
}

type homeData struct {
	Ecosystems []homeEcosystem
}

// mounted returns the sections whose ecosystem is mounted, in display order.
func (w *Web) mounted() []Section {
	names := map[string]bool{}
	for _, e := range w.eco {
		names[e.Name()] = true
	}
	var out []Section
	for _, s := range w.sections {
		if names[s.Ecosystem] {
			out = append(out, s)
		}
	}
	return out
}

func (w *Web) home(rw http.ResponseWriter, r *http.Request, _ identity.Caller) {
	var d homeData
	for _, s := range w.mounted() {
		d.Ecosystems = append(d.Ecosystems, homeEcosystem{Name: s.Ecosystem, Client: s.Client})
	}
	w.render(rw, r, "home.html", page{Title: "Packages", Nav: "packages", Data: d})
}
