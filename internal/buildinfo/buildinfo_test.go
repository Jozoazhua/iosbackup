package buildinfo

import "testing"

func TestDevelopmentDefaults(t *testing.T) {
	tests := []struct {
		name string
		got  string
		want string
	}{
		{name: "version", got: Version, want: "v1.6.0-1"},
		{name: "build date", got: BuildDate, want: "unknown"},
		{name: "commit", got: Commit, want: "unknown"},
		{name: "source URL", got: SourceURL, want: "https://github.com/Jozoazhua/iosbackup"},
		{name: "description", got: Description, want: "Backup analysis by category, app and file size, including encrypted backups"},
		{name: "license", got: LicenseID, want: "AGPL-3.0-only"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if test.got != test.want {
				t.Fatalf("got %q, want %q", test.got, test.want)
			}
		})
	}
}
