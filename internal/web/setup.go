package web

import (
	"net/http"

	"github.com/radiergummi/tspackages/internal/identity"
)

type setupData struct {
	Client  string
	Summary string
	Steps   []Step
}

type setupIndexData struct {
	Guides []setupLink
}

type setupLink struct {
	Ecosystem, Client, Language, Summary string
}

// setupIndex lists the setup guides of the mounted ecosystems.
func (w *Web) setupIndex(rw http.ResponseWriter, r *http.Request, _ identity.Caller) {
	var d setupIndexData
	for _, s := range w.mounted() {
		d.Guides = append(d.Guides, setupLink{Ecosystem: s.Ecosystem, Client: s.Client, Language: s.Language, Summary: s.Summary})
	}
	w.render(rw, r, "setup_index.html", page{Title: "Setup", Nav: "setup", Data: d})
}

// setup is one ecosystem's guide, with the request host in its code blocks.
func (w *Web) setup(rw http.ResponseWriter, r *http.Request, _ identity.Caller) {
	for _, s := range w.mounted() {
		if s.Ecosystem == r.PathValue("eco") {
			host := r.Host
			if host == "" {
				host = w.hostname
			}
			w.render(rw, r, "setup.html", page{Title: "Set up " + s.Client, Nav: "setup",
				Data: setupData{Client: s.Client, Summary: s.Summary, Steps: withHost(s.Guide, host)}})
			return
		}
	}
	w.fail(rw, r, http.StatusNotFound)
}
