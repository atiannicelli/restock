package connectivity

import (
	"net/http"

	"github.com/atiannicelli/snug-harbor/harbord/internal/api"
)

// Handlers serve the admin connectivity operations.
type Handlers struct {
	M *Monitor
}

// Mount registers GET /connectivity and POST /connectivity/check under prefix (the admin API's "/v1").
func (h Handlers) Mount(mux *http.ServeMux, prefix string) {
	mux.HandleFunc("GET "+prefix+"/connectivity", h.get)
	mux.HandleFunc("POST "+prefix+"/connectivity/check", h.check)
}

func (h Handlers) get(w http.ResponseWriter, r *http.Request) {
	api.OK(w, h.M.Current(r.Context()))
}

func (h Handlers) check(w http.ResponseWriter, r *http.Request) {
	api.OK(w, h.M.Check(r.Context()))
}
