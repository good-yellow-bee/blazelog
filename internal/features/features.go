// Package features lists functions whose code exists but that the server doesn't
// carry out yet.
package features

// While a switch is false, the menu entry, page, dashboard tile, API routes and
// blazectl commands of the function are hidden or answer that it is not
// available. Stored data is kept.
var (
	Alerts         = false
	SSHConnections = false
)
