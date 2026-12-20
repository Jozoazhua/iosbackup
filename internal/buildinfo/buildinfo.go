// Package buildinfo exposes metadata injected into release binaries at link time.
package buildinfo

// These development defaults can be overridden with go build -ldflags -X.
var (
	Version     = "v1.6.1-2"
	BuildDate   = "unknown"
	Commit      = "unknown"
	SourceURL   = "https://github.com/Jozoazhua/iosbackup"
	Description = "Official usbmuxd, resilient USB pairing, resumable backup history and backup analysis"
)

const LicenseID = "AGPL-3.0-only"
