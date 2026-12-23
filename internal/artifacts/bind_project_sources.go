package artifacts

import "net/http"

// SetProjectSourceHandler binds the router a project-scoped remote reads
// the repository shared with its project through, in process (owner
// decision 1, #487). app binds it once the router exists, before the
// listener serves; until then such a read answers as an unavailable
// upstream.
func (m *Module) SetProjectSourceHandler(h http.Handler) { m.projectHandler.Store(&h) }
