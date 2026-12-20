// Package buildinfo exposes metadata injected into release binaries at link time.
package buildinfo

// These development defaults can be overridden with go build -ldflags -X.
var (
	Version     = "v1.6.1-1"
	BuildDate   = "unknown"
	Commit      = "unknown"
	SourceURL   = "https://github.com/Jozoazhua/iosbackup"
	Description = "Resumable history saving, parallel backup preparation, device-lock retries and backup analysis"
)

const LicenseID = "AGPL-3.0-only"
