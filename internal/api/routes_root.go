package api

import (
	"html/template"
	"io/fs"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/stashapp/stash-box/internal/config"
	"github.com/stashapp/stash-box/internal/service"
)

type rootRoutes struct {
	// ui is the compiled-in web UI, already rooted at the directory to serve.
	//
	// It is an fs.FS rather than an embed.FS because frontend.FS may be a fallback: on a
	// clone with no frontend build, the committed placeholder is served instead of the
	// real UI (SPEC §2.2, item #12). An embed.FS would claim "compiled in" and be wrong.
	ui    fs.FS
	index []byte
}

func (rr rootRoutes) Routes(fac service.Factory) chi.Router {
	rr.index = getIndex(rr.ui)

	r := chi.NewRouter()

	// session handlers
	r.Post("/login", handleLogin(fac))
	r.HandleFunc("/logout", handleLogout)

	r.Mount("/images", imageRoutes{
		fac: fac,
	}.Routes())

	r.Mount("/crop-templates", cropTemplateRoutes{
		templates: fac.CropTemplates(),
	}.Routes())

	// Serve static assets
	r.HandleFunc("/assets/*", rr.assets)
	r.HandleFunc("/favicon.ico", rr.assets)
	r.HandleFunc("/manifest.json", rr.assets)

	// Serve the web app
	r.HandleFunc("/*", rr.app)

	return r
}

func (rr rootRoutes) assets(w http.ResponseWriter, r *http.Request) {
	w.Header().Add("Cache-Control", "max-age=604800000")
	if rr.ui == nil {
		http.NotFound(w, r)
		return
	}
	http.FileServer(http.FS(rr.ui)).ServeHTTP(w, r)
}

func (rr rootRoutes) app(w http.ResponseWriter, r *http.Request) {
	writeAppHeaders(w)
	_, _ = w.Write(rr.index)
}

// writeAppHeaders sets the security headers used when serving an SPA index.
func writeAppHeaders(w http.ResponseWriter) {
	csp := config.GetCSP()
	if csp != "" {
		w.Header().Add("Content-Security-Policy", csp)
	}
	w.Header().Add("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	w.Header().Add("X-Content-Type-Options", "nosniff")
	w.Header().Add("Referrer-Policy", "same-origin")
	w.Header().Add("Permissions-Policy", "accelerometer=(), camera=(), geolocation=(), gyroscope=(), magnetometer=(), microphone=(), payment=(), usb=()")
}

// renderIndex applies the title template to an index.html document.
func renderIndex(indexFile []byte) []byte {
	tmpl := template.Must(template.New("index").Parse(string(indexFile)))
	title := template.HTMLEscapeString(config.GetTitle())
	output := new(strings.Builder)
	if err := tmpl.Execute(output, template.HTML(title)); err != nil {
		panic(error.Error(err))
	}
	return []byte(output.String())
}

// getIndex reads the SPA index, panicking if there is none.
//
// Returning nil would move this failure from startup to the first request, and the only
// way to reach it is a caller that wired the router with no UI at all — a programmer
// error, so it panics like one instead of serving an empty page forever.
func getIndex(ui fs.FS) []byte {
	if ui == nil {
		panic("api: no UI filesystem supplied")
	}
	indexFile, err := fs.ReadFile(ui, "index.html")
	if err != nil {
		panic(error.Error(err))
	}
	return renderIndex(indexFile)
}
