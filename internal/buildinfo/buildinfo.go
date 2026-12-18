// Package buildinfo exposes metadata injected into release binaries at link time.
package buildinfo

// These development defaults can be overridden with go build -ldflags -X.
var (
	Version     = "v1.6.0-4"
	BuildDate   = "unknown"
	Commit      = "unknown"
	SourceURL   = "https://github.com/Jozoazhua/iosbackup"
	Description = "Backup analysis by category, app and file size, including encrypted backups"
)

const LicenseID = "AGPL-3.0-only"
