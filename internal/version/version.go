// Package version holds the build version string of logs-aggregator.
package version

// Version is the build version. Set it at build time with:
//
//	-ldflags "-X github.com/samred-adebayo/logs-aggregator/internal/version.Version=..."
var Version = "dev"

// String returns the program name followed by the version.
func String() string {
	return "logs-aggregator " + Version
}
