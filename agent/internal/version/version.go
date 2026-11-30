// Package version holds build information injected at link time.
//
//	go build -ldflags "-X <module>/internal/version.Version=0.0.1 -X <module>/internal/version.Commit=abc1234"
package version

var (
	// Version is the plugin version: plain X.Y.Z, taken from the VERSION file.
	Version = "0.0.0-dev"
	// Commit is the short Git commit the binary was built from.
	Commit = "unknown"
)

// String returns a one-line description of this build.
func String() string {
	return "mos-nodecontrol " + Version + " (" + Commit + ")"
}
